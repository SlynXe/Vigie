package main

import (
	"context"
	"log"
	"sync"
	"time"
)

type Engine struct {
	st      *Store
	wake    func()
	mu      sync.Mutex
	next    map[int64]time.Time
	running map[int64]bool
	slots   chan struct{}
	list    []Monitor
	loaded  time.Time
	stale   bool
}

const reloadEvery = 5 * time.Second

func NewEngine(st *Store, wake func()) *Engine {
	return &Engine{st: st, wake: wake, next: map[int64]time.Time{}, running: map[int64]bool{}, slots: make(chan struct{}, 8)}
}

func (e *Engine) Poke(id int64) {
	e.mu.Lock()
	delete(e.next, id)
	e.stale = true
	e.mu.Unlock()
}

func (e *Engine) Run(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	purge := time.NewTicker(time.Hour)
	defer tick.Stop()
	defer purge.Stop()
	if err := e.st.Purge(time.Now()); err != nil {
		log.Print(say("purge : %v", err))
	}
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-purge.C:
			if err := e.st.Purge(now); err != nil {
				log.Print(say("purge : %v", err))
			}
		case now := <-tick.C:
			e.dispatch(ctx, now)
		}
	}
}

func (e *Engine) dispatch(ctx context.Context, now time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.stale || now.Sub(e.loaded) >= reloadEvery {
		list, err := e.st.Monitors()
		if err != nil {
			log.Print(say("lecture des sondes : %v", err))
			return
		}
		e.list, e.loaded, e.stale = list, now, false
	}
	for _, m := range e.list {
		if !m.Enabled || e.running[m.ID] || now.Before(e.next[m.ID]) {
			continue
		}
		e.running[m.ID] = true
		go e.run(ctx, m)
	}
}

func (e *Engine) run(ctx context.Context, m Monitor) {
	e.slots <- struct{}{}
	defer func() { <-e.slots }()
	start := time.Now()
	var r Result
	if m.System != 0 {
		r = e.st.probeRemote(m.System, m.Target, start)
	} else {
		r = Probe(ctx, m)
	}
	delay := time.Duration(m.Interval) * time.Second
	if ctx.Err() == nil && !r.Skip {
		recorded, err := e.st.Record(m.ID, r.OK, r.Ms, r.Msg, time.Now())
		if err != nil {
			log.Print(say("sonde %q : %v", m.Name, err))
		}
		if recorded.Event {
			log.Print(say("sonde %q : changement d'état (%s)", m.Name, r.Msg))
			e.wake()
		}
		if r.CertExpiry != 0 && r.CertExpiry != m.CertExpiry {
			if err := e.st.SetCertExpiry(m.ID, r.CertExpiry); err != nil {
				log.Print(say("sonde %q : %v", m.Name, err))
			}
		}
		if !r.OK && recorded.Status != "down" {
			delay = time.Duration(m.RetryInterval) * time.Second
		}
	}
	if r.Skip {
		delay = 10 * time.Second
	}
	e.mu.Lock()
	e.running[m.ID] = false
	e.next[m.ID] = start.Add(delay)
	e.mu.Unlock()
}
