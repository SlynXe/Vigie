package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

type ServiceUsage struct {
	Name   string   `json:"name"`
	Label  string   `json:"label,omitempty"`
	Hidden bool     `json:"hidden,omitempty"`
	CPU    *float64 `json:"cpu"`
	Mem    uint64   `json:"mem"`
	Rx     *float64 `json:"rx"`
	Tx     *float64 `json:"tx"`
}

type reading struct {
	at          time.Time
	cpu, system uint64
	rx, tx      uint64
	hasNet      bool
}

type Usage struct {
	units unitReader
	mu    sync.Mutex
	prev  map[string]reading
	cache []ServiceUsage
	at    time.Time
}

var errNoSnapshot = errors.New("relevé Docker indisponible : vérifie le conteneur vigie-docker")

func dockerGet(ctx context.Context, path string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker"+path, nil)
	if err != nil {
		return err
	}
	res, err := dockerClient().Do(req)
	if err != nil {
		return errorf("Docker ne répond pas : %s", explain(err))
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return errors.New("Docker a refusé la demande")
	}
	return json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(v)
}

func (u *Usage) Get(ctx context.Context) ([]ServiceUsage, error) {
	if dockerSnapshot != "" {
		return u.sample(ctx)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if time.Since(u.at) < 5*time.Second {
		return u.cache, nil
	}
	if time.Since(u.at) > 30*time.Second {
		if _, err := u.sample(ctx); err != nil {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	list, err := u.sample(ctx)
	if err != nil {
		return nil, err
	}
	u.cache, u.at = list, time.Now()
	return list, nil
}

func (u *Usage) sample(ctx context.Context) ([]ServiceUsage, error) {
	if dockerSnapshot != "" {
		s, ok := loadSnapshot(dockerSnapshot, time.Now())
		if !ok {
			return nil, errNoSnapshot
		}
		return s.Containers, nil
	}
	var containers []struct {
		ID    string   `json:"Id"`
		Names []string `json:"Names"`
	}
	if err := dockerGet(ctx, "/containers/json", &containers); err != nil {
		return nil, err
	}
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		slots = make(chan struct{}, 4)
		next  = map[string]reading{}
		out   = []ServiceUsage{}
	)
	for _, c := range containers {
		if len(c.Names) == 0 || !containerName.MatchString(c.ID) {
			continue
		}
		name := strings.TrimPrefix(c.Names[0], "/")
		wg.Add(1)
		slots <- struct{}{}
		go func(id string) {
			defer func() { <-slots; wg.Done() }()
			var s struct {
				CPU struct {
					Usage struct {
						Total uint64 `json:"total_usage"`
					} `json:"cpu_usage"`
					System uint64 `json:"system_cpu_usage"`
				} `json:"cpu_stats"`
				Memory struct {
					Usage uint64            `json:"usage"`
					Stats map[string]uint64 `json:"stats"`
				} `json:"memory_stats"`
				Networks map[string]struct {
					Rx uint64 `json:"rx_bytes"`
					Tx uint64 `json:"tx_bytes"`
				} `json:"networks"`
			}
			if dockerGet(ctx, "/containers/"+id+"/stats?stream=false&one-shot=true", &s) != nil {
				return
			}
			now := reading{at: time.Now(), cpu: s.CPU.Usage.Total, system: s.CPU.System, hasNet: len(s.Networks) > 0}
			for _, n := range s.Networks {
				now.rx += n.Rx
				now.tx += n.Tx
			}
			usage := ServiceUsage{Name: name, Mem: s.Memory.Usage}
			if cache := s.Memory.Stats["inactive_file"]; cache < usage.Mem {
				usage.Mem -= cache
			}
			mu.Lock()
			defer mu.Unlock()
			if old, ok := u.prev[id]; ok {
				if now.system > old.system && now.cpu >= old.cpu {
					p := 100 * float64(now.cpu-old.cpu) / float64(now.system-old.system)
					usage.CPU = &p
				}
				if sec := now.at.Sub(old.at).Seconds(); sec > 0 && now.hasNet && now.rx >= old.rx && now.tx >= old.tx {
					rx, tx := float64(now.rx-old.rx)/sec, float64(now.tx-old.tx)/sec
					usage.Rx, usage.Tx = &rx, &tx
				}
			}
			next[id] = now
			out = append(out, usage)
		}(c.ID)
	}
	wg.Wait()
	u.prev = next
	slices.SortFunc(out, func(a, b ServiceUsage) int {
		switch {
		case a.Mem > b.Mem:
			return -1
		case a.Mem < b.Mem:
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out, nil
}

func (u *Usage) Local(ctx context.Context) ([]ServiceUsage, error) {
	var list []ServiceUsage
	var err error
	if dockerAvailable() {
		list, err = u.Get(ctx)
	}
	units := u.units.sample(time.Now())
	if err != nil && len(units) == 0 {
		return nil, err
	}
	return append(slices.Clone(list), units...), nil
}

func (u *Usage) Record(ctx context.Context, st *Store) {
	failed := false
	if dockerAvailable() {
		_, _ = u.sample(ctx)
	}
	u.units.sample(time.Now())
	next := time.Now().Add(2 * time.Second)
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(next)):
		}
		now := time.Now()
		next = now.Truncate(time.Minute).Add(90 * time.Second)
		var list []ServiceUsage
		var err error
		if dockerAvailable() {
			sub, cancel := context.WithTimeout(ctx, 20*time.Second)
			list, err = u.sample(sub)
			cancel()
		}
		all := append(slices.Clone(list), st.keptUsage(u.units.sample(now))...)
		if len(all) == 0 && err == nil {
			continue
		}
		if stored := st.AddContainers(0, now.Unix()/60*60, all); stored != nil {
			err = stored
		}
		if err != nil && !failed && ctx.Err() == nil {
			log.Print(say("historique des conteneurs : %v", err))
		}
		failed = err != nil
	}
}
