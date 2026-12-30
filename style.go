package main

import (
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type stateStyle struct {
	Title        string `json:"title,omitempty"`
	Subtitle     string `json:"subtitle,omitempty"`
	Extra        string `json:"extra,omitempty"`
	Footer       string `json:"footer,omitempty"`
	Color        string `json:"color,omitempty"`
	Image        string `json:"image,omitempty"`
	Mention      string `json:"mention,omitempty"`
	MentionID    string `json:"mentionId,omitempty"`
	HideReason   bool   `json:"hideReason,omitempty"`
	HideType     bool   `json:"hideType,omitempty"`
	HideAddress  bool   `json:"hideAddress,omitempty"`
	HideDuration bool   `json:"hideDuration,omitempty"`
	HideFooter   bool   `json:"hideFooter,omitempty"`
}

type messageStyle struct {
	Sender string     `json:"sender,omitempty"`
	Avatar string     `json:"avatar,omitempty"`
	Down   stateStyle `json:"down"`
	Up     stateStyle `json:"up"`
}

var (
	hexColor  = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	discordID = regexp.MustCompile(`^[0-9]{15,25}$`)
)

func reservedName(name string) bool {
	low := strings.ToLower(name)
	return strings.Contains(low, "discord") || strings.Contains(low, "clyde")
}

func pictureURL(raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || len(raw) > 500 {
		return errors.New("adresse d'image invalide (https://)")
	}
	return nil
}

func tooLong(value string, limit int) bool { return utf8.RuneCountInString(value) > limit }

func (s *stateStyle) validate() error {
	for _, v := range []*string{&s.Title, &s.Subtitle, &s.Extra, &s.Footer, &s.Color, &s.Image, &s.Mention, &s.MentionID} {
		*v = strings.TrimSpace(*v)
	}
	if tooLong(s.Title, 200) || tooLong(s.Subtitle, 200) || tooLong(s.Extra, 1000) || tooLong(s.Footer, 200) {
		return errors.New("texte trop long")
	}
	if s.Color != "" && !hexColor.MatchString(s.Color) {
		return errors.New("couleur invalide (#rrggbb)")
	}
	switch s.Mention {
	case "", "here", "everyone":
		s.MentionID = ""
	case "role", "user":
		if !discordID.MatchString(s.MentionID) {
			return errors.New("identifiant Discord invalide (une suite de chiffres)")
		}
	default:
		return errors.New("mention inconnue")
	}
	return pictureURL(s.Image)
}

func (m *messageStyle) validate() error {
	m.Sender, m.Avatar = strings.TrimSpace(m.Sender), strings.TrimSpace(m.Avatar)
	if tooLong(m.Sender, 80) {
		return errors.New("texte trop long")
	}
	if reservedName(m.Sender) {
		return errors.New("Discord refuse un nom contenant « discord » ou « clyde »")
	}
	if err := pictureURL(m.Avatar); err != nil {
		return err
	}
	if err := m.Down.validate(); err != nil {
		return err
	}
	return m.Up.validate()
}

func decodeStyle(raw string) *messageStyle {
	var m messageStyle
	if raw == "" || json.Unmarshal([]byte(raw), &m) != nil {
		return nil
	}
	return &m
}

func (s *Store) SetChannelStyle(id int64, m messageStyle) error {
	c, err := s.Channel(id)
	if err != nil {
		return err
	}
	if c.Type != "discord" {
		return errors.New("la personnalisation n'existe que pour Discord")
	}
	if err := m.validate(); err != nil {
		return err
	}
	raw := ""
	if m != (messageStyle{}) {
		data, err := json.Marshal(m)
		if err != nil {
			return err
		}
		raw = string(data)
	}
	_, err = s.db.Exec(`UPDATE channels SET style=? WHERE id=?`, raw, id)
	return err
}

func (a Alert) fill(template string, escape func(string) string) string {
	duration := ""
	if a.Status == "up" && a.Duration > 0 && a.Type != "cert" {
		duration = humanDuration(a.Duration)
	}
	kind := ""
	if name := typeNames[a.Type]; name != "" {
		kind = say(name)
	}
	return strings.NewReplacer(
		"{name}", escape(a.Name), "{state}", a.Subtitle, "{reason}", escape(a.Message), "{type}", escape(kind),
		"{address}", escape(a.Target), "{duration}", duration, "{host}", escape(a.Host), "{date}", a.At.Format(say("02/01/2006 à 15:04:05")),
	).Replace(template)
}

type component map[string]any

func text(s string) component { return component{"type": 10, "content": s} }

func or(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func discordMessage(a Alert) map[string]any {
	var m messageStyle
	if a.Style != nil {
		m = *a.Style
	}
	var s stateStyle
	switch a.Status {
	case "down":
		s = m.Down
	case "up":
		s = m.Up
	}
	line := func(template string) string { return strings.TrimSpace(oneLine(a.fill(template, markdown.Replace))) }

	var parts []component
	if title := line(or(s.Title, "{name}")); title != "" {
		parts = append(parts, text("# "+title), component{"type": 14, "divider": true, "spacing": 1})
	}
	if subtitle := line(or(s.Subtitle, "{state}")); subtitle != "" {
		parts = append(parts, text("### "+subtitle))
	}
	hidden := map[string]bool{say("Raison"): s.HideReason, say("Type"): s.HideType, say("Adresse"): s.HideAddress, say("Durée de la panne"): s.HideDuration}
	var quoted []string
	for _, l := range a.Lines {
		if !hidden[l[0]] {
			quoted = append(quoted, "> **"+l[0]+"**"+say(" : ")+markdown.Replace(l[1]))
		}
	}
	if len(quoted) > 0 {
		parts = append(parts, text(strings.Join(quoted, "\n")))
	}
	if extra := strings.TrimSpace(a.fill(s.Extra, markdown.Replace)); extra != "" {
		parts = append(parts, text(extra))
	}
	if s.Image != "" {
		parts = append(parts, component{"type": 12, "items": []component{{"media": component{"url": s.Image}}}})
	}
	if footer := line(or(s.Footer, "{host} · {date}")); !s.HideFooter && footer != "" {
		parts = append(parts, text("-# "+footer))
	}
	if len(parts) == 0 {
		parts = append(parts, text("### "+a.Subtitle))
	}
	container := component{"type": 17, "components": parts}
	if color, err := strconv.ParseInt(strings.TrimPrefix(s.Color, "#"), 16, 32); err == nil {
		container["accent_color"] = color
	}

	components := []component{container}
	allowed := map[string]any{"parse": []string{}}
	mention := ""
	switch s.Mention {
	case "here", "everyone":
		mention, allowed["parse"] = "@"+s.Mention, []string{"everyone"}
	case "role":
		mention, allowed["roles"] = "<@&"+s.MentionID+">", []string{s.MentionID}
	case "user":
		mention, allowed["users"] = "<@"+s.MentionID+">", []string{s.MentionID}
	}
	if mention != "" {
		components = append([]component{text(mention)}, components...)
	}

	sender := strings.TrimSpace(oneLine(a.fill(m.Sender, func(v string) string { return v })))
	if sender == "" || reservedName(sender) {
		sender = senderName(a.Host)
	}
	if r := []rune(sender); len(r) > 80 {
		sender = string(r[:80])
	}
	payload := map[string]any{"flags": 32768, "username": sender, "allowed_mentions": allowed, "components": components}
	if m.Avatar != "" {
		payload["avatar_url"] = m.Avatar
	}
	return payload
}

func sampleAlert(host, status string) Alert {
	e := Event{Name: say("Mon service"), Type: "http", Target: "https://exemple.com", TS: time.Now().Unix(),
		Status: status, Message: say("Réponse HTTP %d (attendu : %s)", 502, "200-299")}
	if status == "up" {
		e.Message, e.Duration = "HTTP 200", 754
	}
	return eventAlert(host, e)
}
