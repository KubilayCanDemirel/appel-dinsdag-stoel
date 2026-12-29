package main

// Modellen ophalen bij Hugging Face, bewaren op de laptop en via de kabel naar de telefoon sturen.

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

var hfBase = env("HF_BASE", "https://huggingface.co")
var repoRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,96}/[A-Za-z0-9._-]{1,96}$`)
var nameRe = regexp.MustCompile(`^[A-Za-z0-9_()+=@,][A-Za-z0-9 ._()+=@,-]{0,199}$`)

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func getJSON(ctx context.Context, u string, into any) error {
	ctx, stop := context.WithTimeout(ctx, 30*time.Second)
	defer stop()
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return err
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		return errors.New("Hugging Face is niet bereikbaar.")
	}
	defer r.Body.Close()
	if r.StatusCode == 401 || r.StatusCode == 403 || r.StatusCode == 404 {
		return errors.New("Dit model bestaat niet of je moet er eerst voor inloggen bij Hugging Face.")
	}
	if r.StatusCode != 200 {
		return fmt.Errorf("Hugging Face gaf code %d.", r.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(r.Body, 32<<20)).Decode(into)
}

type hfModel struct {
	ID        string `json:"id"`
	Downloads int64  `json:"downloads"`
	Likes     int64  `json:"likes"`
}
type hfFile struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
	Sha  string `json:"sha,omitempty"`
}

func hfSearch(ctx context.Context, q string) ([]hfModel, error) {
	var out []hfModel
	err := getJSON(ctx, hfBase+"/api/models?filter=gguf&sort=downloads&direction=-1&limit=40&search="+url.QueryEscape(q), &out)
	return out, err
}

func hfFiles(ctx context.Context, repo string) ([]hfFile, error) {
	if !repoRe.MatchString(repo) {
		return nil, errors.New("Gebruik de vorm maker/model, zoals op Hugging Face.")
	}
	var tree []struct {
		Type, Path string
		Size       int64
		LFS        *struct {
			OID  string
			Size int64
		}
	}
	if err := getJSON(ctx, hfBase+"/api/models/"+repo+"/tree/main?recursive=true", &tree); err != nil {
		return nil, err
	}
	out := []hfFile{}
	for _, t := range tree {
		low := strings.ToLower(t.Path)
		if t.Type != "file" || t.LFS == nil {
			continue
		}
		if strings.HasSuffix(low, ".gguf") && !strings.Contains(low, "mmproj") && !strings.Contains(low, "-of-0") ||
			strings.HasSuffix(low, "split_einsum_v2_compiled.zip") || strings.HasSuffix(low, "split_einsum_compiled.zip") {
			out = append(out, hfFile{t.Path, t.LFS.Size, t.LFS.OID})
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Size < out[b].Size })
	return out, nil
}

type localModel struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	Size int64  `json:"size"`
}

func modelDir() string { return filepath.Join(baseDir, "modellen") }

func localPath(name string) (string, error) {
	if !nameRe.MatchString(name) || strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
		return "", errors.New("Deze naam kan niet.")
	}
	return filepath.Join(modelDir(), name), nil
}

func localModels() []localModel {
	out := []localModel{}
	es, _ := os.ReadDir(modelDir())
	for _, e := range es {
		if e.IsDir() {
			if strings.HasSuffix(e.Name(), ".uitpakken") {
				continue
			}
			if _, err := os.Stat(filepath.Join(modelDir(), e.Name(), "TextEncoder.mlmodelc")); err != nil {
				continue
			}
			var n int64
			filepath.Walk(filepath.Join(modelDir(), e.Name()), func(_ string, i os.FileInfo, err error) error {
				if err == nil && !i.IsDir() {
					n += i.Size()
				}
				return nil
			})
			out = append(out, localModel{e.Name(), "beeld", n})
		} else if i, err := e.Info(); err == nil && strings.HasSuffix(strings.ToLower(e.Name()), ".gguf") {
			out = append(out, localModel{e.Name(), "taal", i.Size()})
		}
	}
	return out
}

// download haalt een bestand op, gaat verder na een onderbreking en controleert het.
func download(ctx context.Context, j *job, repo string, f hfFile) (string, error) {
	name := path.Base(f.Path)
	dst, err := localPath(name)
	if err != nil {
		return "", err
	}
	if len(f.Sha) != 64 || f.Size <= 0 {
		return "", errors.New("Hugging Face gaf geen controlegetal voor dit bestand.")
	}
	os.MkdirAll(modelDir(), 0o755)
	if i, err := os.Stat(dst); err == nil && i.Size() == f.Size && savedSha(dst) == f.Sha {
		return dst, nil
	}
	if free := freeDisk(modelDir()); free > 0 && free < f.Size+2e9 {
		return "", fmt.Errorf("Te weinig ruimte op de laptop: er is %.1f GB nodig.", float64(f.Size+2e9)/1e9)
	}
	part := dst + ".deel"
	esc := []string{}
	for _, p := range strings.Split(f.Path, "/") {
		esc = append(esc, url.PathEscape(p))
	}
	src := hfBase + "/" + repo + "/resolve/main/" + strings.Join(esc, "/")
	for try := 0; ; {
		var have int64
		if i, err := os.Stat(part); err == nil {
			have = i.Size()
		}
		if have == f.Size {
			break
		}
		if have > f.Size {
			os.Remove(part)
			have = 0
		}
		n, err := fetchRange(ctx, src, part, have, func(d int64) { j.progress(d, f.Size) })
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if err != nil {
			if n > 0 {
				try = 0
			}
			if try++; try > 8 {
				return "", fmt.Errorf("De download lukt niet: %v", err)
			}
			j.say("Verbinding viel weg, ik probeer het opnieuw")
			select {
			case <-time.After(time.Duration(try*3) * time.Second):
			case <-ctx.Done():
				return "", ctx.Err()
			}
			j.say("Downloaden naar de laptop")
		}
	}
	j.say("Controlegetal berekenen")
	got, err := fileSha(ctx, part)
	if err != nil {
		return "", err
	}
	if got != f.Sha {
		os.Remove(part)
		return "", errors.New("De download was beschadigd en is verwijderd. Probeer het opnieuw.")
	}
	os.Remove(dst)
	if err := os.Rename(part, dst); err != nil {
		return "", err
	}
	os.WriteFile(dst+".sha256", []byte(got), 0o644)
	return dst, nil
}

func fetchRange(ctx context.Context, src, part string, have int64, tick func(int64)) (int64, error) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	req, err := http.NewRequestWithContext(ctx, "GET", src, nil)
	if err != nil {
		return 0, err
	}
	if have > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer r.Body.Close()
	flags := os.O_CREATE | os.O_WRONLY | os.O_APPEND
	if have > 0 && r.StatusCode == 200 { // geen hervatten mogelijk: opnieuw beginnen
		flags, have = os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0
	} else if r.StatusCode != 200 && r.StatusCode != 206 {
		return 0, fmt.Errorf("code %d", r.StatusCode)
	}
	out, err := os.OpenFile(part, flags, 0o644)
	if err != nil {
		return 0, err
	}
	defer out.Close()
	stall := time.AfterFunc(60*time.Second, stop)
	defer stall.Stop()
	buf, n := make([]byte, 1<<20), int64(0)
	for {
		k, err := r.Body.Read(buf)
		if k > 0 {
			stall.Reset(60 * time.Second)
			if _, e := out.Write(buf[:k]); e != nil {
				return n, e
			}
			n += int64(k)
			tick(have + n)
		}
		if err == io.EOF {
			return n, nil
		}
		if err != nil {
			return n, err
		}
	}
}

func savedSha(p string) string {
	b, _ := os.ReadFile(p + ".sha256")
	return strings.TrimSpace(string(b))
}

func fileSha(ctx context.Context, p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h, buf := sha256.New(), make([]byte, 4<<20)
	for {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		n, err := f.Read(buf)
		h.Write(buf[:n])
		if err == io.EOF {
			return hex.EncodeToString(h.Sum(nil)), nil
		}
		if err != nil {
			return "", err
		}
	}
}

// unpack pakt een Core ML-model uit. De bestanden staan soms een map dieper.
func unpack(zipFile string) (string, error) {
	z, err := zip.OpenReader(zipFile)
	if err != nil {
		return "", errors.New("Het beeldmodel is geen geldige zip.")
	}
	defer z.Close()
	prefix, ok := "", false
	for _, f := range z.File {
		if i := strings.Index(f.Name, "TextEncoder.mlmodelc/"); i >= 0 && !strings.HasPrefix(f.Name, "__MACOSX") {
			prefix, ok = f.Name[:i], true
			break
		}
	}
	if !ok {
		return "", errors.New("In deze zip zit geen beeldmodel voor de Neural Engine.")
	}
	dir := strings.TrimSuffix(zipFile, filepath.Ext(zipFile))
	tmp := dir + ".uitpakken"
	os.RemoveAll(tmp)
	defer os.RemoveAll(tmp) // na een geslaagde hernoeming bestaat hij al niet meer
	for _, f := range z.File {
		rel, in := strings.CutPrefix(f.Name, prefix)
		if !in || rel == "" || strings.HasSuffix(rel, "/") || strings.HasPrefix(f.Name, "__MACOSX") || strings.HasPrefix(path.Base(rel), ".") {
			continue
		}
		if !filepath.IsLocal(filepath.FromSlash(rel)) {
			return "", errors.New("Deze zip bevat een vreemd pad en wordt niet uitgepakt.")
		}
		out := filepath.Join(tmp, filepath.FromSlash(rel))
		os.MkdirAll(filepath.Dir(out), 0o755)
		if err := func() error {
			r, err := f.Open()
			if err != nil {
				return err
			}
			defer r.Close()
			w, err := os.Create(out)
			if err != nil {
				return err
			}
			if _, err = io.Copy(w, r); err != nil {
				w.Close()
				return err
			}
			return w.Close()
		}(); err != nil {
			return "", err
		}
	}
	os.RemoveAll(dir)
	if err := os.Rename(tmp, dir); err != nil {
		return "", err
	}
	return dir, nil
}

// send stuurt een model naar de telefoon en gaat verder waar een eerdere poging bleef.
func send(ctx context.Context, j *job, name string) error {
	src, err := localPath(name)
	if err != nil {
		return err
	}
	st, err := os.Stat(src)
	if err != nil {
		return errors.New("Dit model staat niet op de laptop.")
	}
	type item struct {
		full, rel string
		size      int64
	}
	items, total := []item{}, int64(0)
	if st.IsDir() {
		filepath.Walk(src, func(p string, i os.FileInfo, err error) error {
			if err == nil && !i.IsDir() {
				rel, _ := filepath.Rel(src, p)
				if rel != "compleet.json" {
					items = append(items, item{p, name + "/" + filepath.ToSlash(rel), i.Size()})
					total += i.Size()
				}
			}
			return nil
		})
	} else {
		items, total = []item{{src, name, st.Size()}}, st.Size()
	}
	var ps struct {
		Free int64 `json:"free_disk"`
	}
	if err := phoneJSON(ctx, "GET", "/status", nil, &ps); err != nil {
		return err
	}
	if ps.Free > 0 && ps.Free < total+1e9 {
		return fmt.Errorf("Te weinig ruimte op de iPhone: er is %.1f GB nodig en %.1f GB vrij.", float64(total+1e9)/1e9, float64(ps.Free)/1e9)
	}
	done := int64(0)
	for _, it := range items {
		if err := sendFile(ctx, it.full, it.rel, it.size, func(n int64) { j.progress(done+n, total) }); err != nil {
			return err
		}
		done += it.size
	}
	if st.IsDir() { // pas als alles er staat mag de telefoon het model gebruiken
		b := []byte(`{"bestanden":` + strconv.Itoa(len(items)) + `}`)
		if err := phoneJSON(ctx, "PUT", "/part?offset=0&path="+url.QueryEscape(name+"/compleet.json"), b, nil); err != nil && !strings.Contains(err.Error(), "Verkeerde plek") {
			return err
		}
		return phoneJSON(ctx, "POST", "/finish", map[string]any{"path": name + "/compleet.json", "size": len(b)}, nil)
	}
	return nil
}

func sendFile(ctx context.Context, full, rel string, size int64, tick func(int64)) error {
	sum := savedSha(full)
	if sum == "" {
		var err error
		if sum, err = fileSha(ctx, full); err != nil {
			return err
		}
		if size > 1e8 {
			os.WriteFile(full+".sha256", []byte(sum), 0o644)
		}
	}
	f, err := os.Open(full)
	if err != nil {
		return err
	}
	defer f.Close()
	const chunk = 32 << 20
	for try := 0; ; {
		var at struct {
			Done bool
			Size int64
		}
		err := phoneJSON(ctx, "GET", "/part?path="+url.QueryEscape(rel), nil, &at)
		if err == nil && at.Done && at.Size == size {
			tick(size)
			return nil
		}
		for err == nil && at.Size < size {
			n := min(chunk, size-at.Size)
			body := &counter{r: io.NewSectionReader(f, at.Size, n), base: at.Size, tick: tick}
			err = phoneSend(ctx, "/part?offset="+strconv.FormatInt(at.Size, 10)+"&path="+url.QueryEscape(rel), body, n, &at)
		}
		if err == nil {
			err = phoneJSON(ctx, "POST", "/finish", map[string]any{"path": rel, "size": size, "sha256": sum}, nil)
			if err == nil {
				tick(size)
				return nil
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if try++; try > 5 {
			return err
		}
		time.Sleep(2 * time.Second)
	}
}

type counter struct {
	r    io.Reader
	base int64
	tick func(int64)
}

func (c *counter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.base += int64(n)
	c.tick(c.base)
	return n, err
}

// fetch haalt een model van de telefoon terug naar de laptop.
func fetch(ctx context.Context, j *job, name string) error {
	dst, err := localPath(name)
	if err != nil {
		return err
	}
	if _, err := os.Stat(dst); err == nil {
		return errors.New("Dit model staat al op de laptop.")
	}
	os.MkdirAll(modelDir(), 0o755)
	r, err := phoneDo(ctx, "GET", "/file?path="+url.QueryEscape(name), nil, 0)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	out, err := os.Create(dst + ".deel")
	if err != nil {
		return err
	}
	_, err = io.Copy(out, &counter{r: r.Body, tick: func(n int64) { j.progress(n, r.ContentLength) }})
	if e := out.Close(); err == nil {
		err = e
	}
	if err != nil {
		os.Remove(dst + ".deel")
		return err
	}
	return os.Rename(dst+".deel", dst)
}

// ---------------------------------------------------------------- telefoon

var phoneHTTP = &http.Client{Transport: phoneTransport(phonePort)}

func phoneDo(ctx context.Context, method, p string, body io.Reader, size int64) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, "http://telefoon"+p, body)
	if err != nil {
		return nil, err
	}
	if size > 0 {
		req.ContentLength = size
	}
	r, err := phoneHTTP.Do(req)
	if err != nil {
		return nil, plainErr(err)
	}
	if r.StatusCode >= 300 {
		defer r.Body.Close()
		var e struct{ Error string }
		json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&e)
		if e.Error == "" {
			e.Error = fmt.Sprintf("De telefoon gaf code %d.", r.StatusCode)
		}
		return nil, errors.New(e.Error)
	}
	return r, nil
}

func phoneSend(ctx context.Context, p string, body io.Reader, size int64, into any) error {
	r, err := phoneDo(ctx, "PUT", p, body, size)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	return json.NewDecoder(r.Body).Decode(into)
}

func phoneJSON(ctx context.Context, method, p string, body, into any) error {
	var rd io.Reader
	var n int64
	if b, ok := body.([]byte); ok {
		rd, n = bytes.NewReader(b), int64(len(b))
	} else if body != nil {
		b, _ := json.Marshal(body)
		rd, n = bytes.NewReader(b), int64(len(b))
	}
	r, err := phoneDo(ctx, method, p, rd, n)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if into == nil {
		io.Copy(io.Discard, r.Body)
		return nil
	}
	return json.NewDecoder(r.Body).Decode(into)
}

// plainErr haalt de technische schil van een netwerkfout af.
func plainErr(err error) error {
	for _, e := range []error{errDriver, errApp} {
		if errors.Is(err, e) {
			return e
		}
	}
	var u *url.Error
	if errors.As(err, &u) {
		if strings.HasPrefix(u.Err.Error(), "Geen iPhone") || strings.HasPrefix(u.Err.Error(), "De Apple") {
			return u.Err
		}
		if errors.Is(u.Err, context.Canceled) {
			return u.Err
		}
		return errors.New("De verbinding met de iPhone viel weg. Zit de kabel erin en staat de app open?")
	}
	return err
}
