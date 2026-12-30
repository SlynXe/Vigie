package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"html"
	"io"
	"mime"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type Alert struct {
	Host, Name, Subtitle  string
	Status                string
	Type, Target, Message string
	Duration              int64
	At                    time.Time
	Lines                 [][2]string
	Style                 *messageStyle
}

var typeNames = map[string]string{"http": "HTTP", "tcp": "Port TCP", "ping": "Ping", "docker": "Conteneur Docker",
	"game": "Serveur de jeu", "update": "Mise à jour", "battery": "Machine", "disk": "Machine", "temp": "Machine", "offline": "Machine", "cert": "Certificat HTTPS"}

func humanDuration(sec int64) string {
	switch {
	case sec < 60:
		return say("%d s", sec)
	case sec < 3600:
		return say("%d min", sec/60)
	case sec < 86400:
		return say("%d h %02d", sec/3600, sec%3600/60)
	}
	return say("%d j %d h", sec/86400, sec%86400/3600)
}

func publicTarget(target string) string {
	u, err := url.Parse(target)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return target
	}
	u.User, u.RawQuery, u.Fragment = nil, "", ""
	return u.String()
}

var subtitles = map[string][2]string{
	"battery": {"Coupure de courant", "Courant revenu"},
	"disk":    {"Disque presque plein", "Disque de nouveau normal"},
	"temp":    {"Température élevée", "Température redevenue normale"},
	"offline": {"Machine injoignable", "De retour en ligne"},
	"cert":    {"Certificat bientôt expiré", "Certificat renouvelé"},
	"game":    {"Serveur de jeu arrêté", "Serveur de jeu relancé"},
	"update":  {"Mise à jour disponible", "Mise à jour disponible"},
}

func eventAlert(host string, e Event) Alert {
	words, known := subtitles[e.Type]
	if !known {
		words = [2]string{"Hors ligne", "De retour en ligne"}
	}
	words = [2]string{say(words[0]), say(words[1])}
	a := Alert{Host: host, Name: e.Name, Subtitle: words[0], Status: e.Status, Type: e.Type,
		Target: publicTarget(e.Target), Message: e.Message, Duration: e.Duration, At: time.Unix(e.TS, 0)}
	if e.Status == "up" {
		a.Subtitle = words[1]
		if e.Type == "docker" {
			a.Message = say("Le conteneur tourne à nouveau")
		}
	}
	a.Lines = [][2]string{{say("Raison"), a.Message}, {say("Type"), say(typeNames[e.Type])}}
	if a.Target != "" {
		a.Lines = append(a.Lines, [2]string{say("Adresse"), a.Target})
	}
	if e.Status == "up" && e.Duration > 0 && e.Type != "cert" {
		a.Lines = append(a.Lines, [2]string{say("Durée de la panne"), humanDuration(e.Duration)})
	}
	return a
}

func testAlert(host, title string) Alert {
	return Alert{Host: host, Name: title, Subtitle: say("Test des alertes"), Status: "test", Type: "test", At: time.Now(),
		Message: say("Message d'essai demandé"), Lines: [][2]string{{say("Raison"), say("message d'essai demandé")}, {say("Type"), "test"}}}
}

func (a Alert) footer() string { return a.Host + " · " + a.At.Format(say("02/01/2006 à 15:04:05")) }

func oneLine(s string) string { return strings.NewReplacer("\r", " ", "\n", " ").Replace(s) }

func (a Alert) text() string {
	var b strings.Builder
	for _, l := range a.Lines {
		b.WriteString(l[0] + say(" : ") + oneLine(l[1]) + "\n")
	}
	b.WriteString(a.footer())
	return b.String()
}

type retryLater struct{ after time.Duration }

func (r retryLater) Error() string { return say("le service demande d'attendre %s", r.after) }

var errRejected = errors.New("le service a refusé le message")

func postJSON(ctx context.Context, client *http.Client, target string, headers map[string]string, payload any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return errors.New("adresse illisible")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Vigie")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := client.Do(req)
	if err != nil {
		return errorf("service injoignable : %s", explain(err))
	}
	defer res.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(res.Body, 4<<10))
	switch {
	case res.StatusCode < 300:
		return nil
	case res.StatusCode == http.StatusTooManyRequests:
		sec, _ := strconv.ParseFloat(res.Header.Get("Retry-After"), 64)
		return retryLater{time.Duration(max(sec, 5) * float64(time.Second))}
	case res.StatusCode >= 500:
		return errorf("le service a répondu %d", res.StatusCode)
	}
	var e struct{ Message, Description, Error string }
	_ = json.Unmarshal(answer, &e)
	why := e.Message + e.Description + e.Error
	if len(why) > 120 {
		why = strings.ToValidUTF8(why[:120], "")
	}
	return errorf("%w (%d %s)", errRejected, res.StatusCode, why)
}

var discordHosts = map[string]bool{"discord.com": true, "discordapp.com": true, "ptb.discord.com": true, "canary.discord.com": true}

func checkWebhook(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || !discordHosts[u.Host] || !strings.HasPrefix(u.Path, "/api/webhooks/") {
		return errors.New("ce n'est pas une adresse de webhook Discord")
	}
	return nil
}

var markdown = strings.NewReplacer(`\`, `\\`, "*", `\*`, "_", `\_`, "`", "\\`", "~", `\~`, "|", `\|`, "\n", " ", "\r", " ")

func senderName(host string) string {
	low := strings.ToLower(host)
	if strings.Contains(low, "discord") || strings.Contains(low, "clyde") {
		return "Vigie"
	}
	return say("Statut %s", host)
}

func sendDiscord(ctx context.Context, client *http.Client, cfg map[string]string, a Alert) error {
	u, err := url.Parse(cfg["url"])
	if err != nil {
		return errors.New("adresse de webhook illisible")
	}
	q := u.Query()
	q.Set("with_components", "true")
	q.Set("wait", "true")
	u.RawQuery = q.Encode()
	return postJSON(ctx, client, u.String(), nil, discordMessage(a))
}

var (
	telegramAPI   = "https://api.telegram.org"
	telegramToken = regexp.MustCompile(`^[0-9]{5,}:[A-Za-z0-9_-]{30,}$`)
	telegramChat  = regexp.MustCompile(`^(-?[0-9]+|@[A-Za-z0-9_]{4,})$`)
)

func telegramText(a Alert) string {
	quoted := make([]string, len(a.Lines))
	for i, l := range a.Lines {
		quoted[i] = "<b>" + l[0] + "</b>" + say(" : ") + html.EscapeString(oneLine(l[1]))
	}
	return "<b>" + html.EscapeString(oneLine(a.Name)) + "</b>\n\n" + a.Subtitle + "\n<blockquote>" +
		strings.Join(quoted, "\n") + "</blockquote>\n<i>" + html.EscapeString(a.footer()) + "</i>"
}

func sendTelegram(ctx context.Context, client *http.Client, cfg map[string]string, a Alert) error {
	return postJSON(ctx, client, telegramAPI+"/bot"+cfg["token"]+"/sendMessage", nil, map[string]any{
		"chat_id": cfg["chat"], "text": telegramText(a), "parse_mode": "HTML",
		"link_preview_options": map[string]bool{"is_disabled": true},
	})
}

var ntfyTopic = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func sendNtfy(ctx context.Context, client *http.Client, cfg map[string]string, a Alert) error {
	headers := map[string]string{}
	if cfg["token"] != "" {
		headers["Authorization"] = "Bearer " + cfg["token"]
	}
	tag, priority := "bell", 3
	switch a.Status {
	case "down":
		tag, priority = "red_circle", 4
	case "up":
		tag = "green_circle"
	}
	return postJSON(ctx, client, cfg["server"], headers, map[string]any{
		"topic": cfg["topic"], "title": oneLine(a.Name) + say(" : ") + a.Subtitle, "message": a.text(),
		"tags": []string{tag}, "priority": priority,
	})
}

func sendGeneric(ctx context.Context, client *http.Client, cfg map[string]string, a Alert) error {
	return postJSON(ctx, client, cfg["url"], nil, map[string]any{
		"status": a.Status, "title": a.Subtitle, "name": a.Name, "type": a.Type, "target": a.Target,
		"message": a.Message, "duration": a.Duration, "host": a.Host, "time": a.At.Format(time.RFC3339),
	})
}

func emailBody(cfg map[string]string, a Alert, to []string) []byte {
	subject := "[" + oneLine(a.Host) + "] " + oneLine(a.Name) + say(" : ") + a.Subtitle
	return []byte("From: " + cfg["from"] + "\r\nTo: " + strings.Join(to, ", ") +
		"\r\nSubject: " + mime.QEncoding.Encode("utf-8", subject) +
		"\r\nDate: " + time.Now().Format(time.RFC1123Z) +
		"\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\n" +
		strings.ReplaceAll(a.text(), "\n", "\r\n") + "\r\n")
}

func addresses(list string) ([]string, error) {
	parsed, err := mail.ParseAddressList(list)
	if err != nil {
		return nil, errors.New("adresse e-mail invalide")
	}
	out := make([]string, len(parsed))
	for i, p := range parsed {
		out[i] = p.Address
	}
	return out, nil
}

func sendEmail(ctx context.Context, _ *http.Client, cfg map[string]string, a Alert) (err error) {
	defer func() {
		var proto *textproto.Error
		if errors.As(err, &proto) && proto.Code >= 500 {
			err = errorf("%w (%d)", errRejected, proto.Code)
		}
	}()
	to, err := addresses(cfg["to"])
	if err != nil {
		return err
	}
	from, err := addresses(cfg["from"])
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(cfg["host"], cfg["port"]))
	if err != nil {
		return errorf("serveur de messagerie injoignable : %s", explain(err))
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	secure := &tls.Config{ServerName: cfg["host"]}
	if cfg["security"] == "tls" {
		conn = tls.Client(conn, secure)
	}
	c, err := smtp.NewClient(conn, cfg["host"])
	if err != nil {
		conn.Close()
		return errors.New("le serveur de messagerie ne répond pas correctement")
	}
	defer c.Close()
	if cfg["security"] == "starttls" {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return errors.New("le serveur ne propose pas STARTTLS")
		}
		if err := c.StartTLS(secure); err != nil {
			return errorf("chiffrement refusé : %s", explain(err))
		}
	}
	if cfg["username"] != "" {
		if err := c.Auth(smtp.PlainAuth("", cfg["username"], cfg["password"], cfg["host"])); err != nil {
			return errorf("identification refusée : %w", err)
		}
	}
	if err := c.Mail(from[0]); err != nil {
		return err
	}
	for _, rcpt := range to {
		if err := c.Rcpt(rcpt); err != nil {
			return err
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(emailBody(cfg, a, to)); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

type channelKind struct {
	fields []string
	check  func(cfg map[string]string) error
	send   func(context.Context, *http.Client, map[string]string, Alert) error
	hint   func(cfg map[string]string) string
}

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Host
}

func webURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("l'adresse doit commencer par http:// ou https://")
	}
	return nil
}

var channelKinds = map[string]channelKind{
	"discord": {
		fields: []string{"url"},
		check:  func(c map[string]string) error { return checkWebhook(c["url"]) },
		send:   sendDiscord,
		hint:   func(map[string]string) string { return "" },
	},
	"telegram": {
		fields: []string{"token", "chat"},
		check: func(c map[string]string) error {
			if !telegramToken.MatchString(c["token"]) {
				return errors.New("jeton de bot invalide (donné par @BotFather)")
			}
			if !telegramChat.MatchString(c["chat"]) {
				return errors.New("identifiant de discussion invalide (un nombre ou @nom)")
			}
			return nil
		},
		send: sendTelegram,
		hint: func(c map[string]string) string { return say("discussion %s", c["chat"]) },
	},
	"email": {
		fields: []string{"host", "port", "security", "username", "password", "from", "to"},
		check: func(c map[string]string) error {
			if !hostName.MatchString(c["host"]) {
				return errors.New("serveur SMTP invalide")
			}
			if p, err := strconv.Atoi(c["port"]); err != nil || p < 1 || p > 65535 {
				return errors.New("port SMTP invalide")
			}
			if !slices.Contains([]string{"starttls", "tls", "none"}, c["security"]) {
				return errors.New("chiffrement inconnu")
			}
			if from, err := addresses(c["from"]); err != nil || len(from) != 1 {
				return errors.New("adresse d'expéditeur invalide")
			}
			if _, err := addresses(c["to"]); err != nil {
				return errors.New("adresse de destinataire invalide")
			}
			return nil
		},
		send: sendEmail,
		hint: func(c map[string]string) string { return say("vers %s", c["to"]) },
	},
	"ntfy": {
		fields: []string{"server", "topic", "token"},
		check: func(c map[string]string) error {
			if c["server"] == "" {
				c["server"] = "https://ntfy.sh"
			}
			if !ntfyTopic.MatchString(c["topic"]) {
				return errors.New("sujet ntfy invalide (lettres, chiffres, - et _)")
			}
			if c["token"] != "" && !clearTextAllowed(c["server"]) {
				return errors.New("en http, le jeton circulerait en clair : utilise https (http n'est accepté que sur un réseau privé)")
			}
			return webURL(c["server"])
		},
		send: sendNtfy,
		hint: func(c map[string]string) string { return hostOf(c["server"]) },
	},
	"webhook": {
		fields: []string{"url"},
		check:  func(c map[string]string) error { return webURL(c["url"]) },
		send:   sendGeneric,
		hint:   func(c map[string]string) string { return hostOf(c["url"]) },
	},
}

func checkChannel(kind string, cfg map[string]string) (map[string]string, error) {
	k, ok := channelKinds[kind]
	if !ok {
		return nil, errors.New("moyen d'alerte inconnu")
	}
	out := map[string]string{}
	for _, f := range k.fields {
		v := cfg[f]
		if f != "password" {
			v = strings.TrimSpace(v)
		}
		if len(v) > 500 || strings.ContainsAny(v, "\r\n") {
			return nil, errors.New("valeur trop longue ou invalide")
		}
		out[f] = v
	}
	return out, k.check(out)
}
