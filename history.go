package main

import (
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"
)

var hostFields = []string{"cpu", "mem", "cache", "swap", "disk", "dread", "dwrite", "rx", "tx", "load1", "load5", "load15", "temp", "bat"}

func historySchema() string {
	cols := strings.Join(hostFields, " REAL, ") + " REAL"
	out := ""
	for _, suffix := range []string{"", "_hourly"} {
		out += "CREATE TABLE IF NOT EXISTS host" + suffix + "(ts INTEGER PRIMARY KEY, " + cols + ");"
		out += "CREATE TABLE IF NOT EXISTS agent_host" + suffix + "(system INTEGER NOT NULL, ts INTEGER NOT NULL, " + cols + ", PRIMARY KEY(system,ts)) WITHOUT ROWID;"
		out += "CREATE TABLE IF NOT EXISTS agent_ctr" + suffix + "(system INTEGER NOT NULL, ts INTEGER NOT NULL, name TEXT NOT NULL, cpu REAL, mem REAL, rx REAL, tx REAL, PRIMARY KEY(system,ts,name)) WITHOUT ROWID;"
		out += "CREATE TABLE IF NOT EXISTS ctr" + suffix + "(ts INTEGER NOT NULL, name TEXT NOT NULL, cpu REAL, mem REAL, rx REAL, tx REAL, PRIMARY KEY(ts,name)) WITHOUT ROWID;"
	}
	return out
}

func averages(fields []string) string {
	out := make([]string, len(fields))
	for i, f := range fields {
		out[i] = "AVG(" + f + ")"
	}
	return strings.Join(out, ",")
}

func hostTable(system int64, hourly bool) (table, filter string) {
	table = "host"
	if system != 0 {
		table, filter = "agent_host", " AND system="+strconv.FormatInt(system, 10)
	}
	if hourly {
		table += "_hourly"
	}
	return
}

func (s *Store) AddHost(system, ts int64, values []*float64) error {
	if len(values) != len(hostFields) {
		return fmt.Errorf("%d mesures au lieu de %d", len(values), len(hostFields))
	}
	cols := strings.Join(hostFields, ",")
	raw, filter := hostTable(system, false)
	hourly, _ := hostTable(system, true)
	key, keyValue := "", ""
	if system != 0 {
		key, keyValue = "system,", strconv.FormatInt(system, 10)+","
	}
	args := []any{ts}
	for _, v := range values {
		args = append(args, v)
	}
	if _, err := s.db.Exec("INSERT OR REPLACE INTO "+raw+"("+key+"ts,"+cols+") VALUES("+keyValue+"?"+
		strings.Repeat(",?", len(hostFields))+")", args...); err != nil {
		return err
	}
	_, err := s.db.Exec("INSERT OR REPLACE INTO "+hourly+"("+key+"ts,"+cols+") SELECT "+keyValue+"?1,"+averages(hostFields)+
		" FROM "+raw+" WHERE ts>=?1 AND ts<?1+3600"+filter+" HAVING COUNT(*)>0", ts-ts%3600)
	return err
}

func ctrTable(system int64, hourly bool) (table, filter string) {
	table = "ctr"
	if system != 0 {
		table, filter = "agent_ctr", " AND system="+strconv.FormatInt(system, 10)
	}
	if hourly {
		table += "_hourly"
	}
	return
}

func (s *Store) AddContainers(system, ts int64, list []ServiceUsage) error {
	raw, filter := ctrTable(system, false)
	hourly, _ := ctrTable(system, true)
	key, value := "", ""
	if system != 0 {
		key, value = "system,", strconv.FormatInt(system, 10)+","
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, c := range list {
		if _, err := tx.Exec("INSERT OR REPLACE INTO "+raw+"("+key+"ts,name,cpu,mem,rx,tx) VALUES("+value+"?,?,?,?,?,?)",
			ts, c.Name, c.CPU, float64(c.Mem), c.Rx, c.Tx); err != nil {
			return err
		}
	}
	if _, err := tx.Exec("INSERT OR REPLACE INTO "+hourly+"("+key+"ts,name,cpu,mem,rx,tx) SELECT "+value+
		"?1,name,AVG(cpu),AVG(mem),AVG(rx),AVG(tx) FROM "+raw+" WHERE ts>=?1 AND ts<?1+3600"+filter+" GROUP BY name", ts-ts%3600); err != nil {
		return err
	}
	return tx.Commit()
}

type HostHistory struct {
	T []int64               `json:"t"`
	V map[string][]*float64 `json:"v"`
}

func (s *Store) HostHistory(system int64, r Range, now time.Time) (HostHistory, error) {
	table, filter := hostTable(system, r.Hourly)
	h := HostHistory{T: []int64{}, V: map[string][]*float64{}}
	for _, f := range hostFields {
		h.V[f] = []*float64{}
	}
	rows, err := s.db.Query("SELECT (ts/?1)*?1 AS b,"+averages(hostFields)+" FROM "+table+" WHERE ts>=?2"+filter+" GROUP BY b ORDER BY b",
		r.Step, now.Add(-r.Span).Unix())
	if err != nil {
		return h, err
	}
	defer rows.Close()
	for rows.Next() {
		var t int64
		values := make([]sql.NullFloat64, len(hostFields))
		dest := []any{&t}
		for i := range values {
			dest = append(dest, &values[i])
		}
		if err := rows.Scan(dest...); err != nil {
			return h, err
		}
		h.T = append(h.T, t)
		for i, f := range hostFields {
			h.V[f] = append(h.V[f], nullable(values[i]))
		}
	}
	return h, rows.Err()
}

func nullable(v sql.NullFloat64) *float64 {
	if !v.Valid {
		return nil
	}
	return &v.Float64
}

type ContainerSeries struct {
	Name  string     `json:"name"`
	Label string     `json:"label,omitempty"`
	CPU   []*float64 `json:"cpu"`
	Mem   []*float64 `json:"mem"`
	Net   []*float64 `json:"net"`
}

type ContainerHistory struct {
	T    []int64            `json:"t"`
	List []*ContainerSeries `json:"list"`
}

func (s *Store) ContainerHistory(system int64, r Range, now time.Time) (ContainerHistory, error) {
	table, filter := ctrTable(system, r.Hourly)
	h := ContainerHistory{T: []int64{}, List: []*ContainerSeries{}}
	rows, err := s.db.Query("SELECT (ts/?1)*?1 AS b,name,AVG(cpu),AVG(mem),AVG(COALESCE(rx,0)+COALESCE(tx,0)) FROM "+table+
		" WHERE ts>=?2"+filter+" GROUP BY b,name ORDER BY b,name", r.Step, now.Add(-r.Span).Unix())
	if err != nil {
		return h, err
	}
	defer rows.Close()
	byName := map[string]*ContainerSeries{}
	for rows.Next() {
		var t int64
		var name string
		var cpu, mem, net sql.NullFloat64
		if err := rows.Scan(&t, &name, &cpu, &mem, &net); err != nil {
			return h, err
		}
		if len(h.T) == 0 || h.T[len(h.T)-1] != t {
			h.T = append(h.T, t)
		}
		c := byName[name]
		if c == nil {
			c = &ContainerSeries{Name: name}
			byName[name] = c
			h.List = append(h.List, c)
		}
		for len(c.CPU) < len(h.T)-1 {
			c.CPU, c.Mem, c.Net = append(c.CPU, nil), append(c.Mem, nil), append(c.Net, nil)
		}
		c.CPU, c.Mem, c.Net = append(c.CPU, nullable(cpu)), append(c.Mem, nullable(mem)), append(c.Net, nullable(net))
	}
	for _, c := range h.List {
		for len(c.CPU) < len(h.T) {
			c.CPU, c.Mem, c.Net = append(c.CPU, nil), append(c.Mem, nil), append(c.Net, nil)
		}
	}
	return h, rows.Err()
}
