package main

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"strconv"
	"strings"
	"time"
)

const alarmSchema = `
CREATE TABLE IF NOT EXISTS alarms(subject TEXT PRIMARY KEY, since INTEGER NOT NULL);
`

const alarmEvery = 15 * time.Second

type Rules struct {
	Battery    bool `json:"battery"`
	Disk       bool `json:"disk"`
	DiskPct    int  `json:"diskPct"`
	Temp       bool `json:"temp"`
	TempC      int  `json:"tempC"`
	Offline    bool `json:"offline"`
	OfflineMin int  `json:"offlineMin"`
	Cert       bool `json:"cert"`
	CertDays   int  `json:"certDays"`
	Game       bool `json:"game"`
	Update     bool `json:"update"`
}

type limit struct {
	key            string
	def, low, high int
}

var (
	diskLimit    = limit{"rule_disk_pct", 90, 50, 99}
	tempLimit    = limit{"rule_temp_c", 80, 40, 110}
	offlineLimit = limit{"rule_offline_min", 3, 1, 60}
	certLimit    = limit{"rule_cert_days", 14, 1, 60}
)

func (s *Store) Rules() Rules {
	all := s.allSettings()
	on := func(key string) bool { return all[key] != "0" }
	number := func(l limit) int {
		if v, err := strconv.Atoi(all[l.key]); err == nil && v >= l.low && v <= l.high {
			return v
		}
		return l.def
	}
	return Rules{
		Battery: on("rule_battery"),
		Disk:    on("rule_disk"), DiskPct: number(diskLimit),
		Temp: on("rule_temp"), TempC: number(tempLimit),
		Offline: on("rule_offline"), OfflineMin: number(offlineLimit),
		Cert: on("rule_cert"), CertDays: number(certLimit),
		Game:   on("rule_game"),
		Update: on("rule_update"),
	}
}

type rulesPatch struct {
	Battery, Disk, Temp, Offline, Cert   *bool
	Game, Update                         *bool
	DiskPct, TempC, OfflineMin, CertDays *int
}

func (s *Store) SetRules(p rulesPatch) error {
	limits := []struct {
		l limit
		v *int
	}{{diskLimit, p.DiskPct}, {tempLimit, p.TempC}, {offlineLimit, p.OfflineMin}, {certLimit, p.CertDays}}
	for _, f := range limits {
		if f.v != nil && (*f.v < f.l.low || *f.v > f.l.high) {
			return errorf("la valeur doit être entre %d et %d", f.l.low, f.l.high)
		}
	}
	for _, f := range []struct {
		key string
		v   *bool
	}{{"rule_battery", p.Battery}, {"rule_disk", p.Disk}, {"rule_temp", p.Temp}, {"rule_offline", p.Offline}, {"rule_cert", p.Cert}, {"rule_game", p.Game}, {"rule_update", p.Update}} {
		if f.v != nil {
			if err := s.setFlag(f.key, *f.v); err != nil {
				return err
			}
		}
	}
	for _, f := range limits {
		if f.v == nil {
			continue
		}
		if err := s.SetSetting(f.l.key, strconv.Itoa(*f.v)); err != nil {
			return err
		}
	}
	return nil
}

type alarm struct {
	subject, kind, name, target string
	enabled, known, bad, clear  bool
	notify                      bool
	need                        int
	down, up                    string
	sources                     []string
}

type Alarms struct {
	st      *Store
	wake    func()
	started time.Time
	pending map[string]int
}

func NewAlarms(st *Store, wake func()) *Alarms {
	return &Alarms{st: st, wake: wake, started: time.Now(), pending: map[string]int{}}
}

func (s *Store) alarmSince(subject string) (int64, bool, error) {
	var since int64
	err := s.db.QueryRow(`SELECT since FROM alarms WHERE subject=?`, subject).Scan(&since)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return since, err == nil, err
}

func (s *Store) clearAlarms(prefix string) error {
	_, err := s.db.Exec(`DELETE FROM alarms WHERE subject LIKE ?||'%'`, prefix)
	return err
}

func (a *Alarms) apply(x alarm, now time.Time) error {
	since, active, err := a.st.alarmSince(x.subject)
	if err != nil {
		return err
	}
	if !x.enabled {
		delete(a.pending, x.subject)
		if active {
			return a.st.clearAlarms(x.subject)
		}
		return nil
	}
	if !x.known {
		return nil
	}
	ts := now.Unix()
	switch {
	case !active && x.bad:
		a.pending[x.subject]++
		if a.pending[x.subject] < x.need {
			return nil
		}
		delete(a.pending, x.subject)
		return a.st.raise(x, "down", x.down, ts, 0, true)
	case active && x.clear:
		return a.st.raise(x, "up", x.up, ts, ts-since, false)
	default:
		delete(a.pending, x.subject)
	}
	return nil
}

func (s *Store) raise(x alarm, status, message string, ts, duration int64, open bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if open {
		_, err = tx.Exec(`INSERT OR REPLACE INTO alarms(subject,since) VALUES(?,?)`, x.subject, ts)
	} else {
		_, err = tx.Exec(`DELETE FROM alarms WHERE subject=?`, x.subject)
	}
	if err != nil {
		return err
	}
	if err := queueEvent(tx, Event{Sources: x.sources, Name: x.name, Type: x.kind, Target: x.target, TS: ts, Status: status,
		Message: message, Duration: duration}, x.notify); err != nil {
		return err
	}
	return tx.Commit()
}

func (a *Alarms) list(systems []SystemView, monitors []Monitor, r Rules, now time.Time) []alarm {
	var out []alarm
	for _, sys := range systems {
		prefix := "sys:" + strconv.FormatInt(sys.ID, 10) + ":"
		s := sys.Sample
		live := sys.Online && s != nil
		if sys.ID != 0 {
			silence := time.Duration(r.OfflineMin) * time.Minute
			quiet := now.Sub(time.Unix(sys.LastSeen, 0))
			out = append(out, alarm{subject: prefix + "offline", kind: "offline", name: sys.Name, notify: true, need: 1,
				enabled: r.Offline, known: sys.LastSeen > 0 && now.Sub(a.started) > silence,
				bad: quiet > silence, clear: sys.Online,
				down: say("Plus de nouvelles depuis plus de %d min", r.OfflineMin), up: say("La machine répond à nouveau")})
		}
		battery := alarm{subject: prefix + "battery", kind: "battery", name: sys.Name, notify: true, need: 2,
			enabled: r.Battery, down: say("La machine fonctionne sur batterie"), up: say("La machine est de nouveau sur secteur")}
		disk := alarm{subject: prefix + "disk", kind: "disk", name: sys.Name, notify: true, need: 8, enabled: r.Disk}
		temp := alarm{subject: prefix + "temp", kind: "temp", name: sys.Name, notify: true, need: 8, enabled: r.Temp}
		if live {
			if s.Battery != nil {
				battery.known, battery.bad, battery.clear = true, s.OnBattery, !s.OnBattery
				if s.OnBattery {
					battery.down = say("Sur batterie, %d %% restants", *s.Battery)
				}
			}
			disk.known, disk.bad, disk.clear = s.DiskTotal > 0, s.Disk >= float64(r.DiskPct), s.Disk < float64(r.DiskPct-2)
			disk.down = say("Disque rempli à %.0f %% (seuil : %d %%)", s.Disk, r.DiskPct)
			disk.up = say("Disque redescendu à %.0f %%", s.Disk)
			if s.Temp != nil {
				temp.known, temp.bad, temp.clear = true, *s.Temp >= float64(r.TempC), *s.Temp < float64(r.TempC-5)
				temp.down = say("%.0f °C (seuil : %d °C)", *s.Temp, r.TempC)
				temp.up = say("Redescendue à %.0f °C", *s.Temp)
			}
		}
		out = append(out, battery, disk, temp)
		for i := range out {
			if strings.HasPrefix(out[i].subject, prefix) {
				out[i].sources = []string{"sys:" + strconv.FormatInt(sys.ID, 10)}
			}
		}
	}
	for _, m := range monitors {
		if m.Type != "http" || m.CertExpiry == 0 {
			continue
		}
		days := int((m.CertExpiry - now.Unix()) / 86400)
		x := alarm{sources: []string{"mon:" + strconv.FormatInt(m.ID, 10)}, subject: "mon:" + strconv.FormatInt(m.ID, 10) + ":cert", kind: "cert", name: m.Name, target: m.Target,
			notify: m.Alerts, need: 1, enabled: r.Cert && m.Enabled && !m.IgnoreTLS,
			known: true, bad: days < r.CertDays, clear: days >= r.CertDays,
			down: say("Le certificat expire dans %d jour(s)", max(days, 0)),
			up:   say("Nouveau certificat, valable %d jours", days)}
		out = append(out, x)
	}
	return out
}

func (a *Alarms) Check(systems []SystemView, now time.Time) {
	monitors, err := a.st.Monitors()
	if err != nil {
		log.Print(say("alertes de machine : %v", err))
		return
	}
	before, _ := a.st.lastEventID()
	for _, x := range a.list(systems, monitors, a.st.Rules(), now) {
		if err := a.apply(x, now); err != nil {
			log.Print(say("alerte %s : %v", x.subject, err))
		}
	}
	if after, _ := a.st.lastEventID(); after != before {
		a.wake()
	}
}

func (s *Store) lastEventID() (id int64, err error) {
	err = s.db.QueryRow(`SELECT COALESCE(MAX(id),0) FROM events`).Scan(&id)
	return
}

func (s *Server) WatchAlarms(ctx context.Context) {
	watch := NewAlarms(s.st, s.notify.Wake)
	tick := time.NewTicker(alarmEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			systems, err := s.allSystems(s.st.UI().Host, now)
			if err != nil {
				log.Print(say("alertes de machine : %v", err))
				continue
			}
			watch.Check(systems, now)
		}
	}
}
