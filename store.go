package main

import (
	"database/sql"
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

const (
	keepRaw    = 7 * 24 * time.Hour
	keepHourly = 90 * 24 * time.Hour
	keepEvents = 365 * 24 * time.Hour
)

const schema = `
CREATE TABLE IF NOT EXISTS users(id INTEGER PRIMARY KEY, username TEXT NOT NULL UNIQUE, pass_hash TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS sessions(token_hash TEXT PRIMARY KEY, user_id INTEGER NOT NULL, expires INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS settings(key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS cards(
	id INTEGER PRIMARY KEY, title TEXT NOT NULL, description TEXT NOT NULL DEFAULT '', grp TEXT NOT NULL DEFAULT '',
	pos INTEGER NOT NULL DEFAULT 0, icon TEXT NOT NULL DEFAULT '', url_lan TEXT NOT NULL DEFAULT '',
	url_ts TEXT NOT NULL DEFAULT '', monitor_id INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS monitors(
	id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, grp TEXT NOT NULL DEFAULT '', pos INTEGER NOT NULL DEFAULT 0,
	type TEXT NOT NULL, target TEXT NOT NULL, interval_s INTEGER NOT NULL, timeout_s INTEGER NOT NULL,
	retries INTEGER NOT NULL, retry_s INTEGER NOT NULL, codes TEXT NOT NULL DEFAULT '200-299',
	ignore_tls INTEGER NOT NULL DEFAULT 0, enabled INTEGER NOT NULL DEFAULT 1, alerts INTEGER NOT NULL DEFAULT 1,
	status TEXT NOT NULL DEFAULT 'unknown', since INTEGER NOT NULL DEFAULT 0, fails INTEGER NOT NULL DEFAULT 0,
	fail_since INTEGER NOT NULL DEFAULT 0, last_check INTEGER NOT NULL DEFAULT 0, last_ms INTEGER NOT NULL DEFAULT 0,
	last_msg TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS checks(monitor_id INTEGER NOT NULL, ts INTEGER NOT NULL, ok INTEGER NOT NULL, ms INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS checks_idx ON checks(monitor_id, ts);
CREATE TABLE IF NOT EXISTS checks_hourly(
	monitor_id INTEGER NOT NULL, hour INTEGER NOT NULL, total INTEGER NOT NULL, ok INTEGER NOT NULL,
	ms_sum INTEGER NOT NULL, PRIMARY KEY(monitor_id, hour)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS events(
	id INTEGER PRIMARY KEY AUTOINCREMENT, monitor_id INTEGER NOT NULL, name TEXT NOT NULL, type TEXT NOT NULL,
	target TEXT NOT NULL, ts INTEGER NOT NULL, status TEXT NOT NULL, message TEXT NOT NULL,
	duration INTEGER NOT NULL DEFAULT 0, notify TEXT NOT NULL, attempts INTEGER NOT NULL DEFAULT 0);
`

type Store struct {
	db      *sql.DB
	vault   vault
	beatsMu sync.Mutex
	beats   map[int64][]Beat
}

func OpenStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	keys, err := openVault(dir)
	if err != nil {
		return nil, errorf("chiffrement de la base : %w", err)
	}
	path := filepath.ToSlash(filepath.Join(dir, "vigie.db"))
	dsn := "file:" + path + "?_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)" +
		"&_pragma=synchronous(NORMAL)&_pragma=cache_size(-1024)&_pragma=secure_delete(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(2)
	if _, err := db.Exec(schema + historySchema() + channelSchema + systemSchema + alarmSchema + panelSchema + routeSchema); err != nil {
		db.Close()
		return nil, errorf("initialisation de la base : %w", err)
	}
	_ = os.Chmod(filepath.Join(dir, "vigie.db"), 0o600)
	st := &Store{db: db, vault: keys, beats: map[int64][]Beat{}}
	if err := st.ensureColumns(); err != nil {
		db.Close()
		return nil, errorf("mise à jour de la base : %w", err)
	}
	if err := st.migrateWebhook(); err != nil {
		db.Close()
		return nil, errorf("reprise du webhook : %w", err)
	}
	if err := st.migratePanel(); err != nil {
		db.Close()
		return nil, errorf("reprise du panel : %w", err)
	}
	if err := st.migrateHidden(); err != nil {
		db.Close()
		return nil, errorf("reprise des lignes masquées : %w", err)
	}
	if err := st.sealSecrets(); err != nil {
		db.Close()
		return nil, errorf("chiffrement de la base : %w", err)
	}
	return st, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) ensureColumns() error {
	for _, c := range []struct{ table, column, kind string }{
		{"systems", "url", "TEXT NOT NULL DEFAULT ''"},
		{"systems", "seen", "TEXT NOT NULL DEFAULT ''"},
		{"systems", "secret", "TEXT NOT NULL DEFAULT ''"},
		{"systems", "docker", "INTEGER NOT NULL DEFAULT 1"},
		{"monitors", "cert_expiry", "INTEGER NOT NULL DEFAULT 0"},
		{"monitors", "connect", "TEXT NOT NULL DEFAULT ''"},
		{"monitors", "system", "INTEGER NOT NULL DEFAULT 0"},
		{"channels", "fallback", "INTEGER NOT NULL DEFAULT 1"},
		{"channels", "style", "TEXT NOT NULL DEFAULT ''"},
	} {
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name=?`, c.table, c.column).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			if _, err := s.db.Exec(`ALTER TABLE ` + c.table + ` ADD COLUMN ` + c.column + ` ` + c.kind); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Store) SetCertExpiry(id, expiry int64) error {
	_, err := s.db.Exec(`UPDATE monitors SET cert_expiry=? WHERE id=?`, expiry, id)
	return err
}

type querier interface {
	QueryRow(string, ...any) *sql.Row
}

func setting(q querier, key, def string) string {
	var v string
	if err := q.QueryRow(`SELECT value FROM settings WHERE key=?`, key).Scan(&v); err != nil {
		return def
	}
	return v
}

func (s *Store) Setting(key, def string) string { return setting(s.db, key, def) }

func (s *Store) SetSetting(key, value string) error {
	_, err := s.db.Exec(`INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

type Monitor struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	Group         string `json:"group"`
	Pos           int    `json:"pos"`
	Type          string `json:"type"`
	Target        string `json:"target"`
	Interval      int    `json:"interval"`
	Timeout       int    `json:"timeout"`
	Retries       int    `json:"retries"`
	RetryInterval int    `json:"retryInterval"`
	Codes         string `json:"codes"`
	IgnoreTLS     bool   `json:"ignoreTls"`
	Connect       string `json:"connect"`
	System        int64  `json:"system"`
	Enabled       bool   `json:"enabled"`
	Alerts        bool   `json:"alerts"`

	Status     string `json:"status"`
	Since      int64  `json:"since"`
	Fails      int    `json:"fails"`
	FailSince  int64  `json:"-"`
	LastCheck  int64  `json:"lastCheck"`
	LastMs     int    `json:"lastMs"`
	LastMsg    string `json:"lastMsg"`
	CertExpiry int64  `json:"certExpiry"`
}

func NewMonitor() Monitor {
	return Monitor{Interval: 60, Timeout: 10, Retries: 2, RetryInterval: 60, Codes: "200-299", Enabled: true, Alerts: true}
}

var containerName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
var hostName = regexp.MustCompile(`^[a-zA-Z0-9_.:-]+$`)

func (m *Monitor) Validate() error {
	m.Name, m.Group = strings.TrimSpace(m.Name), strings.TrimSpace(m.Group)
	m.Target, m.Codes = strings.TrimSpace(m.Target), strings.TrimSpace(m.Codes)
	if m.Name == "" || len(m.Name) > 80 {
		return errors.New("il faut un nom (80 caractères au maximum)")
	}
	if len(m.Group) > 80 || len(m.Target) > 500 {
		return errors.New("texte trop long")
	}
	switch m.Type {
	case "http":
		u, err := url.Parse(m.Target)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return errors.New("l'adresse doit commencer par http:// ou https://")
		}
	case "tcp":
		host, port, err := net.SplitHostPort(m.Target)
		p, perr := strconv.Atoi(port)
		if err != nil || perr != nil || p < 1 || p > 65535 || !hostName.MatchString(host) {
			return errors.New("la cible doit être de la forme hôte:port")
		}
	case "ping":
		if !hostName.MatchString(m.Target) || strings.HasPrefix(m.Target, "-") {
			return errors.New("la cible doit être un nom d'hôte ou une adresse IP")
		}
	case "docker":
		if !containerName.MatchString(m.Target) {
			return errors.New("nom de conteneur invalide")
		}
	default:
		return errors.New("type de sonde inconnu (http, tcp, ping ou docker)")
	}
	if m.Type != "http" {
		m.Connect = ""
	}
	if m.Type != "docker" || m.System < 0 {
		m.System = 0
	}
	if m.Connect = strings.TrimSpace(m.Connect); m.Connect != "" && !directAddress(m.Connect) {
		return errors.New("adresse directe invalide (adresse ou adresse:port)")
	}
	if m.Codes == "" {
		m.Codes = "200-299"
	}
	if _, err := parseCodes(m.Codes); err != nil {
		return err
	}
	if m.Interval < 10 || m.Interval > 86400 {
		return errors.New("l'intervalle doit être entre 10 et 86400 secondes")
	}
	if m.Timeout < 1 || m.Timeout > 120 {
		return errors.New("le délai maximum doit être entre 1 et 120 secondes")
	}
	if m.Retries < 0 || m.Retries > 10 {
		return errors.New("le nombre de nouveaux essais doit être entre 0 et 10")
	}
	if m.RetryInterval < 10 || m.RetryInterval > 3600 {
		return errors.New("l'intervalle entre deux essais doit être entre 10 et 3600 secondes")
	}
	return nil
}

const monitorCols = `id,name,grp,pos,type,target,interval_s,timeout_s,retries,retry_s,codes,ignore_tls,enabled,alerts,
	status,since,fails,fail_since,last_check,last_ms,last_msg,cert_expiry,connect,system`

type scanner interface{ Scan(...any) error }

func scanMonitor(r scanner) (m Monitor, err error) {
	err = r.Scan(&m.ID, &m.Name, &m.Group, &m.Pos, &m.Type, &m.Target, &m.Interval, &m.Timeout, &m.Retries,
		&m.RetryInterval, &m.Codes, &m.IgnoreTLS, &m.Enabled, &m.Alerts, &m.Status, &m.Since, &m.Fails,
		&m.FailSince, &m.LastCheck, &m.LastMs, &m.LastMsg, &m.CertExpiry, &m.Connect, &m.System)
	return
}

func (s *Store) Monitors() ([]Monitor, error) {
	rows, err := s.db.Query(`SELECT ` + monitorCols + ` FROM monitors ORDER BY pos,id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Monitor{}
	for rows.Next() {
		m, err := scanMonitor(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) Monitor(id int64) (Monitor, error) {
	return scanMonitor(s.db.QueryRow(`SELECT `+monitorCols+` FROM monitors WHERE id=?`, id))
}

func (s *Store) SaveMonitor(m *Monitor) error {
	if err := m.Validate(); err != nil {
		return err
	}
	if m.ID == 0 {
		if m.Pos == 0 {
			_ = s.db.QueryRow(`SELECT COALESCE(MAX(pos),0)+1 FROM monitors`).Scan(&m.Pos)
		}
		res, err := s.db.Exec(`INSERT INTO monitors(name,grp,pos,type,target,interval_s,timeout_s,retries,retry_s,codes,ignore_tls,enabled,alerts,connect,system)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, m.Name, m.Group, m.Pos, m.Type, m.Target, m.Interval, m.Timeout, m.Retries,
			m.RetryInterval, m.Codes, m.IgnoreTLS, m.Enabled, m.Alerts, m.Connect, m.System)
		if err != nil {
			return err
		}
		m.ID, err = res.LastInsertId()
		return err
	}
	res, err := s.db.Exec(`UPDATE monitors SET name=?,grp=?,pos=?,type=?,target=?,interval_s=?,timeout_s=?,retries=?,retry_s=?,
		codes=?,ignore_tls=?,enabled=?,alerts=?,connect=?,system=?,cert_expiry=0,fails=0,fail_since=CASE WHEN status='down' THEN fail_since ELSE 0 END WHERE id=?`,
		m.Name, m.Group, m.Pos, m.Type, m.Target, m.Interval, m.Timeout, m.Retries, m.RetryInterval, m.Codes,
		m.IgnoreTLS, m.Enabled, m.Alerts, m.Connect, m.System, m.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *Store) DeleteMonitor(id int64) error {
	for _, q := range []string{
		`DELETE FROM monitors WHERE id=?`, `DELETE FROM checks WHERE monitor_id=?`,
		`DELETE FROM checks_hourly WHERE monitor_id=?`, `UPDATE cards SET monitor_id=0 WHERE monitor_id=?`,
	} {
		if _, err := s.db.Exec(q, id); err != nil {
			return err
		}
	}
	if _, err := s.db.Exec(`DELETE FROM routes WHERE source=?`, "mon:"+strconv.FormatInt(id, 10)); err != nil {
		return err
	}
	if err := s.clearAlarms("mon:" + strconv.FormatInt(id, 10) + ":"); err != nil {
		return err
	}
	s.beatsMu.Lock()
	delete(s.beats, id)
	s.beatsMu.Unlock()
	return s.skipDeliveries(`event_id IN (SELECT id FROM events WHERE monitor_id=?)`, id)
}

func transition(status string, fails, retries int, ok bool) (newStatus string, newFails int, event string) {
	if ok {
		if status == "down" {
			event = "up"
		}
		return "up", 0, event
	}
	newFails = fails + 1
	if status == "down" {
		return "down", newFails, ""
	}
	if newFails > retries {
		return "down", newFails, "down"
	}
	return status, newFails, ""
}

type Recorded struct {
	Status string
	Event  bool
}

func (s *Store) Record(id int64, ok bool, ms int, msg string, now time.Time) (Recorded, error) {
	var none Recorded
	tx, err := s.db.Begin()
	if err != nil {
		return none, err
	}
	defer tx.Rollback()
	m, err := scanMonitor(tx.QueryRow(`SELECT `+monitorCols+` FROM monitors WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return none, nil
	}
	if err != nil {
		return none, err
	}
	ts := now.Unix()
	status, fails, event := transition(m.Status, m.Fails, m.Retries, ok)
	since, failSince := m.Since, m.FailSince
	if status != m.Status {
		since = ts
	}
	switch {
	case ok:
		failSince = 0
	case failSince == 0:
		failSince = ts
	}
	if _, err = tx.Exec(`UPDATE monitors SET status=?,since=?,fails=?,fail_since=?,last_check=?,last_ms=?,last_msg=? WHERE id=?`,
		status, since, fails, failSince, ts, ms, msg, id); err != nil {
		return none, err
	}
	if _, err = tx.Exec(`INSERT INTO checks(monitor_id,ts,ok,ms) VALUES(?,?,?,?)`, id, ts, ok, ms); err != nil {
		return none, err
	}
	up, sum := 0, 0
	if ok {
		up, sum = 1, ms
	}
	if _, err = tx.Exec(`INSERT INTO checks_hourly(monitor_id,hour,total,ok,ms_sum) VALUES(?,?,1,?,?)
		ON CONFLICT(monitor_id,hour) DO UPDATE SET total=total+1, ok=ok+excluded.ok, ms_sum=ms_sum+excluded.ms_sum`,
		id, ts-ts%3600, up, sum); err != nil {
		return none, err
	}
	if event != "" {
		var duration int64
		if event == "up" && m.FailSince > 0 {
			duration = ts - m.FailSince
		}
		if err := queueEvent(tx, Event{Sources: []string{"mon:" + strconv.FormatInt(id, 10)}, MonitorID: id, Name: m.Name, Type: m.Type, Target: m.Target, TS: ts,
			Status: event, Message: msg, Duration: duration}, m.Alerts); err != nil {
			return none, err
		}
	}
	if err := tx.Commit(); err != nil {
		return none, err
	}
	s.addBeat(id, Beat{ts, ok, ms})
	return Recorded{status, event != ""}, nil
}

func queueEvent(tx *sql.Tx, e Event, alerts bool) error {
	res, err := tx.Exec(`INSERT INTO events(monitor_id,name,type,target,ts,status,message,duration,notify) VALUES(?,?,?,?,?,?,?,?,'skipped')`,
		e.MonitorID, e.Name, e.Type, e.Target, e.TS, e.Status, e.Message, e.Duration)
	if err != nil || !alerts || setting(tx, "alerts_enabled", "1") != "1" || muted(tx, e.TS) {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	queued, err := queueDeliveries(tx, id, e.Sources)
	if err != nil {
		return err
	}
	if n, _ := queued.RowsAffected(); n > 0 {
		_, err = tx.Exec(`UPDATE events SET notify='pending' WHERE id=?`, id)
	}
	return err
}

type Event struct {
	ID        int64  `json:"id"`
	MonitorID int64  `json:"monitorId"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	Target    string `json:"target"`
	TS        int64  `json:"ts"`
	Status    string `json:"status"`
	Message   string `json:"message"`
	Duration  int64  `json:"duration"`
	Notify    string `json:"notify"`

	Sources []string `json:"-"`
}

func (s *Store) events(query string, args ...any) ([]Event, error) {
	rows, err := s.db.Query(`SELECT id,monitor_id,name,type,target,ts,status,message,duration,notify FROM events `+query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.ID, &e.MonitorID, &e.Name, &e.Type, &e.Target, &e.TS, &e.Status, &e.Message,
			&e.Duration, &e.Notify); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) Events(monitorID int64, limit int) ([]Event, error) {
	if monitorID != 0 {
		return s.events(`WHERE monitor_id=? ORDER BY id DESC LIMIT ?`, monitorID, limit)
	}
	return s.events(`ORDER BY id DESC LIMIT ?`, limit)
}

type Beat struct {
	TS int64 `json:"t"`
	OK bool  `json:"ok"`
	Ms int   `json:"ms"`
}

const beatCount = 40

func (s *Store) Beats(id int64) ([]Beat, error) {
	s.beatsMu.Lock()
	defer s.beatsMu.Unlock()
	if cached, ok := s.beats[id]; ok {
		return cached, nil
	}
	rows, err := s.db.Query(`SELECT ts,ok,ms FROM checks WHERE monitor_id=? ORDER BY ts DESC LIMIT ?`, id, beatCount)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Beat{}
	for rows.Next() {
		var b Beat
		if err := rows.Scan(&b.TS, &b.OK, &b.Ms); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.Reverse(out)
	s.beats[id] = out
	return out, nil
}

func (s *Store) addBeat(id int64, b Beat) {
	s.beatsMu.Lock()
	defer s.beatsMu.Unlock()
	cached, ok := s.beats[id]
	if !ok || (len(cached) > 0 && cached[len(cached)-1] == b) {
		return
	}
	if len(cached) >= beatCount {
		cached = cached[len(cached)-beatCount+1:]
	}
	s.beats[id] = append(slices.Clip(cached), b)
}

func ratio(ok, total sql.NullInt64) *float64 {
	if !total.Valid || total.Int64 == 0 {
		return nil
	}
	p := 100 * float64(ok.Int64) / float64(total.Int64)
	return &p
}

func (s *Store) Uptimes(recent, old time.Time) (map[int64][2]*float64, error) {
	r, o := recent.Unix()-recent.Unix()%3600, old.Unix()-old.Unix()%3600
	rows, err := s.db.Query(`SELECT monitor_id, SUM(CASE WHEN hour>=?1 THEN ok END), SUM(CASE WHEN hour>=?1 THEN total END),
		SUM(ok), SUM(total) FROM checks_hourly WHERE hour>=?2 GROUP BY monitor_id`, r, o)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][2]*float64{}
	for rows.Next() {
		var id int64
		var ok1, total1, ok2, total2 sql.NullInt64
		if err := rows.Scan(&id, &ok1, &total1, &ok2, &total2); err != nil {
			return nil, err
		}
		out[id] = [2]*float64{ratio(ok1, total1), ratio(ok2, total2)}
	}
	return out, rows.Err()
}

func (s *Store) Uptime(id int64, since time.Time) *float64 {
	var total, ok sql.NullInt64
	ts := since.Unix()
	err := s.db.QueryRow(`SELECT SUM(total),SUM(ok) FROM checks_hourly WHERE monitor_id=? AND hour>=?`, id, ts-ts%3600).Scan(&total, &ok)
	if err != nil {
		return nil
	}
	return ratio(ok, total)
}

type Range struct {
	Span   time.Duration
	Step   int64
	Hourly bool
}

var ranges = map[string]Range{
	"1h":  {time.Hour, 60, false},
	"12h": {12 * time.Hour, 120, false},
	"24h": {24 * time.Hour, 300, false},
	"7j":  {7 * 24 * time.Hour, 3600, true},
	"30j": {30 * 24 * time.Hour, 3 * 3600, true},
	"90j": {90 * 24 * time.Hour, 6 * 3600, true},
}

type Point struct {
	TS    int64    `json:"t"`
	Ms    *float64 `json:"ms"`
	Fails int      `json:"fails"`
	Total int      `json:"total"`
}

func (s *Store) History(id int64, r Range, now time.Time) ([]Point, error) {
	q := `SELECT (ts/?1)*?1 AS b, AVG(CASE WHEN ok THEN ms END), SUM(NOT ok), COUNT(*) FROM checks
		WHERE monitor_id=?2 AND ts>=?3 GROUP BY b ORDER BY b`
	if r.Hourly {
		q = `SELECT (hour/?1)*?1 AS b, SUM(ms_sum)*1.0/NULLIF(SUM(ok),0), SUM(total-ok), SUM(total) FROM checks_hourly
			WHERE monitor_id=?2 AND hour>=?3 GROUP BY b ORDER BY b`
	}
	rows, err := s.db.Query(q, r.Step, id, now.Add(-r.Span).Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Point{}
	for rows.Next() {
		var p Point
		var ms sql.NullFloat64
		if err := rows.Scan(&p.TS, &ms, &p.Fails, &p.Total); err != nil {
			return nil, err
		}
		if ms.Valid {
			p.Ms = &ms.Float64
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) Purge(now time.Time) error {
	for _, p := range []struct {
		q      string
		before int64
	}{
		{`DELETE FROM checks WHERE ts<?`, now.Add(-keepRaw).Unix()},
		{`DELETE FROM host WHERE ts<?`, now.Add(-keepRaw).Unix()},
		{`DELETE FROM ctr WHERE ts<?`, now.Add(-keepRaw).Unix()},
		{`DELETE FROM agent_host WHERE ts<?`, now.Add(-keepRaw).Unix()},
		{`DELETE FROM agent_ctr WHERE ts<?`, now.Add(-keepRaw).Unix()},
		{`DELETE FROM agent_ctr_hourly WHERE ts<?`, now.Add(-keepHourly).Unix()},
		{`DELETE FROM agent_host_hourly WHERE ts<?`, now.Add(-keepHourly).Unix()},
		{`DELETE FROM checks_hourly WHERE hour<?`, now.Add(-keepHourly).Unix()},
		{`DELETE FROM host_hourly WHERE ts<?`, now.Add(-keepHourly).Unix()},
		{`DELETE FROM ctr_hourly WHERE ts<?`, now.Add(-keepHourly).Unix()},
		{`DELETE FROM events WHERE ts<?`, now.Add(-keepEvents).Unix()},
		{`DELETE FROM sessions WHERE expires<?`, now.Unix()},
	} {
		if _, err := s.db.Exec(p.q, p.before); err != nil {
			return err
		}
	}
	_, err := s.db.Exec(`DELETE FROM deliveries WHERE event_id NOT IN (SELECT id FROM events)`)
	return err
}

type Card struct {
	ID          int64  `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Group       string `json:"group"`
	Pos         int    `json:"pos"`
	Icon        string `json:"icon"`
	URLLan      string `json:"urlLan"`
	URLTs       string `json:"urlTs"`
	MonitorID   int64  `json:"monitorId"`
}

func checkWebURL(s string) error {
	if s == "" {
		return nil
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || len(s) > 500 {
		return errorf("adresse invalide (http:// ou https://) : %q", s)
	}
	return nil
}

func (c *Card) Validate() error {
	c.Title, c.Group = strings.TrimSpace(c.Title), strings.TrimSpace(c.Group)
	c.Description, c.Icon = strings.TrimSpace(c.Description), strings.TrimSpace(c.Icon)
	c.URLLan, c.URLTs = strings.TrimSpace(c.URLLan), strings.TrimSpace(c.URLTs)
	if c.Title == "" || len(c.Title) > 80 {
		return errors.New("il faut un titre (80 caractères au maximum)")
	}
	if len(c.Group) > 80 || len(c.Description) > 200 {
		return errors.New("texte trop long")
	}
	if c.URLLan == "" && c.URLTs == "" {
		return errors.New("il faut au moins une adresse")
	}
	for _, u := range []string{c.URLLan, c.URLTs, c.Icon} {
		if err := checkWebURL(u); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) Cards() ([]Card, error) {
	rows, err := s.db.Query(`SELECT id,title,description,grp,pos,icon,url_lan,url_ts,monitor_id FROM cards ORDER BY pos,id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Card{}
	for rows.Next() {
		var c Card
		if err := rows.Scan(&c.ID, &c.Title, &c.Description, &c.Group, &c.Pos, &c.Icon, &c.URLLan, &c.URLTs, &c.MonitorID); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) SaveCard(c *Card) error {
	if err := c.Validate(); err != nil {
		return err
	}
	if c.ID == 0 {
		if c.Pos == 0 {
			_ = s.db.QueryRow(`SELECT COALESCE(MAX(pos),0)+1 FROM cards`).Scan(&c.Pos)
		}
		res, err := s.db.Exec(`INSERT INTO cards(title,description,grp,pos,icon,url_lan,url_ts,monitor_id) VALUES(?,?,?,?,?,?,?,?)`,
			c.Title, c.Description, c.Group, c.Pos, c.Icon, c.URLLan, c.URLTs, c.MonitorID)
		if err != nil {
			return err
		}
		c.ID, err = res.LastInsertId()
		return err
	}
	res, err := s.db.Exec(`UPDATE cards SET title=?,description=?,grp=?,pos=?,icon=?,url_lan=?,url_ts=?,monitor_id=? WHERE id=?`,
		c.Title, c.Description, c.Group, c.Pos, c.Icon, c.URLLan, c.URLTs, c.MonitorID, c.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *Store) DeleteCard(id int64) error {
	_, err := s.db.Exec(`DELETE FROM cards WHERE id=?`, id)
	return err
}

func (s *Store) OrderCards(ids []int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for i, id := range ids {
		if _, err := tx.Exec(`UPDATE cards SET pos=? WHERE id=?`, i+1, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}
