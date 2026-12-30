package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

func openSource(path string) (*sql.DB, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	return sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?mode=ro")
}

func ImportKuma(st *Store, path string, out io.Writer) error {
	src, err := openSource(path)
	if err != nil {
		return err
	}
	defer src.Close()

	groups := map[int64]string{}
	rows, err := src.Query(`SELECT id,name FROM monitor WHERE type='group'`)
	if err != nil {
		return fmt.Errorf("base Uptime Kuma illisible : %w", err)
	}
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			rows.Close()
			return err
		}
		groups[id] = name
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	existing, err := st.Monitors()
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, m := range existing {
		seen[m.Type+"\x00"+m.Name] = true
	}

	rows, err = src.Query(`SELECT name,type,COALESCE(parent,0),COALESCE(url,''),COALESCE(hostname,''),COALESCE(port,0),
		COALESCE(docker_container,''),"interval",COALESCE(retry_interval,0),COALESCE(maxretries,0),COALESCE(timeout,0),
		COALESCE(ignore_tls,0),COALESCE(accepted_statuscodes_json,''),active
		FROM monitor WHERE type<>'group' ORDER BY COALESCE(parent,0),weight,id`)
	if err != nil {
		return fmt.Errorf("base Uptime Kuma illisible : %w", err)
	}
	defer rows.Close()
	added := 0
	for rows.Next() {
		var name, typ, url, host, container, codes string
		var parent int64
		var port, interval, retry, retries int
		var timeout float64
		var ignoreTLS, active bool
		if err := rows.Scan(&name, &typ, &parent, &url, &host, &port, &container, &interval, &retry, &retries,
			&timeout, &ignoreTLS, &codes, &active); err != nil {
			return err
		}
		m := NewMonitor()
		m.Name, m.Group, m.IgnoreTLS, m.Enabled = name, groups[parent], ignoreTLS, active
		switch typ {
		case "http", "keyword", "json-query":
			m.Type, m.Target = "http", url
		case "port":
			m.Type, m.Target = "tcp", fmt.Sprintf("%s:%d", host, port)
		case "ping":
			m.Type, m.Target = "ping", host
		case "docker":
			m.Type, m.Target = "docker", container
		default:
			fmt.Fprint(out, say("ignorée (type %s non géré) : %s\n", typ, name))
			continue
		}
		if seen[m.Type+"\x00"+m.Name] {
			fmt.Fprint(out, say("déjà présente : %s\n", name))
			continue
		}
		m.Interval = max(interval, 10)
		m.RetryInterval = min(max(retry, 10), 3600)
		m.Retries = min(max(retries, 0), 10)
		if timeout >= 1 {
			m.Timeout = min(int(timeout), 120)
		}
		var list []string
		if json.Unmarshal([]byte(codes), &list) == nil && len(list) > 0 {
			m.Codes = strings.Join(list, ",")
		}
		if err := st.SaveMonitor(&m); err != nil {
			fmt.Fprint(out, say("ignorée (%v) : %s\n", err, name))
			continue
		}
		added++
		fmt.Fprint(out, say("sonde importée : %s (%s)\n", name, m.Type))
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	fmt.Fprint(out, say("%d sonde(s) importée(s)\n", added))

	found, err := kumaChannels(src)
	if err != nil {
		return err
	}
	current, err := st.Channels()
	if err != nil {
		return err
	}
	key := func(c Channel) string {
		data, _ := json.Marshal(c.Config)
		return c.Type + string(data)
	}
	known := map[string]bool{}
	for _, c := range current {
		known[key(c)] = true
	}
	copied := 0
	for _, c := range found {
		if known[key(c)] {
			continue
		}
		if copied == 0 && len(current) == 0 {
			if err := st.SetSetting("alerts_enabled", "0"); err != nil {
				return err
			}
		}
		if _, err := st.AddChannel(c.Name, c.Type, c.Config); err != nil {
			return err
		}
		known[key(c)] = true
		copied++
		fmt.Fprint(out, say("moyen d'alerte copié : %s (%s)\n", c.Name, c.Type))
	}
	switch {
	case len(found) == 0:
		fmt.Fprintln(out, say("aucun moyen d'alerte repris"))
	case copied > 0 && len(current) == 0:
		fmt.Fprintln(out, say("alertes désactivées : « vigie alertes on » pour les activer"))
	}
	return nil
}

func kumaChannels(src *sql.DB) ([]Channel, error) {
	rows, err := src.Query(`SELECT name,config FROM notification WHERE active=1 ORDER BY is_default DESC, id`)
	if err != nil {
		return nil, errors.New("table des notifications illisible")
	}
	defer rows.Close()
	var out []Channel
	for rows.Next() {
		var name, raw string
		if err := rows.Scan(&name, &raw); err != nil {
			return nil, errors.New("notification illisible")
		}
		var cfg struct {
			Type              string `json:"type"`
			WebhookURL        string `json:"webhookURL"`
			DiscordWebhookURL string `json:"discordWebhookUrl"`
			TelegramBotToken  string `json:"telegramBotToken"`
			TelegramChatID    string `json:"telegramChatID"`
		}
		if json.Unmarshal([]byte(raw), &cfg) != nil {
			continue
		}
		if r := []rune(strings.TrimSpace(name)); len(r) > 40 {
			name = string(r[:40])
		}
		var kind string
		var values map[string]string
		switch {
		case checkWebhook(strings.TrimSpace(cfg.DiscordWebhookURL)) == nil:
			kind, values = "discord", map[string]string{"url": cfg.DiscordWebhookURL}
		case checkWebhook(strings.TrimSpace(cfg.WebhookURL)) == nil:
			kind, values = "discord", map[string]string{"url": cfg.WebhookURL}
		case cfg.Type == "telegram":
			kind, values = "telegram", map[string]string{"token": cfg.TelegramBotToken, "chat": cfg.TelegramChatID}
		case cfg.Type == "webhook":
			kind, values = "webhook", map[string]string{"url": cfg.WebhookURL}
		default:
			continue
		}
		clean, err := checkChannel(kind, values)
		if err != nil {
			continue
		}
		if strings.TrimSpace(name) == "" {
			name = kind
		}
		out = append(out, Channel{Name: name, Type: kind, Config: clean})
	}
	return out, rows.Err()
}

func ImportSunPanel(st *Store, path string, out io.Writer) error {
	src, err := openSource(path)
	if err != nil {
		return err
	}
	defer src.Close()
	rows, err := src.Query(`SELECT i.title, COALESCE(i.description,''), COALESCE(g.title,''), COALESCE(i.icon_json,''),
		COALESCE(i.url,''), COALESCE(i.lan_url,'')
		FROM item_icon i LEFT JOIN item_icon_group g ON g.id=i.item_icon_group_id AND g.deleted_at IS NULL
		WHERE i.deleted_at IS NULL ORDER BY g.sort, g.id, i.sort, i.id`)
	if err != nil {
		return fmt.Errorf("base Sun-Panel illisible : %w", err)
	}
	var cards []Card
	for rows.Next() {
		var c Card
		var icon string
		if err := rows.Scan(&c.Title, &c.Description, &c.Group, &icon, &c.URLTs, &c.URLLan); err != nil {
			rows.Close()
			return err
		}
		var ic struct {
			Src string `json:"src"`
		}
		if json.Unmarshal([]byte(icon), &ic) == nil && checkWebURL(ic.Src) == nil {
			c.Icon = ic.Src
		}
		cards = append(cards, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	existing, err := st.Cards()
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, c := range existing {
		seen[c.Title] = true
	}
	monitors, err := st.Monitors()
	if err != nil {
		return err
	}
	added := 0
	for _, c := range cards {
		if seen[c.Title] {
			fmt.Fprint(out, say("déjà présente : %s\n", c.Title))
			continue
		}
		for _, m := range monitors {
			if strings.EqualFold(m.Name, c.Title) {
				c.MonitorID = m.ID
				break
			}
		}
		if err := st.SaveCard(&c); err != nil {
			fmt.Fprint(out, say("ignorée (%v) : %s\n", err, c.Title))
			continue
		}
		added++
		fmt.Fprint(out, say("carte importée : %s\n", c.Title))
	}
	fmt.Fprint(out, say("%d carte(s) importée(s)\n", added))
	return nil
}
