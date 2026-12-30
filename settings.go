package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type UI struct {
	Title        string   `json:"title"`
	Host         string   `json:"host"`
	Background   int64    `json:"background"`
	Hero         bool     `json:"hero"`
	System       bool     `json:"system"`
	HiddenGroups []string `json:"hiddenGroups"`
	Language     string   `json:"language"`
}

func decodeList(raw string) []string {
	out := []string{}
	_ = json.Unmarshal([]byte(raw), &out)
	return out
}

func (s *Store) list(key string) []string { return decodeList(s.Setting(key, "[]")) }

func (s *Store) allSettings() map[string]string {
	out := map[string]string{}
	rows, err := s.db.Query(`SELECT key,value FROM settings`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if rows.Scan(&k, &v) == nil {
			out[k] = v
		}
	}
	return out
}

func (s *Store) UI() UI {
	all := s.allSettings()
	get := func(key, def string) string {
		if v, ok := all[key]; ok {
			return v
		}
		return def
	}
	background, _ := strconv.ParseInt(get("background", "0"), 10, 64)
	return UI{
		Title:        get("title", "Vigie"),
		Host:         get("host_name", env("VIGIE_HOSTNAME", "serveur")),
		Background:   background,
		Hero:         get("home_hero", "1") == "1",
		System:       get("home_system", "1") == "1",
		HiddenGroups: decodeList(get("hidden_groups", "[]")),
		Language:     normalizeLanguage(get("language", os.Getenv("VIGIE_LANG"))),
	}
}

func (s *Store) setList(key string, values []string) error {
	if len(values) > 500 {
		return errors.New("liste trop longue")
	}
	if values == nil {
		values = []string{}
	}
	data, err := json.Marshal(values)
	if err != nil {
		return err
	}
	return s.SetSetting(key, string(data))
}

func (s *Store) setFlag(key string, on bool) error {
	v := "0"
	if on {
		v = "1"
	}
	return s.SetSetting(key, v)
}

func (s *Store) setName(key, value string) error {
	value = strings.TrimSpace(value)
	if utf8.RuneCountInString(value) > 40 {
		return errors.New("40 caractères au maximum")
	}
	if value == "" {
		_, err := s.db.Exec(`DELETE FROM settings WHERE key=?`, key)
		return err
	}
	return s.SetSetting(key, value)
}

func (s *Store) ContainerNames() ([]string, error) {
	rows, err := s.db.Query(`SELECT DISTINCT name FROM ctr_hourly`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

var dockerState struct {
	sync.Mutex
	ok      bool
	checked time.Time
	socket  string
}

func dockerAvailable() bool {
	if dockerSnapshot != "" {
		_, ok := loadSnapshot(dockerSnapshot, time.Now())
		return ok
	}
	dockerState.Lock()
	defer dockerState.Unlock()
	if dockerState.socket == dockerSocket && time.Since(dockerState.checked) < 30*time.Second {
		return dockerState.ok
	}
	c, err := net.DialTimeout("unix", dockerSocket, time.Second)
	if err == nil {
		c.Close()
	}
	dockerState.ok, dockerState.checked, dockerState.socket = err == nil, time.Now(), dockerSocket
	return dockerState.ok
}

const maxBackground = 8 << 20

func imageType(data []byte) string {
	switch t := http.DetectContentType(data); t {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
		return t
	}
	head := bytes.TrimSpace(data[:min(len(data), 1024)])
	if (bytes.HasPrefix(head, []byte("<svg")) || bytes.HasPrefix(head, []byte("<?xml"))) && bytes.Contains(data, []byte("<svg")) {
		return "image/svg+xml"
	}
	return ""
}

func (s *Server) backgroundFile() string { return filepath.Join(s.dataDir, "fond") }

func (s *Server) getBackground(w http.ResponseWriter, r *http.Request) {
	kind := s.st.Setting("background_type", "")
	f, err := os.Open(s.backgroundFile())
	if kind == "" || err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	h := w.Header()
	h.Set("Content-Type", kind)
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	h.Set("Cache-Control", "private, max-age=86400")
	_, _ = io.Copy(w, f)
}

func (s *Server) putBackground(w http.ResponseWriter, r *http.Request) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBackground))
	if err != nil {
		fail(w, http.StatusRequestEntityTooLarge, "image trop lourde (8 Mo au maximum)")
		return
	}
	kind := imageType(data)
	if kind == "" {
		fail(w, http.StatusBadRequest, "format non reconnu (PNG, JPEG, WebP, GIF ou SVG)")
		return
	}
	tmp := s.backgroundFile() + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		fail(w, http.StatusInternalServerError, "enregistrement impossible")
		return
	}
	if err := os.Rename(tmp, s.backgroundFile()); err != nil {
		fail(w, http.StatusInternalServerError, "enregistrement impossible")
		return
	}
	if err := s.st.SetSetting("background_type", kind); err != nil {
		saveError(w, err)
		return
	}
	if err := s.st.SetSetting("background", strconv.FormatInt(time.Now().UnixMilli(), 10)); err != nil {
		saveError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.st.UI())
}

func (s *Server) deleteBackground(w http.ResponseWriter, _ *http.Request) {
	_ = os.Remove(s.backgroundFile())
	for _, key := range []string{"background", "background_type"} {
		if _, err := s.st.db.Exec(`DELETE FROM settings WHERE key=?`, key); err != nil {
			saveError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, s.st.UI())
}

type containerChoice struct {
	Name    string `json:"name"`
	Label   string `json:"label,omitempty"`
	Hidden  bool   `json:"hidden"`
	Running bool   `json:"running"`
}

type machineChoices struct {
	ID    int64             `json:"id"`
	Name  string            `json:"name"`
	Live  bool              `json:"live"`
	Items []containerChoice `json:"items"`
}

func (s *Store) remoteNames(system int64) ([]string, error) {
	rows, err := s.db.Query(`SELECT name FROM agent_ctr WHERE system=?1 UNION SELECT name FROM agent_ctr_hourly WHERE system=?1`, system)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func (s *Server) choicesFor(system int64, names []string, running map[string]bool) []containerChoice {
	hidden := s.st.hiddenOn(system)
	for n := range hidden {
		names = append(names, n)
	}
	if !s.st.systemUnitsShown() {
		names = slices.DeleteFunc(names, isSystemUnit)
	}
	slices.Sort(names)
	out := []containerChoice{}
	for _, n := range slices.Compact(names) {
		out = append(out, containerChoice{Name: n, Hidden: hidden[n], Running: running[n]})
	}
	return out
}

func (s *Server) containers(ctx context.Context) []containerChoice {
	running := map[string]bool{}
	var names []string
	var found []struct {
		Names []string `json:"Names"`
		State string   `json:"State"`
	}
	if dockerSnapshot != "" {
		snap, _ := loadSnapshot(dockerSnapshot, time.Now())
		for _, c := range snap.States {
			names = append(names, c.Name)
			running[c.Name] = c.Running
		}
		if len(names) == 0 {
			names, _ = s.st.ContainerNames()
		}
	} else if dockerAvailable() && dockerGet(ctx, "/containers/json?all=true", &found) == nil {
		for _, c := range found {
			if len(c.Names) > 0 {
				n := strings.TrimPrefix(c.Names[0], "/")
				names = append(names, n)
				running[n] = c.State == "running"
			}
		}
	} else {
		names, _ = s.st.ContainerNames()
	}
	for _, c := range s.usage.units.sample(time.Now()) {
		names = append(names, c.Name)
		running[c.Name] = true
	}
	return s.choicesFor(0, names, running)
}

func (s *Server) machines(ctx context.Context, labels map[string]string) ([]machineChoices, error) {
	now := time.Now()
	others, err := s.st.Systems(now)
	if err != nil {
		return nil, err
	}
	out := []machineChoices{{ID: 0, Name: s.st.UI().Host, Live: dockerAvailable(), Items: s.containers(ctx)}}
	for _, o := range others {
		names, err := s.st.remoteNames(o.ID)
		if err != nil {
			return nil, err
		}
		running := map[string]bool{}
		for _, c := range o.containers {
			names = append(names, c.Name)
			running[c.Name] = true
		}
		out = append(out, machineChoices{ID: o.ID, Name: o.Name, Live: o.Online && o.Docker, Items: s.choicesFor(o.ID, names, running)})
	}
	for _, m := range out {
		for i := range m.Items {
			m.Items[i].Label = labels[m.Items[i].Name]
		}
	}
	return out, nil
}

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	channels, err := s.st.Channels()
	if err != nil {
		fail(w, http.StatusInternalServerError, "lecture impossible")
		return
	}
	routes, err := s.st.Routes()
	if err != nil {
		fail(w, http.StatusInternalServerError, "lecture impossible")
		return
	}
	machines, err := s.machines(r.Context(), s.containerLabels(s.st.SessionUser(r)))
	if err != nil {
		fail(w, http.StatusInternalServerError, "lecture impossible")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"channels":       channels,
		"routes":         routes,
		"alertsEnabled":  s.st.Setting("alerts_enabled", "1") == "1",
		"rules":          s.st.Rules(),
		"private":        s.st.Setting("private", "0") == "1",
		"ui":             s.st.UI(),
		"docker":         dockerAvailable(),
		"machines":       machines,
		"pterodactyl":    s.gameSettings(requestLanguage(w)),
		"update":         s.updateView(),
		"mutedUntil":     s.st.mutedUntil(time.Now().Unix()),
		"systemServices": s.st.systemUnitsShown(),
		"showDocker":     s.st.Setting("show_docker", "1") == "1",
		"showServices":   s.st.Setting("show_services", "1") == "1",
	})
}

func (s *Server) putSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		AlertsEnabled  *bool
		Title, Host    *string
		Language       *string
		Private        *bool
		Rules          *rulesPatch
		Hero, System   *bool
		GamesHome      *bool
		HiddenGroups   *[]string
		UpdateCheck    *bool
		UpdateAuto     *bool
		MuteMinutes    *int
		SystemServices *bool
		ShowDocker     *bool
		ShowServices   *bool
		Hide           *struct {
			System int64
			Names  []string
			Hidden bool
		}
		Alias *struct{ Name, Label string }
	}
	if !readJSON(w, r, &in) {
		return
	}
	var err error
	apply := func(f func() error) {
		if err == nil {
			err = f()
		}
	}
	if in.AlertsEnabled != nil {
		apply(func() error { return s.st.setFlag("alerts_enabled", *in.AlertsEnabled) })
	}
	if in.UpdateCheck != nil {
		apply(func() error { return s.st.setFlag("update_check", *in.UpdateCheck) })
	}
	if in.UpdateAuto != nil {
		apply(func() error {
			if err := s.st.setFlag("update_auto", *in.UpdateAuto); err != nil {
				return err
			}
			return s.autoUpdate()
		})
	}
	if in.ShowDocker != nil {
		apply(func() error { return s.st.setFlag("show_docker", *in.ShowDocker) })
	}
	if in.ShowServices != nil {
		apply(func() error { return s.st.setFlag("show_services", *in.ShowServices) })
	}
	if in.Hide != nil {
		apply(func() error { return s.st.setHidden(in.Hide.System, in.Hide.Names, in.Hide.Hidden) })
	}
	if in.SystemServices != nil {
		apply(func() error { return s.st.setFlag("system_services", *in.SystemServices) })
	}
	if in.MuteMinutes != nil {
		apply(func() error { return s.st.mute(*in.MuteMinutes, time.Now()) })
	}
	if in.Alias != nil {
		apply(func() error { return s.st.setAlias(in.Alias.Name, in.Alias.Label) })
	}
	if in.Private != nil {
		apply(func() error { return s.st.setFlag("private", *in.Private) })
	}
	if in.Rules != nil {
		apply(func() error { return s.st.SetRules(*in.Rules) })
	}
	if in.Language != nil {
		apply(func() error {
			lang := normalizeLanguage(*in.Language)
			if err := s.st.SetSetting("language", lang); err != nil {
				return err
			}
			setLanguage(lang)
			return nil
		})
	}
	if in.Title != nil {
		apply(func() error { return s.st.setName("title", *in.Title) })
	}
	if in.Host != nil {
		apply(func() error { return s.st.setName("host_name", *in.Host) })
	}
	if in.Hero != nil {
		apply(func() error { return s.st.setFlag("home_hero", *in.Hero) })
	}
	if in.System != nil {
		apply(func() error { return s.st.setFlag("home_system", *in.System) })
	}
	if in.GamesHome != nil {
		apply(func() error { return s.st.setFlag("ptero_home", *in.GamesHome) })
	}
	if in.HiddenGroups != nil {
		apply(func() error { return s.st.setList("hidden_groups", *in.HiddenGroups) })
	}
	if err != nil {
		saveError(w, err)
		return
	}
	s.getSettings(w, r)
}
