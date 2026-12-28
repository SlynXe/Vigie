package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const snapshotFresh = 60 * time.Second

type containerState struct {
	Name       string `json:"name"`
	Running    bool   `json:"running"`
	Restarting bool   `json:"restarting"`
	Paused     bool   `json:"paused"`
	Status     string `json:"status"`
	Health     string `json:"health"`
}

type snapshot struct {
	TS         int64            `json:"t"`
	Containers []ServiceUsage   `json:"containers"`
	States     []containerState `json:"states,omitempty"`
}

var (
	dockerSnapshot string
	startedAt      = time.Now()
)

const snapshotGrace = 45 * time.Second

func snapshotPath() string { return filepath.Join(env("VIGIE_DATA", "data"), "containers.json") }

func writeSnapshot(path string, list []ServiceUsage, states []containerState, now time.Time) error {
	data, err := json.Marshal(snapshot{now.Unix(), list, states})
	if err != nil {
		return err
	}
	if err := os.WriteFile(path+".tmp", data, 0o644); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

func loadSnapshot(path string, now time.Time) (snapshot, bool) {
	var s snapshot
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &s) != nil || now.Sub(time.Unix(s.TS, 0)) > snapshotFresh {
		return snapshot{}, false
	}
	return s, true
}

func readSnapshot(path string, now time.Time) []ServiceUsage {
	s, _ := loadSnapshot(path, now)
	return s.Containers
}

func containerStates(ctx context.Context) ([]containerState, error) {
	var found []struct {
		ID    string   `json:"Id"`
		Names []string `json:"Names"`
	}
	if err := dockerGet(ctx, "/containers/json?all=true", &found); err != nil {
		return nil, err
	}
	out := []containerState{}
	for _, c := range found {
		if len(c.Names) == 0 || !containerName.MatchString(c.ID) {
			continue
		}
		var info struct {
			State struct {
				Running    bool
				Restarting bool
				Paused     bool
				Status     string
				Health     *struct{ Status string }
			}
		}
		if dockerGet(ctx, "/containers/"+c.ID+"/json", &info) != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			continue
		}
		s := info.State
		state := containerState{Name: strings.TrimPrefix(c.Names[0], "/"), Running: s.Running,
			Restarting: s.Restarting, Paused: s.Paused, Status: s.Status}
		if s.Health != nil {
			state.Health = s.Health.Status
		}
		out = append(out, state)
	}
	return out, nil
}

func runCollector() error {
	if !dockerAvailable() {
		return errors.New("socket Docker inaccessible : vérifie le montage et DOCKER_GID")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var usage Usage
	path := snapshotPath()
	tick := time.NewTicker(reportEvery)
	defer tick.Stop()
	log.Print(say("Agent Vigie : relevé des conteneurs"))
	problem := ""
	for {
		sub, cancel := context.WithTimeout(ctx, reportEvery)
		list, err := usage.sample(sub)
		var states []containerState
		if err == nil {
			states, err = containerStates(sub)
		}
		cancel()
		if err == nil {
			err = writeSnapshot(path, list, states, time.Now())
		}
		switch {
		case err != nil && err.Error() != problem && ctx.Err() == nil:
			problem = err.Error()
			log.Print(say("relevé impossible : %v", err))
		case err == nil && problem != "":
			problem = ""
			log.Print(say("relevé rétabli"))
		}
		select {
		case <-ctx.Done():
			_ = os.Remove(path)
			return nil
		case <-tick.C:
		}
	}
}
