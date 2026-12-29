package main

// Afstellen: probeert instellingen op de echte telefoon, met het echte model, en kiest de snelste.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

type options map[string]any

func (o options) with(kv ...any) options {
	n := options{}
	for k, v := range o {
		n[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		n[kv[i].(string)] = kv[i+1]
	}
	return n
}

type speed struct {
	Read  float64 `json:"read"`  // tokens per seconde lezen
	Write float64 `json:"write"` // nieuwe tekst schrijven
	Edit  float64 `json:"edit"`  // bestaande code herschrijven
}

type trial struct {
	Label string `json:"label"`
	speed
	Error string `json:"error,omitempty"`
}

type tuned struct {
	Options   options `json:"options"`
	Speed     speed   `json:"speed"`
	Trials    []trial `json:"trials"`
	Bandwidth float64 `json:"bandwidth"` // GB/s, gemeten
	PerToken  int64   `json:"per_token"` // bytes die per token gelezen worden
	Ceiling   float64 `json:"ceiling"`   // tokens per seconde die daarmee hooguit kunnen
	Hot       bool    `json:"hot"`
	When      string  `json:"when"`
}

func defaults(model string) options {
	return options{"model": model, "ctx": 8192, "ngl": 99, "batch": 2048, "ubatch": 512, "threads": 2, "fa": "on", "kv": "f16", "spec": "uit"}
}

func codeSample() string {
	var b strings.Builder
	for i := 1; i <= 14; i++ {
		fmt.Fprintf(&b, "def verwerk_%02d(regels, grens=%d):\n    totaal = 0\n    for regel in regels:\n        if regel.waarde > grens:\n            totaal += regel.waarde * %d\n    return totaal\n\n", i, i*10, i)
	}
	return b.String()
}

// phoneStart start een taalmodel; wachten kan de eerste keer minuten duren.
func phoneStart(ctx context.Context, o options) error {
	return phoneJSON(ctx, "POST", "/start", o, nil)
}

func timing(ctx context.Context, body map[string]any, p string) (read, write float64, err error) {
	b, _ := json.Marshal(body)
	req, err := newLLM(ctx, "POST", p, b)
	if err != nil {
		return 0, 0, err
	}
	r, err := llmHTTP.Do(req)
	if err != nil {
		return 0, 0, plainErr(err)
	}
	defer r.Body.Close()
	var out struct {
		Timings struct {
			PromptPerSecond    float64 `json:"prompt_per_second"`
			PredictedPerSecond float64 `json:"predicted_per_second"`
			PredictedN         int     `json:"predicted_n"`
		}
		Error *struct{ Message string }
	}
	if err := json.NewDecoder(r.Body).Decode(&out); err != nil {
		return 0, 0, errors.New("Het model gaf geen meetgegevens.")
	}
	if out.Error != nil {
		return 0, 0, errors.New(out.Error.Message)
	}
	if out.Timings.PredictedN < 8 {
		return 0, 0, errors.New("Het model stopte te vroeg om te meten.")
	}
	return out.Timings.PromptPerSecond, out.Timings.PredictedPerSecond, nil
}

func measure(ctx context.Context, edit bool) (speed, error) {
	var s speed
	for i := 0; i < 2; i++ { // twee keer; de beste telt, want iOS doet er soms iets tussendoor
		r, w, err := timing(ctx, map[string]any{"prompt": fmt.Sprintf("Ronde %d.\n", i) + codeSample() + "\nUitleg van deze code:\n", "n_predict": 96, "ignore_eos": true, "cache_prompt": false, "temperature": 0}, "/completion")
		if err != nil {
			return s, err
		}
		s.Read, s.Write = math.Max(s.Read, r), math.Max(s.Write, w)
	}
	if edit {
		_, w, err := timing(ctx, map[string]any{"messages": []map[string]string{{"role": "user", "content": "Geef deze code exact terug, maar hernoem totaal naar som. Alleen code.\n\n" + codeSample()}},
			"max_tokens": 220, "cache_prompt": false, "temperature": 0}, "/v1/chat/completions")
		if err != nil {
			return s, err
		}
		s.Edit = w
	}
	return s, nil
}

// score is de tijd voor een gewone beurt: 1.000 tokens lezen en 300 schrijven. Lager is beter.
func (s speed) score() float64 {
	if s.Read <= 0 || s.Write <= 0 {
		return math.Inf(1)
	}
	return 1000/s.Read + 300/s.Write
}

func thermal(ctx context.Context) int {
	var st struct {
		Device struct{ Thermal int }
	}
	phoneJSON(ctx, "GET", "/status", nil, &st)
	return st.Device.Thermal
}

func cool(ctx context.Context, j *job) bool {
	for i := 0; i < 24; i++ {
		if thermal(ctx) < 2 {
			return true
		}
		j.say("De iPhone is te warm voor een eerlijke meting, even afkoelen")
		select {
		case <-time.After(10 * time.Second):
		case <-ctx.Done():
			return false
		}
	}
	return false
}

func tune(ctx context.Context, j *job, model string) error {
	t := tuned{When: time.Now().Format("2006-01-02 15:04")}
	show := func() { jobs.Lock(); c := t; c.Trials = append([]trial{}, t.Trials...); j.Result = c; jobs.Unlock() }
	var list struct {
		Models []struct {
			Name     string
			Complete bool
			PerToken int64 `json:"bytes_per_token"`
			Ctx      int
		}
	}
	if err := phoneJSON(ctx, "GET", "/models", nil, &list); err != nil {
		return err
	}
	found := false
	for _, m := range list.Models {
		if m.Name == model && m.Complete {
			t.PerToken, found = m.PerToken, true
		}
	}
	if !found {
		return errors.New("Dit model staat niet op de iPhone.")
	}
	j.say("Geheugensnelheid meten")
	phoneJSON(ctx, "POST", "/stop", nil, nil)
	var bw struct {
		GPU   float64
		Error string
	}
	if err := phoneJSON(ctx, "GET", "/bandwidth", nil, &bw); err != nil {
		return err
	}
	t.Bandwidth = bw.GPU
	if t.PerToken > 0 {
		t.Ceiling = bw.GPU * 1e9 / float64(t.PerToken)
	}
	show()

	best := defaults(model)
	try := func(label string, o options, edit bool, better func(speed) bool) error {
		if !cool(ctx, j) {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			t.Hot = true
		}
		j.say(label)
		err := phoneStart(ctx, o)
		var s speed
		if err == nil {
			s, err = measure(ctx, edit)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		tr := trial{Label: label, speed: s}
		if err != nil {
			tr.Error = err.Error()
		}
		t.Trials = append(t.Trials, tr)
		if err == nil && better(s) {
			if s.Edit == 0 {
				s.Edit = t.Speed.Edit
			}
			best, t.Options, t.Speed = o, o, s
		}
		show()
		if err != nil {
			if _, e := devices(); e != nil {
				return e
			}
			if e := phoneJSON(ctx, "GET", "/status", nil, nil); e != nil { // de app is weg: waarschijnlijk te veel geheugen gebruikt
				return errors.New("De app op de iPhone is afgesloten, waarschijnlijk door geheugengebrek. Open hem opnieuw en kies een kleiner model.")
			}
		}
		return nil
	}
	faster := func(s speed) bool { return s.score() < t.Speed.score()*0.96 }

	if err := try("Basis: alles op de GPU", best, true, func(s speed) bool { return true }); err != nil {
		return err
	}
	if t.Options == nil {
		return errors.New(t.Trials[0].Error)
	}
	for _, s := range []struct {
		label string
		kv    []any
	}{
		{"Leesblokken van 1.024", []any{"ubatch", 1024}},
		{"Leesblokken van 2.048", []any{"ubatch", 2048}},
		{"Leesblokken van 256", []any{"ubatch", 256}},
		{"Gespreksgeheugen in 8 bits", []any{"kv", "q8_0"}},
		{"Zonder flash attention", []any{"fa", "off", "kv", "f16"}},
	} {
		if s.label == "Leesblokken van 2.048" && best["ubatch"] != 1024 || s.label == "Leesblokken van 256" && best["ubatch"] != 512 {
			continue
		}
		if err := try(s.label, best.with(s.kv...), false, faster); err != nil {
			return err
		}
	}
	// Raden op basis van eerdere tekst: helpt vooral bij het herschrijven van code.
	base := t.Speed
	if err := try("Vooruit raden uit eerdere tekst", best.with("spec", "ngram-mod"), true, func(s speed) bool {
		return s.Edit > base.Edit*1.1 && s.Write > base.Write*0.97
	}); err != nil {
		return err
	}
	j.say("Snelste instellingen klaarzetten")
	if err := phoneStart(ctx, best); err != nil {
		return err
	}
	settings.Lock()
	settings.Models[model] = t
	settings.Unlock()
	saveSettings()
	return nil
}
