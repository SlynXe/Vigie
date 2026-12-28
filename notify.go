package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

const channelSchema = `
CREATE TABLE IF NOT EXISTS channels(id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, type TEXT NOT NULL,
	config TEXT NOT NULL, enabled INTEGER NOT NULL DEFAULT 1);
CREATE TABLE IF NOT EXISTS deliveries(event_id INTEGER NOT NULL, channel_id INTEGER NOT NULL, status TEXT NOT NULL,
	attempts INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(event_id, channel_id)) WITHOUT ROWID;
`

type Channel struct {
	ID      int64             `json:"id"`
	Name    string            `json:"name"`
	Type    string            `json:"type"`
	Hint    string            `json:"hint"`
	Enabled bool              `json:"enabled"`
	Default bool              `json:"default"`
	Config  map[string]string `json:"-"`
	Broken  bool              `json:"-"`
	Style   *messageStyle     `json:"style,omitempty"`
}

func (s *Store) migrateWebhook() error {
	old := s.Setting("discord_webhook", "")
	if old == "" {
		return nil
	}
	config, err := json.Marshal(map[string]string{"url": old})
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO channels(name,type,config) VALUES('Discord','discord',?)`, s.vault.seal("channels", string(config))); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM settings WHERE key='discord_webhook'`); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) openConfig(c *Channel, raw string) error {
	c.Config = map[string]string{}
	plain, err := s.vault.open("channels", raw)
	if err != nil {
		c.Broken = true
		return nil
	}
	return json.Unmarshal([]byte(plain), &c.Config)
}

func (s *Store) scanChannel(r scanner) (c Channel, err error) {
	var raw, style string
	if err = r.Scan(&c.ID, &c.Name, &c.Type, &raw, &c.Enabled, &c.Default, &style); err != nil {
		return
	}
	c.Style = decodeStyle(style)
	if err = s.openConfig(&c, raw); err != nil {
		return
	}
	if c.Broken {
		c.Hint = say("illisible : supprime-le et ajoute-le à nouveau")
	} else if k, ok := channelKinds[c.Type]; ok {
		c.Hint = k.hint(c.Config)
	}
	return
}

func (s *Store) Channels() ([]Channel, error) {
	rows, err := s.db.Query(`SELECT id,name,type,config,enabled,fallback,style FROM channels ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Channel{}
	for rows.Next() {
		c, err := s.scanChannel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) Channel(id int64) (Channel, error) {
	return s.scanChannel(s.db.QueryRow(`SELECT id,name,type,config,enabled,fallback,style FROM channels WHERE id=?`, id))
}

func shortName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 40 {
		return "", errors.New("il faut un nom (40 caractères au maximum)")
	}
	return name, nil
}

func (s *Store) AddChannel(name, kind string, cfg map[string]string) (int64, error) {
	name, err := shortName(name)
	if err != nil {
		return 0, err
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM channels`).Scan(&n); err != nil {
		return 0, err
	}
	if n >= 20 {
		return 0, errors.New("20 moyens d'alerte au maximum")
	}
	config, err := json.Marshal(cfg)
	if err != nil {
		return 0, err
	}
	res, err := s.db.Exec(`INSERT INTO channels(name,type,config) VALUES(?,?,?)`, name, kind, s.vault.seal("channels", string(config)))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) UpdateChannel(id int64, name *string, enabled, fallback *bool) error {
	c, err := s.Channel(id)
	if err != nil {
		return err
	}
	if name != nil {
		if c.Name, err = shortName(*name); err != nil {
			return err
		}
	}
	if enabled != nil {
		c.Enabled = *enabled
	}
	if fallback != nil {
		c.Default = *fallback
	}
	_, err = s.db.Exec(`UPDATE channels SET name=?,enabled=?,fallback=? WHERE id=?`, c.Name, c.Enabled, c.Default, id)
	return err
}

func (s *Store) DeleteChannel(id int64) error {
	res, err := s.db.Exec(`DELETE FROM channels WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	if _, err := s.db.Exec(`DELETE FROM routes WHERE channel_id=?`, id); err != nil {
		return err
	}
	return s.skipDeliveries(`channel_id=?`, id)
}

const summarize = `UPDATE events SET notify = CASE
	WHEN EXISTS(SELECT 1 FROM deliveries d WHERE d.event_id=events.id AND d.status='pending') THEN 'pending'
	WHEN EXISTS(SELECT 1 FROM deliveries d WHERE d.event_id=events.id AND d.status='failed') THEN 'failed'
	WHEN EXISTS(SELECT 1 FROM deliveries d WHERE d.event_id=events.id AND d.status='sent') THEN 'sent'
	ELSE 'skipped' END`

func (s *Store) skipDeliveries(where string, args ...any) error {
	if _, err := s.db.Exec(`UPDATE deliveries SET status='skipped' WHERE status='pending' AND `+where, args...); err != nil {
		return err
	}
	_, err := s.db.Exec(summarize + ` WHERE notify='pending'`)
	return err
}

type delivery struct {
	Event    Event
	Channel  Channel
	Attempts int
}

func (s *Store) pendingDeliveries() ([]delivery, error) {
	rows, err := s.db.Query(`SELECT e.id,e.name,e.type,e.target,e.ts,e.status,e.message,e.duration,
		c.id,c.name,c.type,c.config,c.enabled,c.style,d.attempts
		FROM deliveries d JOIN events e ON e.id=d.event_id JOIN channels c ON c.id=d.channel_id
		WHERE d.status='pending' ORDER BY e.id, c.id LIMIT 60`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []delivery
	for rows.Next() {
		var d delivery
		var raw, style string
		e, c := &d.Event, &d.Channel
		if err := rows.Scan(&e.ID, &e.Name, &e.Type, &e.Target, &e.TS, &e.Status, &e.Message, &e.Duration,
			&c.ID, &c.Name, &c.Type, &raw, &c.Enabled, &style, &d.Attempts); err != nil {
			return nil, err
		}
		c.Style = decodeStyle(style)
		if err := s.openConfig(c, raw); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) markDelivery(eventID, channelID int64, status string, attempts int) error {
	if _, err := s.db.Exec(`UPDATE deliveries SET status=?,attempts=? WHERE event_id=? AND channel_id=?`,
		status, attempts, eventID, channelID); err != nil {
		return err
	}
	_, err := s.db.Exec(summarize+` WHERE id=?`, eventID)
	return err
}

type Notifier struct {
	st     *Store
	client *http.Client
	kick   chan struct{}
}

func NewNotifier(st *Store) *Notifier {
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	return &Notifier{st: st, client: client, kick: make(chan struct{}, 1)}
}

func (n *Notifier) Wake() {
	select {
	case n.kick <- struct{}{}:
	default:
	}
}

func (n *Notifier) Run(ctx context.Context) {
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		n.Flush(ctx)
		select {
		case <-ctx.Done():
			return
		case <-n.kick:
		case <-tick.C:
		}
	}
}

func (n *Notifier) send(ctx context.Context, c Channel, a Alert) error {
	k, ok := channelKinds[c.Type]
	if !ok {
		return errors.New("moyen d'alerte inconnu")
	}
	if c.Broken {
		return errorf("%w : %w", errRejected, errUnreadable)
	}
	a.Style = c.Style
	return k.send(ctx, n.client, c.Config, a)
}

func (n *Notifier) Flush(ctx context.Context) {
	pending, err := n.st.pendingDeliveries()
	if err != nil {
		log.Print(say("alertes : %v", err))
		return
	}
	enabled := n.st.Setting("alerts_enabled", "1") == "1"
	host := n.st.UI().Host
	blocked := map[int64]bool{}
	for _, d := range pending {
		if blocked[d.Channel.ID] {
			continue
		}
		mark := func(status string, attempts int) {
			if err := n.st.markDelivery(d.Event.ID, d.Channel.ID, status, attempts); err != nil {
				log.Print(say("alertes : %v", err))
			}
		}
		if !enabled || !d.Channel.Enabled || time.Since(time.Unix(d.Event.TS, 0)) > 24*time.Hour {
			mark("skipped", d.Attempts)
			continue
		}
		err := n.send(ctx, d.Channel, eventAlert(host, d.Event))
		var later retryLater
		switch {
		case err == nil:
			mark("sent", d.Attempts+1)
			log.Print(say("alerte envoyée : %q (%s) vers %q", d.Event.Name, d.Event.Status, d.Channel.Name))
		case errors.As(err, &later):
			blocked[d.Channel.ID] = true
			time.AfterFunc(min(later.after, time.Minute), n.Wake)
		case errors.Is(err, errRejected):
			mark("failed", d.Attempts+1)
			log.Print(say("alerte %q abandonnée pour %q : %v", d.Event.Name, d.Channel.Name, err))
		default:
			mark("pending", d.Attempts+1)
			blocked[d.Channel.ID] = true
			log.Print(say("alerte %q à renvoyer vers %q : %v", d.Event.Name, d.Channel.Name, err))
		}
	}
}

func (n *Notifier) SendTest(ctx context.Context, id int64) error {
	channels, err := n.st.Channels()
	if err != nil {
		return err
	}
	ui := n.st.UI()
	a := testAlert(ui.Host, ui.Title)
	sent := 0
	for _, c := range channels {
		if (id == 0 && !c.Enabled) || (id != 0 && c.ID != id) {
			continue
		}
		if err := n.send(ctx, c, a); err != nil {
			return errorf("%s : %w", c.Name, err)
		}
		sent++
	}
	if sent == 0 {
		return errors.New("aucun moyen d'alerte à essayer")
	}
	return nil
}

func (s *Server) addChannel(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name, Type string
		Config     map[string]string
	}
	if !readJSON(w, r, &in) {
		return
	}
	cfg, err := checkChannel(in.Type, in.Config)
	if err != nil {
		failErr(w, http.StatusBadRequest, err)
		return
	}
	id, err := s.st.AddChannel(in.Name, in.Type, cfg)
	if err != nil {
		saveError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{"id": id})
}

func (s *Server) updateChannel(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name             *string
		Enabled, Default *bool
		Style            *messageStyle
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Style != nil {
		if err := s.st.SetChannelStyle(pathID(r), *in.Style); err != nil {
			saveError(w, err)
			return
		}
	}
	if err := s.st.UpdateChannel(pathID(r), in.Name, in.Enabled, in.Default); err != nil {
		saveError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) deleteChannel(w http.ResponseWriter, r *http.Request) {
	if err := s.st.DeleteChannel(pathID(r)); err != nil {
		saveError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) testChannel(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	if pathID(r) <= 0 {
		fail(w, http.StatusNotFound, "élément introuvable")
		return
	}
	var in struct {
		Status string
		Style  *messageStyle
	}
	if r.ContentLength != 0 && !readJSON(w, r, &in) {
		return
	}
	var err error
	if in.Status == "" {
		err = s.notify.SendTest(ctx, pathID(r))
	} else {
		err = s.sendSample(ctx, pathID(r), in.Status, in.Style)
	}
	if err != nil {
		failErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) sendSample(ctx context.Context, id int64, status string, style *messageStyle) error {
	if status != "down" && status != "up" {
		return errors.New("état inconnu")
	}
	c, err := s.st.Channel(id)
	if err != nil {
		return errors.New("élément introuvable")
	}
	if style != nil {
		if err := style.validate(); err != nil {
			return err
		}
		c.Style = style
	}
	return s.notify.send(ctx, c, sampleAlert(s.st.UI().Host, status))
}

func (s *Server) previewMessage(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Status string
		Style  messageStyle
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Status != "down" && in.Status != "up" {
		fail(w, http.StatusBadRequest, "état inconnu")
		return
	}
	if err := in.Style.validate(); err != nil {
		failErr(w, http.StatusBadRequest, err)
		return
	}
	a := sampleAlert(s.st.UI().Host, in.Status)
	a.Style = &in.Style
	writeJSON(w, http.StatusOK, discordMessage(a))
}
