package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const systemSchema = `
CREATE TABLE IF NOT EXISTS systems(id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, token_hash TEXT NOT NULL UNIQUE,
	last_seen INTEGER NOT NULL DEFAULT 0, report TEXT NOT NULL DEFAULT '', url TEXT NOT NULL DEFAULT '', secret TEXT NOT NULL DEFAULT '');
`

const offlineAfter = 45 * time.Second

type Report struct {
	Sample     Sample           `json:"sample"`
	Info       HostInfo         `json:"info"`
	Containers []ServiceUsage   `json:"containers,omitempty"`
	States     []containerState `json:"states,omitempty"`
}

type SystemView struct {
	ID         int64    `json:"id"`
	Name       string   `json:"name"`
	Online     bool     `json:"online"`
	LastSeen   int64    `json:"lastSeen"`
	Sample     *Sample  `json:"sample"`
	Info       HostInfo `json:"info"`
	Pull       bool     `json:"pull"`
	Docker     bool     `json:"docker"`
	Follow     bool     `json:"follow"`
	containers []ServiceUsage
}

func (s *Store) Systems(now time.Time) ([]SystemView, error) {
	rows, err := s.db.Query(`SELECT id,name,last_seen,report,url<>'',docker FROM systems ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SystemView{}
	for rows.Next() {
		var v SystemView
		var raw string
		if err := rows.Scan(&v.ID, &v.Name, &v.LastSeen, &raw, &v.Pull, &v.Follow); err != nil {
			return nil, err
		}
		var r Report
		if raw != "" && json.Unmarshal([]byte(raw), &r) == nil {
			v.Sample, v.Info = &r.Sample, r.Info
		}
		v.Online = v.LastSeen > 0 && now.Sub(time.Unix(v.LastSeen, 0)) < offlineAfter
		list := r.Containers
		if !v.Follow {
			list = onlyUnits(list)
		}
		if v.Online && len(list) > 0 {
			v.Docker, v.containers = true, list
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func agentAddress(raw string) (string, error) {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Path != "" || u.User != nil || u.RawQuery != "" {
		return "", errors.New("l'adresse de l'agent doit être de la forme http://adresse:8096")
	}
	return raw, nil
}

func (s *Store) AddSystem(name, address string) (int64, string, error) {
	name, err := shortName(name)
	if err != nil {
		return 0, "", err
	}
	if address, err = agentAddress(address); err != nil {
		return 0, "", err
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM systems`).Scan(&n); err != nil {
		return 0, "", err
	}
	if n >= 50 {
		return 0, "", errors.New("50 systèmes au maximum")
	}
	token, err := newToken()
	if err != nil {
		return 0, "", err
	}
	accepted, secret := token, ""
	if address != "" {
		if accepted, err = newToken(); err != nil {
			return 0, "", err
		}
		secret = token
	}
	res, err := s.db.Exec(`INSERT INTO systems(name,token_hash,url,secret) VALUES(?,?,?,?)`, name, hashToken(accepted), address, s.vault.seal("systems", secret))
	if err != nil {
		return 0, "", err
	}
	id, err := res.LastInsertId()
	return id, token, err
}

func (s *Store) RenameSystem(id int64, name string) error {
	name, err := shortName(name)
	if err != nil {
		return err
	}
	res, err := s.db.Exec(`UPDATE systems SET name=? WHERE id=?`, name, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *Store) SetSystemDocker(id int64, on bool) error {
	res, err := s.db.Exec(`UPDATE systems SET docker=? WHERE id=?`, on, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *Store) systemByID(id int64, now time.Time) (SystemView, error) {
	list, err := s.Systems(now)
	for _, system := range list {
		if system.ID == id {
			return system, nil
		}
	}
	return SystemView{}, err
}

func (s *Store) DeleteSystem(id int64) error {
	res, err := s.db.Exec(`DELETE FROM systems WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	for _, q := range []string{`DELETE FROM agent_host WHERE system=?`, `DELETE FROM agent_host_hourly WHERE system=?`,
		`DELETE FROM agent_ctr WHERE system=?`, `DELETE FROM agent_ctr_hourly WHERE system=?`} {
		if _, err := s.db.Exec(q, id); err != nil {
			return err
		}
	}
	if _, err := s.db.Exec(`DELETE FROM routes WHERE source=?`, "sys:"+strconv.FormatInt(id, 10)); err != nil {
		return err
	}
	if err := s.forgetHidden(id); err != nil {
		return err
	}
	return s.clearAlarms("sys:" + strconv.FormatInt(id, 10) + ":")
}

func (s *Store) systemByToken(token string) (id int64, err error) {
	err = s.db.QueryRow(`SELECT id FROM systems WHERE token_hash=?`, hashToken(token)).Scan(&id)
	return
}

type agents struct {
	mu   sync.Mutex
	avg  map[int64]*minuteAverage
	when map[int64]int64
	ctr  map[int64][]ServiceUsage
}

func (a *agents) add(st *Store, id int64, sample Sample, containers []ServiceUsage, now time.Time) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.avg == nil {
		a.avg, a.when, a.ctr = map[int64]*minuteAverage{}, map[int64]int64{}, map[int64][]ServiceUsage{}
	}
	minute := now.Unix() / 60
	avg := a.avg[id]
	if avg != nil && a.when[id] != minute {
		if err := st.AddHost(id, a.when[id]*60, avg.result()); err != nil {
			return err
		}
		if list := a.ctr[id]; len(list) > 0 {
			if err := st.AddContainers(id, a.when[id]*60, list); err != nil {
				return err
			}
		}
		avg = nil
	}
	if avg == nil {
		avg = &minuteAverage{}
		a.avg[id], a.when[id] = avg, minute
	}
	avg.add(sample.values())
	a.ctr[id] = containers
	return nil
}

func (r *Report) sanitize() {
	clamp := func(v *float64, top float64) { *v = min(max(*v, 0), top) }
	s := &r.Sample
	for _, v := range []*float64{&s.CPU, &s.RAM, &s.Disk} {
		clamp(v, 100)
	}
	for _, v := range []*float64{&s.Load, &s.Load5, &s.Load15} {
		clamp(v, 1e6)
	}
	for _, v := range []*float64{s.DiskRead, s.DiskWrite, s.NetRx, s.NetTx, s.Temp} {
		if v != nil {
			clamp(v, 1e12)
		}
	}
	short := func(v string) string {
		if len(v) > 120 {
			return strings.ToValidUTF8(v[:120], "")
		}
		return v
	}
	r.Info.OS, r.Info.CPU = short(r.Info.OS), short(r.Info.CPU)
	if len(r.Containers) > 200 {
		r.Containers = r.Containers[:200]
	}
	if len(r.States) > maxStates {
		r.States = r.States[:maxStates]
	}
	for i := range r.States {
		c := &r.States[i]
		c.Name, c.Status, c.Health = short(c.Name), short(c.Status), short(c.Health)
	}
	for i := range r.Containers {
		c := &r.Containers[i]
		c.Name = short(c.Name)
		for _, v := range []*float64{c.CPU, c.Rx, c.Tx} {
			if v != nil {
				clamp(v, 1e12)
			}
		}
	}
}

func (s *Server) agentReport(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	id, err := s.st.systemByToken(token)
	if !ok || token == "" || err != nil {
		fail(w, http.StatusUnauthorized, "jeton inconnu")
		return
	}
	var report Report
	if !readJSON(w, r, &report) {
		return
	}
	s.st.seenFrom(id, clientIP(r))
	if err := s.ingest(id, report, time.Now()); err != nil {
		fail(w, http.StatusInternalServerError, "enregistrement impossible")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) ingest(id int64, report Report, now time.Time) error {
	report.sanitize()
	report.Sample.TS = now.Unix()
	data, err := json.Marshal(report)
	if err != nil {
		return err
	}
	var follow bool
	if err := s.st.db.QueryRow(`UPDATE systems SET last_seen=?,report=? WHERE id=? RETURNING docker`, now.Unix(), string(data), id).Scan(&follow); err != nil {
		return err
	}
	if !follow {
		report.Containers = onlyUnits(report.Containers)
	}
	return s.agents.add(s.st, id, report.Sample, s.st.keptUsage(report.Containers), now)
}

type agentTarget struct {
	id        int64
	name, url string
	secret    string
}

func (s *Store) agentTargets() ([]agentTarget, error) {
	rows, err := s.db.Query(`SELECT id,name,url,secret FROM systems WHERE url<>''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []agentTarget
	for rows.Next() {
		var t agentTarget
		if err := rows.Scan(&t.id, &t.name, &t.url, &t.secret); err != nil {
			return nil, err
		}
		if t.secret, err = s.vault.open("systems", t.secret); err != nil {
			t.secret = ""
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func fetchReport(ctx context.Context, client *http.Client, t agentTarget) (Report, error) {
	var report Report
	if t.secret == "" {
		return report, errUnreadable
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.url+"/metrics", nil)
	if err != nil {
		return report, errors.New("adresse illisible")
	}
	req.Header.Set("Authorization", "Bearer "+t.secret)
	res, err := client.Do(req)
	if err != nil {
		return report, errors.New(explain(err))
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return report, errors.New("jeton refusé par l'agent")
	default:
		return report, errorf("l'agent a répondu %d", res.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 16<<10)).Decode(&report); err != nil {
		return report, errors.New("réponse de l'agent illisible")
	}
	return report, nil
}

func agentClient() *http.Client { return noRedirectClient(8 * time.Second) }

func (s *Server) poll(ctx context.Context, client *http.Client, problems *sync.Map) {
	targets, err := s.st.agentTargets()
	if err != nil {
		log.Print(say("systèmes : %v", err))
		return
	}
	var wg sync.WaitGroup
	for _, t := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			report, err := fetchReport(ctx, client, t)
			if err == nil {
				err = s.ingest(t.id, report, time.Now())
			}
			if old, _ := problems.Load(t.id); err != nil {
				if old != err.Error() && ctx.Err() == nil {
					log.Print(say("système %q : %v", t.name, err))
				}
				problems.Store(t.id, err.Error())
			} else if old != nil {
				problems.Delete(t.id)
				log.Print(say("système %q : de nouveau joignable", t.name))
			}
		}()
	}
	wg.Wait()
}

func (s *Server) PollAgents(ctx context.Context) {
	client, problems := agentClient(), &sync.Map{}
	tick := time.NewTicker(reportEvery)
	defer tick.Stop()
	for {
		s.poll(ctx, client, problems)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (s *Server) allSystems(host string, now time.Time) ([]SystemView, error) {
	others, err := s.st.Systems(now)
	if err != nil {
		return nil, err
	}
	local := s.metrics.Last()
	return append([]SystemView{{ID: 0, Name: host, Online: true, LastSeen: now.Unix(), Sample: &local, Info: s.info}}, others...), nil
}

func (s *Server) addSystem(w http.ResponseWriter, r *http.Request) {
	var in struct{ Name, Address string }
	if !readJSON(w, r, &in) {
		return
	}
	id, token, err := s.st.AddSystem(in.Name, in.Address)
	if err != nil {
		saveError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "token": token})
}

func (s *Server) renameSystem(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name   *string
		Docker *bool
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Name != nil {
		if err := s.st.RenameSystem(pathID(r), *in.Name); err != nil {
			saveError(w, err)
			return
		}
	}
	if in.Docker != nil {
		if err := s.st.SetSystemDocker(pathID(r), *in.Docker); err != nil {
			saveError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) deleteSystem(w http.ResponseWriter, r *http.Request) {
	if err := s.st.DeleteSystem(pathID(r)); err != nil {
		saveError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
