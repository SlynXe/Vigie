package main

import (
	"database/sql"
	"net/http"
	"regexp"
)

const routeSchema = `
CREATE TABLE IF NOT EXISTS routes(source TEXT NOT NULL, channel_id INTEGER NOT NULL, PRIMARY KEY(source, channel_id)) WITHOUT ROWID;
`

var sourceName = regexp.MustCompile(`^(?:(?:mon|sys|panel):[0-9]{1,18}|game:[0-9]{1,18}:[A-Za-z0-9-]{1,64})$`)

func (s *Store) Routes() (map[string][]int64, error) {
	rows, err := s.db.Query(`SELECT source,channel_id FROM routes ORDER BY source,channel_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]int64{}
	for rows.Next() {
		var source string
		var channel int64
		if err := rows.Scan(&source, &channel); err != nil {
			return nil, err
		}
		out[source] = append(out[source], channel)
	}
	return out, rows.Err()
}

func (s *Store) SetRoute(source string, channels []int64) error {
	if !sourceName.MatchString(source) || len(channels) > 20 {
		return errorf("requête illisible")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM routes WHERE source=?`, source); err != nil {
		return err
	}
	for _, id := range channels {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO routes(source,channel_id) SELECT ?,id FROM channels WHERE id=?`, source, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func queueDeliveries(tx *sql.Tx, event int64, sources []string) (sql.Result, error) {
	for _, source := range sources {
		var routed int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM routes WHERE source=?`, source).Scan(&routed); err != nil {
			return nil, err
		}
		if routed > 0 {
			return tx.Exec(`INSERT INTO deliveries(event_id,channel_id,status)
				SELECT ?,id,'pending' FROM channels WHERE enabled AND id IN (SELECT channel_id FROM routes WHERE source=?)`, event, source)
		}
	}
	return tx.Exec(`INSERT INTO deliveries(event_id,channel_id,status) SELECT ?,id,'pending' FROM channels WHERE enabled AND fallback`, event)
}

func (s *Server) putRoute(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Source   string
		Channels []int64
	}
	if !readJSON(w, r, &in) {
		return
	}
	if err := s.st.SetRoute(in.Source, in.Channels); err != nil {
		saveError(w, err)
		return
	}
	s.getSettings(w, r)
}
