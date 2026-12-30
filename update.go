package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

//go:embed VERSION
var versionFile string

var version = strings.TrimSpace(versionFile)

const (
	repository     = "SlynXe/Vigie"
	releasePage    = "https://github.com/" + repository + "/releases"
	checkEvery     = 12 * time.Hour
	updaterSilence = time.Minute
	updateTimeout  = 30 * time.Minute
	maxAutoTries   = 3
)

var releaseAPI = "https://api.github.com/repos/" + repository + "/releases/latest"

var releaseNumber = regexp.MustCompile(`^v?([0-9]{1,4})\.([0-9]{1,4})\.([0-9]{1,4})$`)

func parseVersion(v string) (out [3]int, ok bool) {
	m := releaseNumber.FindStringSubmatch(v)
	if m == nil {
		return out, false
	}
	for i := range out {
		out[i], _ = strconv.Atoi(m[i+1])
	}
	return out, true
}

func newer(candidate, current string) bool {
	a, okA := parseVersion(candidate)
	b, okB := parseVersion(current)
	if !okA || !okB {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}
	return false
}

func latestRelease(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, releaseAPI, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Vigie")
	req.Header.Set("Accept", "application/vnd.github+json")
	res, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return "", errorf("GitHub ne répond pas : %s", explain(err))
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", errorf("GitHub a répondu %d", res.StatusCode)
	}
	var release struct {
		Tag string `json:"tag_name"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&release); err != nil {
		return "", errors.New("réponse de GitHub illisible")
	}
	if _, ok := parseVersion(release.Tag); !ok {
		return "", errors.New("réponse de GitHub illisible")
	}
	return strings.TrimPrefix(release.Tag, "v"), nil
}

func (s *Server) checkUpdate(ctx context.Context) error {
	latest, err := latestRelease(ctx)
	if err != nil {
		return err
	}
	if err := s.st.SetSetting("update_latest", latest); err != nil {
		return err
	}
	if err := s.st.SetSetting("update_checked", strconv.FormatInt(time.Now().Unix(), 10)); err != nil {
		return err
	}
	if newer(latest, version) && s.st.Setting("update_notified", "") != latest && s.st.Rules().Update {
		if err := s.st.announceUpdate(latest, time.Now()); err != nil {
			return err
		}
		s.notify.Wake()
	}
	return s.autoUpdate()
}

func (s *Server) autoUpdate() error {
	v := s.updateView()
	if !v.Auto || !v.Available || !v.Updater || v.State == "running" {
		return nil
	}
	tried, count, _ := strings.Cut(s.st.Setting("update_tries", ""), " ")
	tries, _ := strconv.Atoi(count)
	if tried != v.Latest {
		tries = 0
	}
	if tries >= maxAutoTries {
		return nil
	}
	if err := s.st.SetSetting("update_tries", v.Latest+" "+strconv.Itoa(tries+1)); err != nil {
		return err
	}
	log.Print(say("installation automatique de la version %s", v.Latest))
	return s.requestUpdate()
}

func (s *Store) announceUpdate(latest string, now time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := queueEvent(tx, Event{Sources: []string{"update"}, Name: "Vigie", Type: "update", Target: releasePage + "/tag/v" + latest,
		TS: now.Unix(), Status: "info", Message: say("Version %s disponible (installée : %s)", latest, version)}, true); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO settings(key,value) VALUES('update_notified',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, latest); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Server) PollUpdates(ctx context.Context) {
	wait := 30 * time.Second
	failed := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = checkEvery
		if s.st.Setting("update_check", "1") != "1" {
			continue
		}
		err := s.checkUpdate(ctx)
		if err != nil && !failed && ctx.Err() == nil {
			log.Print(say("recherche de mise à jour : %v", err))
		}
		failed = err != nil
	}
}

type updateView struct {
	Current   string `json:"current"`
	Latest    string `json:"latest"`
	Page      string `json:"page"`
	Available bool   `json:"available"`
	Check     bool   `json:"check"`
	Auto      bool   `json:"auto"`
	Checked   int64  `json:"checked"`
	Updater   bool   `json:"updater"`
	State     string `json:"state"`
	Log       string `json:"log,omitempty"`
}

func updateDir() string { return os.Getenv("VIGIE_UPDATE_DIR") }

func recent(path string, limit time.Duration) bool {
	info, err := os.Stat(path)
	return err == nil && time.Since(info.ModTime()) < limit
}

func tail(path string, limit int) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return ""
	}
	data := make([]byte, min(info.Size(), int64(limit)))
	n, err := f.ReadAt(data, info.Size()-int64(len(data)))
	if err != nil && err != io.EOF {
		return ""
	}
	return strings.ToValidUTF8(string(data[:n]), "")
}

func (s *Server) updateView() updateView {
	v := updateView{Current: version, Latest: s.st.Setting("update_latest", ""), Page: releasePage, Check: s.st.Setting("update_check", "1") == "1", Auto: s.st.Setting("update_auto", "0") == "1"}
	v.Checked, _ = strconv.ParseInt(s.st.Setting("update_checked", "0"), 10, 64)
	v.Available = v.Check && newer(v.Latest, version)
	dir := updateDir()
	if dir == "" {
		return v
	}
	v.Updater = recent(filepath.Join(dir, "alive"), updaterSilence)
	status := strings.Fields(tail(filepath.Join(dir, "status"), 100))
	_, pending := os.Stat(filepath.Join(dir, "request"))
	switch {
	case pending == nil:
		v.State = "running"
	case len(status) == 2 && status[0] == "running" && recent(filepath.Join(dir, "status"), updateTimeout):
		v.State, v.Updater = "running", true
	case len(status) == 2 && status[0] == "failed" && status[1] != version:
		v.State, v.Log = "failed", tail(filepath.Join(dir, "log"), 1500)
	}
	return v
}

func (s *Server) requestUpdate() error {
	v := s.updateView()
	switch {
	case !v.Available:
		return errors.New("aucune mise à jour à installer")
	case !v.Updater:
		return errors.New("le service de mise à jour n'est pas actif")
	case v.State == "running":
		return errors.New("une mise à jour est déjà en cours")
	}
	path := filepath.Join(updateDir(), "request")
	if err := os.WriteFile(path+".tmp", []byte(v.Latest+"\n"), 0o644); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

func (s *Server) startUpdate(w http.ResponseWriter, _ *http.Request) {
	if err := s.requestUpdate(); err != nil {
		failErr(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
}

func (s *Server) lookForUpdate(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := s.checkUpdate(ctx); err != nil {
		failErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, s.updateView())
}
