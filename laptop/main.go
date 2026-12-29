package main

// iPhone-werkpaard: bedient de app op de iPhone via de kabel. Alles draait lokaal.

import (
	"bytes"
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

const phonePort = 8787

//go:embed web
var webFS embed.FS

var baseDir string

var settings = struct {
	sync.Mutex
	Models map[string]tuned `json:"models"`
}{Models: map[string]tuned{}}

func saveSettings() {
	settings.Lock()
	b, _ := json.MarshalIndent(map[string]any{"models": settings.Models}, "", " ")
	settings.Unlock()
	writeFile(filepath.Join(baseDir, "instellingen.json"), b)
}

func writeFile(p string, b []byte) error {
	if err := os.WriteFile(p+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(p+".tmp", p)
}

func phoneTransport(port int) *http.Transport {
	return &http.Transport{
		DialContext:         func(context.Context, string, string) (net.Conn, error) { return phoneDial(port) },
		MaxIdleConnsPerHost: 2, IdleConnTimeout: 4 * time.Second, DisableCompression: true,
	}
}

var llmHTTP = &http.Client{Transport: phoneTransport(phonePort + 1)}

func newLLM(ctx context.Context, method, p string, body []byte) (*http.Request, error) {
	r, err := http.NewRequestWithContext(ctx, method, "http://telefoon"+p, bytes.NewReader(body))
	if err == nil {
		r.Header.Set("Content-Type", "application/json")
	}
	return r, err
}

// ensure zorgt dat het gevraagde model draait, met de afgestelde instellingen als die er zijn.
var ensureMu sync.Mutex

func ensure(ctx context.Context, model string) error {
	ensureMu.Lock()
	defer ensureMu.Unlock()
	var st struct {
		LLM struct {
			State   string
			Options options
		}
	}
	if err := phoneJSON(ctx, "GET", "/status", nil, &st); err != nil {
		return err
	}
	settings.Lock()
	o := settings.Models[model].Options
	settings.Unlock()
	if o == nil {
		o = defaults(model)
	}
	if st.LLM.State == "klaar" {
		a, _ := json.Marshal(o)
		b, _ := json.Marshal(st.LLM.Options)
		if bytes.Equal(a, b) {
			return nil
		}
	}
	return phoneStart(ctx, o)
}

func busy(kind string) bool {
	for _, j := range jobList() {
		if j.Kind == kind && j.State == "bezig" {
			return true
		}
	}
	return false
}

type handler func(w http.ResponseWriter, r *http.Request) (any, error)

func api(h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v, err := h(w, r)
		if err == nil && v == nil {
			return // de handler schreef zelf al iets
		}
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			w.WriteHeader(400)
			v = map[string]string{"error": err.Error()}
		}
		json.NewEncoder(w).Encode(v)
	}
}

func body[T any](r *http.Request) (T, error) {
	var v T
	if json.NewDecoder(io.LimitReader(r.Body, 32<<20)).Decode(&v) != nil {
		return v, errors.New("Ongeldige aanvraag.")
	}
	return v, nil
}

var ok = map[string]bool{"ok": true}
var idRe = regexp.MustCompile(`^[0-9a-f]{16}$`)

func newID() string { b := make([]byte, 8); rand.Read(b); return hex.EncodeToString(b) }

// guard laat alleen dit programma zelf toe: andere websites in je browser mogen hier niets aanvragen.
func guard(port int, next http.Handler) http.Handler {
	hosts := map[string]bool{fmt.Sprintf("127.0.0.1:%d", port): true, fmt.Sprintf("localhost:%d", port): true}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		o := strings.TrimPrefix(r.Header.Get("Origin"), "http://")
		if !hosts[r.Host] || o != "" && !hosts[o] || r.Method != "GET" && r.Header.Get("X-Werkpaard") != "1" || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			http.Error(w, "Niet toegestaan", 403)
			return
		}
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' blob: data:; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func routes() *http.ServeMux {
	m := http.NewServeMux()
	web, _ := fs.Sub(webFS, "web")
	m.Handle("GET /", http.FileServerFS(web))

	m.HandleFunc("GET /api/state", api(func(w http.ResponseWriter, r *http.Request) (any, error) {
		out := map[string]any{"jobs": jobList(), "local": localModels(), "folder": baseDir}
		ctx, stop := context.WithTimeout(r.Context(), 8*time.Second)
		defer stop()
		var st, ms map[string]any
		if err := phoneJSON(ctx, "GET", "/status", nil, &st); err != nil {
			out["problem"] = err.Error()
		} else if err := phoneJSON(ctx, "GET", "/models", nil, &ms); err != nil {
			out["problem"] = err.Error()
		} else {
			out["phone"], out["models"] = st, ms["models"]
		}
		settings.Lock()
		t := map[string]tuned{}
		for k, v := range settings.Models {
			t[k] = v
		}
		settings.Unlock()
		out["tuned"] = t
		return out, nil
	}))
	m.HandleFunc("GET /api/log", api(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var v map[string]any
		return v, phoneJSON(r.Context(), "GET", "/log", nil, &v)
	}))

	m.HandleFunc("GET /api/hf/search", api(func(w http.ResponseWriter, r *http.Request) (any, error) {
		v, err := hfSearch(r.Context(), r.URL.Query().Get("q"))
		return map[string]any{"models": v}, err
	}))
	m.HandleFunc("GET /api/hf/files", api(func(w http.ResponseWriter, r *http.Request) (any, error) {
		v, err := hfFiles(r.Context(), r.URL.Query().Get("repo"))
		return map[string]any{"files": v}, err
	}))
	m.HandleFunc("POST /api/get", api(func(w http.ResponseWriter, r *http.Request) (any, error) {
		b, err := body[struct{ Repo, Path string }](r)
		if err != nil {
			return nil, err
		}
		files, err := hfFiles(r.Context(), b.Repo) // grootte en controlegetal komen van Hugging Face, niet uit de browser
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			if f.Path == b.Path {
				j, _ := startJob("model", f.Path[strings.LastIndex(f.Path, "/")+1:], func(ctx context.Context, j *job) error {
					if base := filepath.Base(filepath.FromSlash(f.Path)); strings.HasSuffix(base, ".zip") { // al eerder uitgepakt
						for _, m := range localModels() {
							if m.Name == strings.TrimSuffix(base, ".zip") {
								j.say("Via de kabel naar de iPhone")
								return send(ctx, j, m.Name)
							}
						}
					}
					j.say("Downloaden naar de laptop")
					p, err := download(ctx, j, b.Repo, f)
					if err != nil {
						return err
					}
					if strings.HasSuffix(p, ".zip") {
						j.say("Uitpakken")
						zip := p
						if p, err = unpack(zip); err != nil {
							return err
						}
						os.Remove(zip) // de uitgepakte map is genoeg
						os.Remove(zip + ".sha256")
					}
					j.say("Via de kabel naar de iPhone")
					return send(ctx, j, filepath.Base(p))
				})
				return j, nil
			}
		}
		return nil, errors.New("Dit bestand staat niet bij dat model.")
	}))
	named := func(f func(name string) (any, error)) http.HandlerFunc {
		return api(func(w http.ResponseWriter, r *http.Request) (any, error) {
			b, err := body[struct{ Name string }](r)
			if err != nil {
				return nil, err
			}
			if _, err := localPath(b.Name); err != nil {
				return nil, err
			}
			return f(b.Name)
		})
	}
	m.HandleFunc("POST /api/send", named(func(n string) (any, error) {
		j, _ := startJob("model", n, func(ctx context.Context, j *job) error {
			j.say("Via de kabel naar de iPhone")
			return send(ctx, j, n)
		})
		return j, nil
	}))
	m.HandleFunc("POST /api/fetch", named(func(n string) (any, error) {
		j, _ := startJob("model", n, func(ctx context.Context, j *job) error {
			j.say("Van de iPhone naar de laptop")
			return fetch(ctx, j, n)
		})
		return j, nil
	}))
	m.HandleFunc("POST /api/delete-local", named(func(n string) (any, error) {
		p, _ := localPath(n)
		for _, x := range []string{p, p + ".sha256", p + ".zip", p + ".zip.sha256"} {
			if err := os.RemoveAll(x); err != nil {
				return nil, errors.New("Verwijderen lukte niet. Is het bestand nog ergens open?")
			}
		}
		return ok, nil
	}))
	m.HandleFunc("POST /api/delete-phone", named(func(n string) (any, error) {
		return ok, phoneJSON(context.Background(), "POST", "/delete", map[string]string{"name": n}, nil)
	}))
	m.HandleFunc("POST /api/load", named(func(n string) (any, error) {
		if busy("meting") || busy("beeld") {
			return nil, errors.New("De iPhone is nog bezig. Wacht tot dat klaar is.")
		}
		return ok, ensure(context.Background(), n)
	}))
	m.HandleFunc("POST /api/unload", api(func(w http.ResponseWriter, r *http.Request) (any, error) {
		return ok, phoneJSON(r.Context(), "POST", "/stop", nil, nil)
	}))
	m.HandleFunc("POST /api/tune", named(func(n string) (any, error) {
		if busy("beeld") {
			return nil, errors.New("Er wordt nog een afbeelding gemaakt.")
		}
		j, _ := startJob("meting", n, func(ctx context.Context, j *job) error { return tune(ctx, j, n) })
		return j, nil
	}))
	m.HandleFunc("POST /api/job-stop", api(func(w http.ResponseWriter, r *http.Request) (any, error) {
		b, err := body[struct{ ID int64 }](r)
		jobs.Lock()
		defer jobs.Unlock()
		for _, j := range jobs.list {
			if j.ID == b.ID && j.State == "bezig" {
				j.cancel()
				if j.Kind == "beeld" {
					go phoneJSON(context.Background(), "POST", "/image-stop", nil, nil)
				}
			}
		}
		return ok, err
	}))

	// eigen bestand toevoegen vanuit de browser
	m.HandleFunc("PUT /api/import", api(func(w http.ResponseWriter, r *http.Request) (any, error) {
		n := r.URL.Query().Get("name")
		p, err := localPath(n)
		if err != nil {
			return nil, err
		}
		if !strings.HasSuffix(strings.ToLower(n), ".gguf") {
			return nil, errors.New("Kies een GGUF-bestand.")
		}
		if _, err := os.Stat(p); err == nil {
			return nil, errors.New("Er staat al een model met deze naam op de laptop.")
		}
		os.MkdirAll(modelDir(), 0o755)
		f, err := os.Create(p + ".deel")
		if err != nil {
			return nil, err
		}
		_, err = io.Copy(f, r.Body)
		if e := f.Close(); err == nil {
			err = e
		}
		if err != nil {
			os.Remove(p + ".deel")
			return nil, errors.New("Het bestand kwam niet helemaal over.")
		}
		return ok, os.Rename(p+".deel", p)
	}))

	// gesprek met het model; het antwoord stroomt door
	proxy := &httputil.ReverseProxy{
		Transport: llmHTTP.Transport, FlushInterval: -1,
		Director: func(r *http.Request) {
			r.URL.Scheme, r.URL.Host, r.URL.Path = "http", "telefoon", "/v1/chat/completions"
			for _, h := range []string{"Origin", "Referer", "Cookie"} {
				r.Header.Del(h)
			}
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(502)
			json.NewEncoder(w).Encode(map[string]string{"error": plainErr(err).Error()})
		},
	}
	m.HandleFunc("POST /api/chat", func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(io.LimitReader(r.Body, 16<<20))
		var q struct{ Model string }
		if err == nil {
			err = json.Unmarshal(b, &q)
		}
		if err == nil && (busy("meting") || busy("beeld")) {
			err = errors.New("De iPhone is nog bezig met een meting of afbeelding.")
		}
		if err == nil {
			err = ensure(r.Context(), q.Model)
		}
		if err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(400)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(b)), int64(len(b))
		proxy.ServeHTTP(w, r)
	})

	// gesprekken bewaren op de laptop
	chats := filepath.Join(baseDir, "gesprekken")
	m.HandleFunc("GET /api/chats", api(func(w http.ResponseWriter, r *http.Request) (any, error) {
		type row struct {
			ID    string `json:"id"`
			Title string `json:"title"`
			Mode  string `json:"mode"`
			at    time.Time
		}
		out := []row{}
		es, _ := os.ReadDir(chats)
		for _, e := range es {
			id := strings.TrimSuffix(e.Name(), ".json")
			b, err := os.ReadFile(filepath.Join(chats, e.Name()))
			var c row
			if err != nil || !idRe.MatchString(id) || json.Unmarshal(b, &c) != nil {
				continue
			}
			if i, err := e.Info(); err == nil {
				c.at = i.ModTime()
			}
			c.ID = id
			out = append(out, c)
		}
		sort.Slice(out, func(a, b int) bool { return out[a].at.After(out[b].at) })
		return map[string]any{"chats": out}, nil
	}))
	m.HandleFunc("GET /api/chats/{id}", api(func(w http.ResponseWriter, r *http.Request) (any, error) {
		if !idRe.MatchString(r.PathValue("id")) {
			return nil, errors.New("Dit gesprek bestaat niet.")
		}
		b, err := os.ReadFile(filepath.Join(chats, r.PathValue("id")+".json"))
		if err != nil {
			return nil, errors.New("Dit gesprek bestaat niet.")
		}
		return json.RawMessage(b), nil
	}))
	m.HandleFunc("PUT /api/chats/{id}", api(func(w http.ResponseWriter, r *http.Request) (any, error) {
		v, err := body[json.RawMessage](r)
		if err != nil || !idRe.MatchString(r.PathValue("id")) {
			return nil, errors.New("Opslaan lukte niet.")
		}
		return ok, writeFile(filepath.Join(chats, r.PathValue("id")+".json"), v)
	}))
	m.HandleFunc("POST /api/chats/{id}/delete", api(func(w http.ResponseWriter, r *http.Request) (any, error) {
		if idRe.MatchString(r.PathValue("id")) {
			os.Remove(filepath.Join(chats, r.PathValue("id")+".json"))
		}
		return ok, nil
	}))

	// afbeeldingen
	shots := filepath.Join(baseDir, "beelden")
	m.HandleFunc("POST /api/image", api(func(w http.ResponseWriter, r *http.Request) (any, error) {
		o, err := body[options](r)
		if err != nil {
			return nil, err
		}
		if busy("meting") {
			return nil, errors.New("Er loopt nog een meting.")
		}
		p, _ := o["prompt"].(string)
		j, fresh := startJob("beeld", newID(), func(ctx context.Context, j *job) error {
			j.say("Beeldmodel laden")
			if err := phoneJSON(ctx, "POST", "/image", o, nil); err != nil {
				return err
			}
			for {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(400 * time.Millisecond):
				}
				var s struct {
					State, Error string
					Step, Steps  int64
					Seconds      float64
				}
				if err := phoneJSON(ctx, "GET", "/image-status", nil, &s); err != nil {
					return err
				}
				if s.State == "fout" {
					return errors.New(s.Error)
				}
				if s.State == "bezig" {
					if s.Step > 0 {
						j.say("Afbeelding maken")
						j.progress(s.Step, s.Steps)
					}
					continue
				}
				res, err := phoneDo(ctx, "GET", "/image.png", nil, 0)
				if err != nil {
					return err
				}
				defer res.Body.Close()
				b, err := io.ReadAll(io.LimitReader(res.Body, 64<<20))
				if err != nil {
					return err
				}
				meta, _ := json.Marshal(map[string]any{"id": j.Name, "prompt": p, "options": o, "seconds": s.Seconds, "when": time.Now().Format(time.RFC3339)})
				if err := writeFile(filepath.Join(shots, j.Name+".png"), b); err != nil {
					return err
				}
				return writeFile(filepath.Join(shots, j.Name+".json"), meta)
			}
		})
		if !fresh {
			return nil, errors.New("Er wordt al een afbeelding gemaakt.")
		}
		return j, nil
	}))
	m.HandleFunc("GET /api/images", api(func(w http.ResponseWriter, r *http.Request) (any, error) {
		out := []map[string]any{}
		fsx, _ := filepath.Glob(filepath.Join(shots, "*.json"))
		for _, f := range fsx {
			b, _ := os.ReadFile(f)
			var v map[string]any
			if json.Unmarshal(b, &v) == nil {
				out = append(out, v)
			}
		}
		sort.Slice(out, func(a, b int) bool { return fmt.Sprint(out[a]["when"]) > fmt.Sprint(out[b]["when"]) })
		return map[string]any{"images": out}, nil
	}))
	m.HandleFunc("GET /api/images/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !idRe.MatchString(id) {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Has("dl") {
			w.Header().Set("Content-Disposition", "attachment; filename=iphone-"+id+".png")
		}
		http.ServeFile(w, r, filepath.Join(shots, id+".png"))
	})
	m.HandleFunc("POST /api/images/{id}/delete", api(func(w http.ResponseWriter, r *http.Request) (any, error) {
		if id := r.PathValue("id"); idRe.MatchString(id) {
			os.Remove(filepath.Join(shots, id+".png"))
			os.Remove(filepath.Join(shots, id+".json"))
		}
		return ok, nil
	}))
	return m
}

func openBrowser(u string) {
	if os.Getenv("GEEN_BROWSER") != "" {
		return
	}
	switch runtime.GOOS {
	case "windows":
		exec.Command("rundll32", "url.dll,FileProtocolHandler", u).Start()
	case "darwin":
		exec.Command("open", u).Start()
	default:
		exec.Command("xdg-open", u).Start()
	}
}

func main() {
	home, err := os.UserHomeDir()
	if err != nil {
		log.Fatal(err)
	}
	baseDir = env("WERKPAARD_MAP", filepath.Join(home, "iPhone-werkpaard"))
	for _, d := range []string{"modellen", "gesprekken", "beelden"} {
		if err := os.MkdirAll(filepath.Join(baseDir, d), 0o755); err != nil {
			log.Fatal(err)
		}
	}
	if b, err := os.ReadFile(filepath.Join(baseDir, "instellingen.json")); err == nil {
		json.Unmarshal(b, &settings)
		if settings.Models == nil {
			settings.Models = map[string]tuned{}
		}
	}
	const port = 12121
	u := fmt.Sprintf("http://127.0.0.1:%d", port)
	l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		fmt.Println("Werkpaard draait al. Ik open de pagina.")
		openBrowser(u)
		time.Sleep(2 * time.Second)
		return
	}
	fmt.Printf("\n  iPhone-werkpaard draait op %s\n  Laat dit venster open. Sluiten stopt het programma.\n\n", u)
	openBrowser(u)
	log.Fatal(http.Serve(l, guard(port, routes())))
}
