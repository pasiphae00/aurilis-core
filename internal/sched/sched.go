// Package sched runs the daemon's periodic jobs: plain code on a timer, never the model.
package sched

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"
)

// Job is something to do every so often.
type Job struct {
	Name  string
	Every time.Duration
	Run   func(ctx context.Context) error
}

// State is how a job has been doing, for the status report.
type State struct {
	Name      string    `json:"name"`
	Every     string    `json:"every"`
	LastRun   time.Time `json:"last_run,omitzero"`
	LastError string    `json:"last_error,omitempty"`
	Runs      int64     `json:"runs"`
	Failures  int64     `json:"failures"`
}

// Scheduler runs jobs until its context ends.
type Scheduler struct {
	log  *slog.Logger
	jobs []Job

	mu     sync.Mutex
	states map[string]*State
}

// New returns a Scheduler for jobs.
func New(log *slog.Logger, jobs ...Job) *Scheduler {
	s := &Scheduler{log: log, jobs: jobs, states: map[string]*State{}}
	for _, j := range jobs {
		s.states[j.Name] = &State{Name: j.Name, Every: j.Every.String()}
	}
	return s
}

// Run runs every job once now and then on its interval, each on its own goroutine, and
// returns when ctx ends and they have all stopped. A job that fails or panics is logged
// and runs again next time; one job can't stop another.
func (s *Scheduler) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, j := range s.jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			t := time.NewTicker(j.Every)
			defer t.Stop()
			for {
				s.once(ctx, j)
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				}
			}
		}()
	}
	wg.Wait()
}

func (s *Scheduler) once(ctx context.Context, j Job) {
	err := func() (err error) {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("panic: %v", r)
			}
		}()
		return j.Run(ctx)
	}()
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.states[j.Name]
	st.LastRun, st.Runs, st.LastError = time.Now(), st.Runs+1, ""
	if err != nil && ctx.Err() == nil {
		st.LastError, st.Failures = err.Error(), st.Failures+1
		s.log.Error("sched: job failed", "job", j.Name, "error", err)
	}
}

// Now runs one job at once, out of turn, and reports whether there is such a job. A job
// may then run twice close together; every job has to bear that anyway.
func (s *Scheduler) Now(ctx context.Context, name string) bool {
	for _, j := range s.jobs {
		if j.Name == name {
			s.once(ctx, j)
			return true
		}
	}
	return false
}

// States reports every job, by name.
func (s *Scheduler) States() []State {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]State, 0, len(s.states))
	for _, st := range s.states {
		out = append(out, *st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
