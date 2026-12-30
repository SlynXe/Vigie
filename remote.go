package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

const maxStates = 500

var errNoDocker = errors.New("Docker inaccessible")

func (s *Store) remoteReport(system int64) (Report, int64, error) {
	var raw string
	var seen int64
	var r Report
	if err := s.db.QueryRow(`SELECT report,last_seen FROM systems WHERE id=?`, system).Scan(&raw, &seen); err != nil {
		return r, 0, err
	}
	if raw == "" {
		return r, seen, nil
	}
	return r, seen, json.Unmarshal([]byte(raw), &r)
}

func (s *Store) probeRemote(system int64, name string, now time.Time) Result {
	r, seen, err := s.remoteReport(system)
	if errors.Is(err, sql.ErrNoRows) {
		return Result{Msg: say("Machine introuvable")}
	}
	if err != nil {
		return Result{Skip: true, Msg: translate(language(), err)}
	}
	if now.Sub(time.Unix(seen, 0)) >= offlineAfter {
		return Result{Skip: now.Sub(startedAt) < snapshotGrace, Msg: say("La machine ne répond plus")}
	}
	if len(r.States) == 0 {
		return Result{Msg: say("L'agent de cette machine n'envoie pas l'état des conteneurs : mets-le à jour et active Docker")}
	}
	return findContainer("system:"+strconv.FormatInt(system, 10)+"/", name, r.States, r.Sample.TS)
}

func findContainer(scope, name string, states []containerState, taken int64) Result {
	for _, c := range states {
		if c.Name == name {
			missing.Delete(scope + name)
			return stateResult(c)
		}
	}
	first, _ := missing.LoadOrStore(scope+name, taken)
	return Result{Skip: first.(int64) >= taken, Msg: say("Conteneur introuvable")}
}

func dockerContainers(ctx context.Context) (map[string]bool, error) {
	if !dockerAvailable() {
		return nil, errNoDocker
	}
	var found []struct {
		Names []string `json:"Names"`
		State string   `json:"State"`
	}
	if err := dockerGet(ctx, "/containers/json?all=true", &found); err != nil {
		return nil, err
	}
	running := map[string]bool{}
	for _, c := range found {
		if len(c.Names) > 0 {
			running[strings.TrimPrefix(c.Names[0], "/")] = c.State == "running"
		}
	}
	return running, nil
}

func (s *Server) dockerNames(ctx context.Context, system int64) ([]string, error) {
	var names []string
	switch {
	case system != 0:
		r, _, err := s.st.remoteReport(system)
		if err != nil {
			return nil, err
		}
		for _, c := range r.States {
			names = append(names, c.Name)
		}
	case dockerSnapshot != "":
		snap, _ := loadSnapshot(dockerSnapshot, time.Now())
		for _, c := range snap.States {
			names = append(names, c.Name)
		}
	case dockerAvailable():
		found, err := dockerContainers(ctx)
		if err != nil {
			return nil, err
		}
		names = slices.Collect(maps.Keys(found))
	}
	slices.Sort(names)
	return names, nil
}

func (s *Server) listContainers(w http.ResponseWriter, r *http.Request) {
	system, _ := strconv.ParseInt(r.URL.Query().Get("system"), 10, 64)
	names, err := s.dockerNames(r.Context(), system)
	if err != nil {
		saveError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"names": append([]string{}, names...)})
}
