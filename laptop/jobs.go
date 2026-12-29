package main

import (
	"context"
	"sync"
	"time"
)

// job is iets dat even duurt: een download, een overdracht, een meting of een afbeelding.
type job struct {
	ID     int64   `json:"id"`
	Kind   string  `json:"kind"`
	Name   string  `json:"name"`
	Text   string  `json:"text"`
	Done   int64   `json:"done"`
	Total  int64   `json:"total"`
	Speed  float64 `json:"speed"`
	State  string  `json:"state"` // bezig, klaar, fout
	Error  string  `json:"error,omitempty"`
	Result any     `json:"result,omitempty"`

	cancel context.CancelFunc
	t0     time.Time
	d0     int64
}

var jobs = struct {
	sync.Mutex
	list []*job
	next int64
}{next: 1}

func startJob(kind, name string, run func(ctx context.Context, j *job) error) (*job, bool) {
	jobs.Lock()
	defer jobs.Unlock()
	for _, x := range jobs.list {
		if x.State == "bezig" && x.Kind == kind && (x.Name == name || kind == "meting" || kind == "beeld") {
			return x, false
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	j := &job{ID: jobs.next, Kind: kind, Name: name, State: "bezig", cancel: cancel, t0: time.Now()}
	jobs.next++
	jobs.list = append(jobs.list, j)
	if len(jobs.list) > 40 {
		jobs.list = jobs.list[len(jobs.list)-40:]
	}
	go func() {
		err := run(ctx, j)
		jobs.Lock()
		defer jobs.Unlock()
		switch {
		case ctx.Err() != nil:
			j.State, j.Error = "fout", "Gestopt"
		case err != nil:
			j.State, j.Error = "fout", err.Error()
		default:
			j.State = "klaar"
		}
		cancel()
	}()
	return j, true
}

func (j *job) say(text string) { jobs.Lock(); j.Text = text; jobs.Unlock() }
func (j *job) progress(done, total int64) {
	jobs.Lock()
	defer jobs.Unlock()
	if done < j.Done || j.Total != total {
		j.t0, j.d0 = time.Now(), done
	}
	j.Done, j.Total = done, total
	if s := time.Since(j.t0).Seconds(); s > 1 {
		j.Speed = float64(done-j.d0) / s
	}
}

func jobList() []job {
	jobs.Lock()
	defer jobs.Unlock()
	out := []job{}
	for _, j := range jobs.list {
		out = append(out, *j)
	}
	return out
}
