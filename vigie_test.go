package main

import (
	"bufio"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func fromHome(path string) *http.Request {
	req := httptest.NewRequest("GET", path, nil)
	req.Host, req.RemoteAddr = "192.168.1.10:8095", "192.168.1.20:40000"
	return req
}

func openWritable(t *testing.T, path string) (*sql.DB, error) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	return db, nil
}

func newStore(t *testing.T) *Store {
	t.Helper()
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func addMonitor(t *testing.T, st *Store, typ, target string) Monitor {
	t.Helper()
	m := NewMonitor()
	m.Name, m.Type, m.Target = "Test "+typ, typ, target
	if err := st.SaveMonitor(&m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestTransition(t *testing.T) {
	status, fails := "unknown", 0
	var events []string
	for _, ok := range []bool{true, false, false, false, false, true, false, true} {
		var e string
		status, fails, e = transition(status, fails, 2, ok)
		events = append(events, e)
	}
	if got := strings.Join(events, ","); got != ",,,down,,up,," {
		t.Fatalf("évènements : %q", got)
	}
	if status != "up" || fails != 0 {
		t.Fatalf("état final : %s %d", status, fails)
	}
}

func TestValidate(t *testing.T) {
	bad := []Monitor{
		{Type: "http", Target: "javascript:alert(1)"}, {Type: "tcp", Target: "hote"}, {Type: "tcp", Target: "hote:99999"},
		{Type: "ping", Target: "-f"}, {Type: "docker", Target: "../secrets"}, {Type: "autre", Target: "x"},
	}
	for _, m := range bad {
		n := NewMonitor()
		n.Name, n.Type, n.Target = "x", m.Type, m.Target
		if n.Validate() == nil {
			t.Errorf("%s %q aurait dû être refusé", m.Type, m.Target)
		}
	}
	c := Card{Title: "x", URLLan: "javascript:alert(1)"}
	if c.Validate() == nil {
		t.Error("adresse javascript acceptée")
	}
}

func TestProbes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/401" {
			w.WriteHeader(401)
		}
	}))
	defer srv.Close()
	probe := func(typ, target, codes string) Result {
		m := NewMonitor()
		m.Type, m.Target, m.Codes, m.Timeout = typ, target, codes, 3
		return Probe(context.Background(), m)
	}
	if r := probe("http", srv.URL, "200-299"); !r.OK {
		t.Error("HTTP 200 :", r.Msg)
	}
	if r := probe("http", srv.URL+"/401", "200-299"); r.OK {
		t.Error("401 aurait dû échouer")
	}
	if r := probe("http", srv.URL+"/401", "401"); !r.OK {
		t.Error("401 attendu :", r.Msg)
	}
	addr := strings.TrimPrefix(srv.URL, "http://")
	if r := probe("tcp", addr, ""); !r.OK {
		t.Error("TCP :", r.Msg)
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	closed := ln.Addr().String()
	ln.Close()
	if r := probe("tcp", closed, ""); r.OK {
		t.Error("port fermé déclaré ouvert")
	}
}

func TestDockerProbe(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skip("sockets unix indisponibles :", err)
	}
	state := `{"State":{"Running":true,"Status":"running"}}`
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/containers/web/json" {
			w.WriteHeader(404)
			return
		}
		io.WriteString(w, state)
	})}
	go srv.Serve(ln)
	defer srv.Close()
	old := dockerSocket
	dockerSocket = sock
	defer func() { dockerSocket = old }()
	ctx := context.Background()
	if r := probeDocker(ctx, "web"); !r.OK {
		t.Error(r.Msg)
	}
	state = `{"State":{"Running":false,"Status":"exited"}}`
	if r := probeDocker(ctx, "web"); r.OK || !strings.Contains(r.Msg, "exited") {
		t.Error("conteneur arrêté :", r.Msg)
	}
	state = `{"State":{"Running":true,"Status":"running","Health":{"Status":"starting"}}}`
	if r := probeDocker(ctx, "web"); !r.Skip {
		t.Error("démarrage non ignoré")
	}
	if r := probeDocker(ctx, "absent"); r.OK || r.Msg != "Conteneur introuvable" {
		t.Error(r.Msg)
	}
}

func TestServiceUsage(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skip("sockets unix indisponibles :", err)
	}
	calls := 0
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/containers/json" {
			io.WriteString(w, `[{"Id":"abc123","Names":["/web"]}]`)
			return
		}
		calls++
		fmt.Fprintf(w, `{"cpu_stats":{"cpu_usage":{"total_usage":%d},"system_cpu_usage":%d},
			"memory_stats":{"usage":3000,"stats":{"inactive_file":1000}},"networks":{"eth0":{"rx_bytes":%d,"tx_bytes":0}}}`,
			calls*100, calls*1000, calls*500)
	})}
	go srv.Serve(ln)
	defer srv.Close()
	old := dockerSocket
	dockerSocket = sock
	defer func() { dockerSocket = old }()
	var u Usage
	list, err := u.Get(context.Background())
	if err != nil || len(list) != 1 {
		t.Fatal(err, list)
	}
	s := list[0]
	if s.Name != "web" || s.Mem != 2000 || s.CPU == nil || *s.CPU != 10 || s.Rx == nil || *s.Rx <= 0 {
		t.Fatalf("%+v", s)
	}
}

func TestHostReadings(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := procDir
	procDir = dir
	defer func() { procDir = old }()
	write("meminfo", "MemTotal: 1000 kB\nMemFree: 100 kB\nMemAvailable: 700 kB\nSwapTotal: 50 kB\nSwapFree: 40 kB\n")
	write("diskstats", "8 0 sda 1 0 10 0 1 0 20 0 0 0\n8 1 sda1 1 0 10 0 1 0 20 0 0 0\n252 0 dm-0 1 0 10 0 1 0 20 0 0 0\n")
	if m := readMem(); m.used != 300*1024 || m.cache != 600*1024 || m.swapUsed != 10*1024 {
		t.Errorf("mémoire : %+v", m)
	}
	if r, w, ok := readDisk(); !ok || r != 10*512 || w != 20*512 {
		t.Error("disque :", r, w, ok)
	}
}

func TestSeveralWebhooks(t *testing.T) {
	got := map[string]int{}
	broken := true
	discord := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/b") && broken {
			w.WriteHeader(500)
			return
		}
		got[r.URL.Path]++
		w.Write([]byte(`{}`))
	}))
	defer discord.Close()
	st := newStore(t)
	add := func(name, path string) int64 {
		id, err := st.AddChannel(name, "discord", map[string]string{"url": discord.URL + path})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	add("a", "/api/webhooks/1/a")
	add("b", "/api/webhooks/2/b")
	off := add("c", "/api/webhooks/3/c")
	disabled := false
	if err := st.UpdateChannel(off, nil, &disabled, nil); err != nil {
		t.Fatal(err)
	}
	m := addMonitor(t, st, "docker", "web")
	for range 3 {
		st.Record(m.ID, false, 1, "arrêté", time.Now())
	}
	n := NewNotifier(st)
	n.client = discord.Client()
	n.Flush(context.Background())
	if events, _ := st.Events(0, 1); events[0].Notify != "pending" {
		t.Error("état :", events[0].Notify)
	}
	broken = false
	n.Flush(context.Background())
	n.Flush(context.Background())
	if got["/api/webhooks/1/a"] != 1 || got["/api/webhooks/2/b"] != 1 || got["/api/webhooks/3/c"] != 0 {
		t.Errorf("envois : %v", got)
	}
	if events, _ := st.Events(0, 1); events[0].Notify != "sent" {
		t.Error("état final :", events[0].Notify)
	}
}

func TestWebhookMigration(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.SetSetting("discord_webhook", "https://discord.com/api/webhooks/1/ancien")
	st.Close()
	for range 2 {
		st, err := OpenStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		c, _ := st.Channels()
		if len(c) != 1 || c[0].Type != "discord" || c[0].Config["url"] != "https://discord.com/api/webhooks/1/ancien" || !c[0].Enabled || st.Setting("discord_webhook", "") != "" {
			t.Fatalf("%d moyen(s)", len(c))
		}
		st.Close()
	}
}

func TestOtherChannels(t *testing.T) {
	bodies := map[string]string{}
	var auth string
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies[r.URL.Path] = string(b)
		if r.URL.Path == "/" {
			auth = r.Header.Get("Authorization")
		}
	}))
	defer web.Close()
	old := telegramAPI
	telegramAPI = web.URL
	defer func() { telegramAPI = old }()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	mailBody := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		in := bufio.NewReader(c)
		fmt.Fprint(c, "220 essai\r\n")
		data, inData := "", false
		for {
			line, err := in.ReadString('\n')
			if err != nil {
				return
			}
			switch {
			case inData && line == ".\r\n":
				inData = false
				mailBody <- data
				fmt.Fprint(c, "250 ok\r\n")
			case inData:
				data += line
			case strings.HasPrefix(line, "DATA"):
				inData = true
				fmt.Fprint(c, "354 allez\r\n")
			case strings.HasPrefix(line, "QUIT"):
				fmt.Fprint(c, "221 fin\r\n")
				return
			default:
				fmt.Fprint(c, "250 ok\r\n")
			}
		}
	}()
	_, port, _ := net.SplitHostPort(ln.Addr().String())

	token := "123456:secretAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	st := newStore(t)
	for kind, cfg := range map[string]map[string]string{
		"telegram": {"token": token, "chat": "-100123"},
		"ntfy":     {"server": web.URL, "topic": "alertes", "token": "tk_secret"},
		"webhook":  {"url": web.URL + "/crochet"},
		"email":    {"host": "127.0.0.1", "port": port, "security": "none", "from": "vigie@example.com", "to": "moi@example.com, toi@example.com"},
	} {
		clean, err := checkChannel(kind, cfg)
		if err != nil {
			t.Fatal(kind, err)
		}
		if _, err := st.AddChannel(kind, kind, clean); err != nil {
			t.Fatal(kind, err)
		}
	}
	m := addMonitor(t, st, "docker", "web")
	m.Name = "Base <1>\nBcc: x@example.com"
	if err := st.SaveMonitor(&m); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		st.Record(m.ID, false, 1, "arrêté", time.Now())
	}
	NewNotifier(st).Flush(context.Background())
	if events, _ := st.Events(0, 1); events[0].Notify != "sent" {
		t.Fatal("état :", events[0].Notify)
	}
	tg := bodies["/bot"+token+"/sendMessage"]
	for _, w := range []string{`"chat_id":"-100123"`, "Hors ligne", "\\u003cblockquote", "Base \\u0026lt;1"} {
		if !strings.Contains(tg, w) {
			t.Errorf("telegram sans %q : %s", w, tg)
		}
	}
	if !strings.Contains(bodies["/"], `"topic":"alertes"`) || auth != "Bearer tk_secret" {
		t.Error("ntfy :", bodies["/"], auth)
	}
	if !strings.Contains(bodies["/crochet"], `"status":"down"`) {
		t.Error("webhook :", bodies["/crochet"])
	}
	select {
	case got := <-mailBody:
		head, _, _ := strings.Cut(got, "\r\n\r\n")
		if !strings.Contains(head, "To: moi@example.com, toi@example.com") || strings.Contains(head, "\r\nBcc:") || !strings.Contains(got, "Raison : arrêté") {
			t.Error("e-mail :", got)
		}
	case <-time.After(5 * time.Second):
		t.Error("aucun e-mail reçu")
	}
	telegramAPI = "http://127.0.0.1:1"
	err = sendTelegram(context.Background(), http.DefaultClient, map[string]string{"token": token, "chat": "1"}, testAlert("h", "t"))
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Error("erreur :", err)
	}
	for kind, cfg := range map[string]map[string]string{
		"discord": {"url": "https://example.com/api/webhooks/1/a"}, "telegram": {"token": "abc", "chat": "1"},
		"email": {"host": "smtp.example.com", "port": "587", "security": "starttls", "from": "a@example.com", "to": "pas-une-adresse"},
		"ntfy":  {"topic": "../x"}, "webhook": {"url": "file:///etc/passwd"}, "pigeon": {},
	} {
		if _, err := checkChannel(kind, cfg); err == nil {
			t.Error("accepté :", kind)
		}
	}
}

func TestOutageAlerts(t *testing.T) {
	var received []string
	discord := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("with_components") != "true" {
			t.Error("with_components manquant")
		}
		b, _ := io.ReadAll(r.Body)
		received = append(received, string(b))
		w.Write([]byte(`{}`))
	}))
	defer discord.Close()

	st := newStore(t)
	st.AddChannel("test", "discord", map[string]string{"url": discord.URL + "/api/webhooks/1/jeton-de-test"})
	m := addMonitor(t, st, "docker", "web")
	n := NewNotifier(st)
	n.client = discord.Client()
	now := time.Now().Add(-10 * time.Minute)
	for i := range 3 {
		r, err := st.Record(m.ID, false, 1, "Conteneur arrêté, état : exited", now.Add(time.Duration(i)*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if r.Event != (i == 2) {
			t.Fatalf("essai %d : évènement = %v", i, r.Event)
		}
	}
	n.Flush(context.Background())
	if r, _ := st.Record(m.ID, true, 1, "Conteneur en marche", now.Add(5*time.Minute)); !r.Event || r.Status != "up" {
		t.Fatal("pas d'évènement de retour")
	}
	n.Flush(context.Background())
	if len(received) != 2 {
		t.Fatalf("%d messages", len(received))
	}
	var msg struct {
		Flags      int
		Components []struct {
			Type       int
			Accent     *int `json:"accent_color"`
			Components []struct {
				Type    int
				Content string
			}
		}
	}
	if err := json.Unmarshal([]byte(received[0]), &msg); err != nil {
		t.Fatal(err)
	}
	box := msg.Components[0]
	if msg.Flags != 32768 || box.Type != 17 || box.Accent != nil {
		t.Fatalf("enveloppe : %s", received[0])
	}
	want := []string{"# Test docker", "", "### Hors ligne", "> **Raison** : Conteneur arrêté", "-# "}
	for i, w := range want {
		if !strings.HasPrefix(box.Components[i].Content, w) {
			t.Errorf("bloc %d : %q", i, box.Components[i].Content)
		}
	}
	if box.Components[1].Type != 14 {
		t.Error("séparateur manquant")
	}
	for _, s := range []string{"De retour en ligne", "Le conteneur tourne", "Durée de la panne** : 5 min"} {
		if !strings.Contains(received[1], s) {
			t.Errorf("retour en ligne sans %q : %s", s, received[1])
		}
	}
	events, _ := st.Events(0, 10)
	if len(events) != 2 || events[0].Notify != "sent" || events[1].Notify != "sent" {
		t.Fatalf("journal : %+v", events)
	}
	if up := st.Uptime(m.ID, now.Add(-time.Hour)); up == nil || *up != 25 {
		t.Errorf("disponibilité : %v", up)
	}
}

func TestAlertsDisabled(t *testing.T) {
	st := newStore(t)
	st.AddChannel("test", "discord", map[string]string{"url": "https://discord.com/api/webhooks/1/x"})
	st.SetSetting("alerts_enabled", "0")
	m := addMonitor(t, st, "tcp", "127.0.0.1:1")
	for range 3 {
		st.Record(m.ID, false, 1, "non", time.Now())
	}
	events, _ := st.Events(0, 10)
	if len(events) != 1 || events[0].Notify != "skipped" {
		t.Fatalf("%+v", events)
	}
}

func TestWebhookCheck(t *testing.T) {
	if checkWebhook("https://discord.com/api/webhooks/1/abc") != nil {
		t.Error("webhook valide refusé")
	}
	for _, u := range []string{"http://discord.com/api/webhooks/1/a", "https://discord.com.evil.fr/api/webhooks/1/a", "https://exemple.fr/api/webhooks/1/a"} {
		if checkWebhook(u) == nil {
			t.Error("accepté :", u)
		}
	}
}

func TestHistoryAndPurge(t *testing.T) {
	st := newStore(t)
	m := addMonitor(t, st, "tcp", "127.0.0.1:1")
	now := time.Now()
	st.Record(m.ID, true, 10, "", now.Add(-100*24*time.Hour))
	st.Record(m.ID, true, 20, "", now.Add(-10*24*time.Hour))
	st.Record(m.ID, true, 30, "", now.Add(-time.Hour))
	st.Record(m.ID, false, 99, "", now.Add(-time.Minute))
	minute := now.Unix()/60*60 - 60
	values := func(cpu float64, temp *float64) []*float64 {
		v := make([]*float64, len(hostFields))
		v[0], v[12] = &cpu, temp
		return v
	}
	temp, cpu := 50.0, 5.0
	for _, err := range []error{
		st.AddHost(0, minute-60, values(20, nil)),
		st.AddHost(0, minute, values(10, &temp)),
		st.AddContainers(0, minute-60, []ServiceUsage{{Name: "web", Mem: 100}}),
		st.AddContainers(0, minute, []ServiceUsage{{Name: "web", Mem: 300, CPU: &cpu}, {Name: "db", Mem: 50}}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	c, err := st.ContainerHistory(0, ranges["1h"], now)
	if err != nil || len(c.T) != 2 || len(c.List) != 2 {
		t.Fatal(err, c)
	}
	for _, s := range c.List {
		if len(s.Mem) != 2 || (s.Name == "db" && (s.Mem[0] != nil || *s.Mem[1] != 50)) {
			t.Errorf("%s : %v", s.Name, s.Mem)
		}
	}
	if err := st.Purge(now); err != nil {
		t.Fatal(err)
	}
	for name, r := range ranges {
		p, err := st.History(m.ID, r, now)
		if err != nil || (len(p) == 0 && r.Span > time.Hour) {
			t.Fatal(name, err, len(p))
		}
		h, err := st.HostHistory(0, r, now)
		if err != nil || len(h.T) == 0 || len(h.V["cpu"]) != len(h.T) {
			t.Fatal(name, err, h.T)
		}
	}
	p, _ := st.History(m.ID, ranges["90j"], now)
	total := 0
	for _, x := range p {
		total += x.Total
	}
	if total != 3 {
		t.Errorf("après purge : %d essais sur 90 jours", total)
	}
}

func TestAPIAccess(t *testing.T) {
	st := newStore(t)
	m := addMonitor(t, st, "http", "http://u:secretdansurl@127.0.0.1:1/x?token=secretdanslaquestion")
	hook := "https://discord.com/api/webhooks/1/jeton-tres-secret"
	st.AddChannel("test", "discord", map[string]string{"url": hook})
	if err := st.SetPassword("admin", "mot-de-passe-de-test"); err != nil {
		t.Fatal(err)
	}
	n := NewNotifier(st)
	app := &Server{st: st, notify: n, engine: NewEngine(st, n.Wake), metrics: NewMetrics(t.TempDir())}
	srv := httptest.NewServer(app.Handler())
	defer srv.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	call := func(method, path, body string, csrf bool) (int, string) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		if csrf {
			req.Header.Set("X-Vigie", "1")
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	code, body := call("GET", "/api/state", "", false)
	if code != 200 || strings.Contains(body, "secretdans") || strings.Contains(body, "jeton-tres-secret") {
		t.Fatalf("lecture publique : %d %s", code, body)
	}
	for _, c := range []struct{ method, path string }{
		{"POST", "/api/monitors"}, {"DELETE", "/api/monitors/1"}, {"POST", "/api/cards"}, {"PUT", "/api/settings"}, {"POST", "/api/channels"}, {"POST", "/api/channels/1/test"}, {"DELETE", "/api/channels/1"},
	} {
		if code, _ := call(c.method, c.path, `{}`, true); code != 401 {
			t.Errorf("%s %s sans compte : %d", c.method, c.path, code)
		}
	}
	if code, _ := call("GET", "/api/settings", "", false); code != 401 {
		t.Error("réglages lisibles sans compte")
	}
	if code, _ := call("POST", "/api/login", `{"username":"admin","password":"faux"}`, true); code != 401 {
		t.Error("mauvais mot de passe :", code)
	}
	login := `{"username":"admin","password":"mot-de-passe-de-test","remember":true}`
	if code, _ := call("POST", "/api/login", login, false); code != 403 {
		t.Error("requête sans en-tête acceptée :", code)
	}
	if code, body := call("POST", "/api/login", login, true); code != 200 {
		t.Fatal("connexion :", code, body)
	}
	for _, remember := range []bool{true, false} {
		req := httptest.NewRequest("POST", "/api/login", strings.NewReader(
			`{"username":"admin","password":"mot-de-passe-de-test","remember":`+strconv.FormatBool(remember)+`}`))
		req.Header.Set("X-Vigie", "1")
		rec := httptest.NewRecorder()
		app.Handler().ServeHTTP(rec, req)
		cookie := rec.Result().Cookies()[0]
		want := 0
		if remember {
			want = 30 * 24 * 3600
		}
		if cookie.MaxAge != want || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
			t.Errorf("cookie (se souvenir = %v) : %+v", remember, cookie)
		}
	}
	if code, body := call("GET", "/api/settings", "", false); code != 200 || strings.Contains(body, "jeton-tres-secret") {
		t.Fatal("réglages :", code, body)
	}
	card := `{"title":"Essai","urlLan":"http://192.0.2.1"}`
	if code, body := call("POST", "/api/cards", card, true); code != 200 {
		t.Fatal("carte :", code, body)
	}
	if code, body := call("PUT", "/api/monitors/1", `{"name":"Renommée","type":"tcp","target":"127.0.0.1:2"}`, true); code != 200 {
		t.Fatal("modification :", code, body)
	}
	if got, _ := st.Monitor(m.ID); got.Name != "Renommée" {
		t.Error("non modifiée")
	}
	call("POST", "/api/logout", `{}`, true)
	if code, _ := call("POST", "/api/cards", card, true); code != 401 {
		t.Error("toujours connecté après déconnexion")
	}
	for range 5 {
		call("POST", "/api/login", `{"username":"admin","password":"faux"}`, true)
	}
	if code, _ := call("POST", "/api/login", login, true); code != 429 {
		t.Error("pas de limite d'essais :", code)
	}
}

func TestImports(t *testing.T) {
	dir := t.TempDir()
	kuma, _ := openWritable(t, filepath.Join(dir, "kuma.db"))
	for _, q := range []string{
		`CREATE TABLE monitor(id INTEGER PRIMARY KEY, name TEXT, type TEXT, parent INTEGER, url TEXT, hostname TEXT, port INTEGER,
			docker_container TEXT, "interval" INTEGER, retry_interval INTEGER, maxretries INTEGER, timeout REAL, ignore_tls INTEGER,
			accepted_statuscodes_json TEXT, active INTEGER, weight INTEGER)`,
		`CREATE TABLE notification(id INTEGER PRIMARY KEY, name TEXT, config TEXT, active INTEGER, is_default INTEGER)`,
		`INSERT INTO monitor VALUES(1,'Groupe','group',NULL,NULL,NULL,NULL,NULL,60,60,0,48,0,NULL,1,1)`,
		`INSERT INTO monitor VALUES(2,'API','http',1,'https://api.example.com:8080',NULL,NULL,NULL,60,60,2,48,1,'["401"]',1,2)`,
		`INSERT INTO monitor VALUES(3,'Base','port',1,NULL,'192.0.2.10',3306,NULL,60,60,2,48,0,NULL,1,3)`,
		`INSERT INTO monitor VALUES(4,'Poussée','push',NULL,NULL,NULL,NULL,NULL,60,60,0,48,0,NULL,1,4)`,
		`INSERT INTO notification VALUES(1,'Statut','{"type":"webhook","webhookURL":"https://discord.com/api/webhooks/1/jeton"}',1,1)`,
		`INSERT INTO notification VALUES(2,'Tel','{"type":"telegram","telegramBotToken":"123456:jetonAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA","telegramChatID":"-100123"}',1,0)`,
	} {
		if _, err := kuma.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	kuma.Close()
	panel, _ := openWritable(t, filepath.Join(dir, "panel.db"))
	for _, q := range []string{
		`CREATE TABLE item_icon_group(id INTEGER PRIMARY KEY, title TEXT, sort INTEGER, deleted_at TEXT)`,
		`CREATE TABLE item_icon(id INTEGER PRIMARY KEY, title TEXT, description TEXT, icon_json TEXT, url TEXT, lan_url TEXT,
			sort INTEGER, item_icon_group_id INTEGER, deleted_at TEXT)`,
		`INSERT INTO item_icon_group VALUES(1,'Gestion',1,NULL)`,
		`INSERT INTO item_icon VALUES(1,'API','desc','{"src":"https://example.com/i.png"}','http://198.51.100.1','http://192.0.2.1',1,1,NULL)`,
	} {
		if _, err := panel.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	panel.Close()

	st := newStore(t)
	var out strings.Builder
	for range 2 {
		if err := ImportKuma(st, filepath.Join(dir, "kuma.db"), &out); err != nil {
			t.Fatal(err)
		}
		if err := ImportSunPanel(st, filepath.Join(dir, "panel.db"), &out); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Contains(out.String(), "jeton") {
		t.Fatal("webhook affiché")
	}
	ms, _ := st.Monitors()
	if len(ms) != 2 || ms[0].Group != "Groupe" || ms[0].Codes != "401" || !ms[0].IgnoreTLS || ms[1].Target != "192.0.2.10:3306" {
		t.Fatalf("sondes : %+v", ms)
	}
	cs, _ := st.Cards()
	if len(cs) != 1 || cs[0].URLLan != "http://192.0.2.1" || cs[0].URLTs != "http://198.51.100.1" || cs[0].MonitorID != ms[0].ID || cs[0].Icon == "" {
		t.Fatalf("cartes : %+v", cs)
	}
	if c, _ := st.Channels(); len(c) != 2 || c[0].Name != "Statut" || c[0].Type != "discord" || c[1].Type != "telegram" || st.Setting("alerts_enabled", "1") != "0" {
		t.Error("webhook non repris ou alertes non coupées")
	}
	if _, err := os.Stat(filepath.Join(dir, "kuma.db")); err != nil {
		t.Error(err)
	}
}

func TestSetupAndSettings(t *testing.T) {
	old := dockerSocket
	dockerSocket = filepath.Join(t.TempDir(), "absent.sock")
	defer func() { dockerSocket = old }()
	dir := t.TempDir()
	st := newStore(t)
	n := NewNotifier(st)
	app := &Server{st: st, notify: n, engine: NewEngine(st, n.Wake), metrics: NewMetrics(dir), dataDir: dir}
	if err := app.prepareSetup(); err != nil || len(app.setupCode) != 9 {
		t.Fatal(err, app.setupCode)
	}
	srv := httptest.NewServer(app.Handler())
	defer srv.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	call := func(method, path, body string) (int, string) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("X-Vigie", "1")
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	setup := func(code string) (int, string) {
		return call("POST", "/api/setup", `{"code":"`+code+`","username":"moi","password":"mot-de-passe-de-test","accept":true}`)
	}
	refused := `{"code":"` + app.setupCode + `","username":"moi","password":"mot-de-passe-de-test"}`
	if code, body := call("POST", "/api/setup", refused); code != 400 || st.HasUser() {
		t.Fatal("compte créé sans acceptation :", code, body)
	}
	for _, path := range []string{"/licence", "/conditions"} {
		if code, body := call("GET", path, ""); code != 200 || len(body) < 200 {
			t.Error(path, code)
		}
	}
	if code, _ := setup("AAAA-AAAA"); code != 403 || st.HasUser() {
		t.Fatal("mauvais code accepté :", code)
	}
	if code, body := setup(strings.ToLower(strings.ReplaceAll(app.setupCode, "-", ""))); code != 200 {
		t.Fatal(code, body)
	}
	if code, _ := setup(app.setupCode); code != 409 {
		t.Error("second compte possible :", code)
	}
	if err := st.CreateFirstUser("autre", "mot-de-passe-de-test"); err == nil {
		t.Error("second premier compte créé")
	}

	if code, body := call("PUT", "/api/settings", `{"title":"Maison","host":"nas","hero":false,"system":false,"hiddenGroups":["Jeux"],"hide":{"system":0,"names":["secret"],"hidden":true}}`); code != 200 {
		t.Fatal(code, body)
	}
	ui := st.UI()
	if ui.Title != "Maison" || ui.Host != "nas" || ui.Hero || ui.System || len(ui.HiddenGroups) != 1 {
		t.Fatalf("%+v", ui)
	}
	if code, _ := call("PUT", "/api/settings", `{"title":"`+strings.Repeat("x", 41)+`"}`); code != 400 {
		t.Error("titre trop long accepté")
	}
	call("PUT", "/api/settings", `{"title":""}`)
	if st.UI().Title != "Vigie" {
		t.Error("titre par défaut non rétabli")
	}

	now := time.Now().Unix()/60*60 - 60
	if err := st.AddContainers(0, now, []ServiceUsage{{Name: "web", Mem: 1}, {Name: "secret", Mem: 2}}); err != nil {
		t.Fatal(err)
	}
	if _, body := call("GET", "/api/system/history?range=1h", ""); !strings.Contains(body, `"web"`) || strings.Contains(body, "secret") {
		t.Error("conteneur masqué visible :", body)
	}
	if _, body := call("GET", "/api/settings", ""); !strings.Contains(body, `{"name":"secret","hidden":true,"running":false}`) {
		t.Error("choix des conteneurs :", body)
	}
	if _, body := call("GET", "/api/state", ""); !strings.Contains(body, `"docker":false`) {
		t.Error("Docker annoncé disponible :", body)
	}
	if code, body := call("GET", "/api/services", ""); code != 200 || !strings.Contains(body, `"services":[]`) {
		t.Error("services sans Docker :", code, body)
	}

	if code, _ := call("POST", "/api/settings/background", "<html><script>alert(1)</script>"); code != 400 {
		t.Error("fichier quelconque accepté")
	}
	if code, body := call("POST", "/api/settings/background", `<svg xmlns="http://www.w3.org/2000/svg"/>`); code != 200 {
		t.Fatal(code, body)
	}
	res, err := client.Get(srv.URL + "/api/background")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.Header.Get("Content-Type") != "image/svg+xml" || !strings.Contains(res.Header.Get("Content-Security-Policy"), "sandbox") {
		t.Error("en-têtes du fond :", res.Header)
	}
	if st.UI().Background == 0 {
		t.Error("fond non enregistré")
	}
	call("DELETE", "/api/settings/background", "")
	if res, _ := client.Get(srv.URL + "/api/background"); res.StatusCode != 404 || st.UI().Background != 0 {
		t.Error("fond non retiré")
	}
}

func TestCategories(t *testing.T) {
	st := newStore(t)
	card := Card{Title: "A", Group: "Maison", URLLan: "http://192.0.2.1"}
	if err := st.SaveCard(&card); err != nil {
		t.Fatal(err)
	}
	list := func() string {
		c, err := st.Categories()
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(c, ",")
	}
	for _, err := range []error{st.AddCategory("Jeux"), st.AddCategory(" Outils "), st.MoveCategory("Outils", -1)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := list(); got != "Maison,Outils,Jeux" {
		t.Error(got)
	}
	if st.AddCategory("Jeux") == nil || st.RenameCategory("Jeux", "Maison") == nil || st.DeleteCategory("Absente") == nil {
		t.Error("doublon ou catégorie absente acceptés")
	}
	st.setList("hidden_groups", []string{"Maison"})
	if err := st.RenameCategory("Maison", "Salon"); err != nil {
		t.Fatal(err)
	}
	cards, _ := st.Cards()
	if cards[0].Group != "Salon" || list() != "Salon,Outils,Jeux" || st.UI().HiddenGroups[0] != "Salon" {
		t.Error("renommage :", cards[0].Group, list())
	}
	if err := st.DeleteCategory("Salon"); err != nil {
		t.Fatal(err)
	}
	cards, _ = st.Cards()
	if cards[0].Group != "" || list() != "Outils,Jeux," || len(st.UI().HiddenGroups) != 0 {
		t.Errorf("suppression : %q %q", cards[0].Group, list())
	}
}

func TestChangePasswordAndSystems(t *testing.T) {
	st := newStore(t)
	if err := st.SetPassword("moi", "ancien-mot-de-passe"); err != nil {
		t.Fatal(err)
	}
	n := NewNotifier(st)
	app := &Server{st: st, notify: n, engine: NewEngine(st, n.Wake), metrics: NewMetrics(t.TempDir())}
	srv := httptest.NewServer(app.Handler())
	defer srv.Close()
	session := func(password string) (*http.Client, int) {
		jar, _ := cookiejar.New(nil)
		c := &http.Client{Jar: jar}
		req, _ := http.NewRequest("POST", srv.URL+"/api/login", strings.NewReader(`{"username":"moi","password":"`+password+`"}`))
		req.Header.Set("X-Vigie", "1")
		res, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return c, res.StatusCode
	}
	call := func(c *http.Client, method, path, body string) (int, string) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("X-Vigie", "1")
		res, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	mine, _ := session("ancien-mot-de-passe")
	other, _ := session("ancien-mot-de-passe")

	if code, _ := call(mine, "POST", "/api/password", `{"current":"faux","password":"nouveau-mot-de-passe"}`); code != 403 {
		t.Error("mot de passe actuel non vérifié :", code)
	}
	if code, _ := call(mine, "POST", "/api/password", `{"current":"ancien-mot-de-passe","password":"court"}`); code != 400 {
		t.Error("mot de passe trop court accepté :", code)
	}
	if code, body := call(mine, "POST", "/api/password", `{"current":"ancien-mot-de-passe","password":"nouveau-mot-de-passe"}`); code != 200 {
		t.Fatal(code, body)
	}
	if code, _ := call(mine, "GET", "/api/settings", ""); code != 200 {
		t.Error("session courante fermée :", code)
	}
	if code, _ := call(other, "GET", "/api/settings", ""); code != 401 {
		t.Error("autre session encore ouverte :", code)
	}
	if _, code := session("ancien-mot-de-passe"); code != 401 {
		t.Error("ancien mot de passe encore valable")
	}
	if _, code := session("nouveau-mot-de-passe"); code != 200 {
		t.Error("nouveau mot de passe refusé")
	}

	code, body := call(mine, "POST", "/api/systems", `{"name":"distant"}`)
	var created struct {
		ID    int64
		Token string
	}
	if code != 200 || json.Unmarshal([]byte(body), &created) != nil || len(created.Token) < 40 {
		t.Fatal(code, body)
	}
	report := Report{Sample: Sample{CPU: 500, RAM: 40, RAMTotal: 1000, Load: -3}, Info: HostInfo{OS: strings.Repeat("x", 500)}}
	client := srv.Client()
	if err := sendReport(context.Background(), client, srv.URL, "mauvais-jeton", report); err == nil {
		t.Error("jeton inconnu accepté")
	}
	if err := sendReport(context.Background(), client, srv.URL, created.Token, report); err != nil {
		t.Fatal(err)
	}
	systems, err := st.Systems(time.Now())
	if err != nil || len(systems) != 1 || !systems[0].Online || systems[0].Sample.CPU != 100 || systems[0].Sample.Load != 0 || len(systems[0].Info.OS) != 120 {
		t.Fatalf("%v %+v", err, systems)
	}
	if later, _ := st.Systems(time.Now().Add(2 * time.Minute)); later[0].Online {
		t.Error("système silencieux encore en ligne")
	}
	now := time.Now()
	var a agents
	if err := a.add(st, created.ID, Sample{CPU: 10}, nil, now.Add(-2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := a.add(st, created.ID, Sample{CPU: 30}, nil, now); err != nil {
		t.Fatal(err)
	}
	for _, r := range []Range{ranges["1h"], ranges["7j"]} {
		h, err := st.HostHistory(created.ID, r, now)
		if err != nil || len(h.T) != 1 || *h.V["cpu"][0] != 10 {
			t.Fatal("historique distant :", err, h.T)
		}
		if local, _ := st.HostHistory(0, r, now); len(local.T) != 0 {
			t.Error("mélangé avec la machine locale")
		}
	}
	if _, body := call(&http.Client{}, "GET", "/api/state", ""); strings.Contains(body, created.Token) || !strings.Contains(body, `"distant"`) {
		t.Error("état public :", body)
	}
	if code, _ := call(&http.Client{}, "POST", "/api/systems", `{"name":"x"}`); code != 401 {
		t.Error("ajout sans compte :", code)
	}
	if code, body := call(mine, "DELETE", fmt.Sprintf("/api/systems/%d", created.ID), ""); code != 200 {
		t.Fatal(code, body)
	}
	if err := sendReport(context.Background(), client, srv.URL, created.Token, report); err == nil {
		t.Error("jeton d'un système supprimé accepté")
	}
}

func TestPullAgent(t *testing.T) {
	st := newStore(t)
	token := ""
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agentHandler(token, func() Report { return Report{Sample: Sample{CPU: 42, RAMTotal: 10}, Info: HostInfo{OS: "Essai"}} }).ServeHTTP(w, r)
	}))
	defer agent.Close()
	for _, bad := range []string{"ftp://x", "http://u:p@x:1", "http://x:1/chemin", "x:8096"} {
		if _, _, err := st.AddSystem("x", bad); err == nil {
			t.Error("adresse acceptée :", bad)
		}
	}
	id, secret, err := st.AddSystem("vps", agent.URL+"/")
	if err != nil {
		t.Fatal(err)
	}
	n := NewNotifier(st)
	app := &Server{st: st, notify: n, engine: NewEngine(st, n.Wake), metrics: NewMetrics(t.TempDir())}
	var problems sync.Map
	token = "un-autre-jeton-assez-long"
	app.poll(context.Background(), agentClient(), &problems)
	if s, _ := st.Systems(time.Now()); s[0].Online || !s[0].Pull {
		t.Fatalf("jeton différent accepté : %+v", s[0])
	}
	token = secret
	app.poll(context.Background(), agentClient(), &problems)
	s, _ := st.Systems(time.Now())
	if s[0].ID != id || !s[0].Online || s[0].Sample.CPU != 42 || s[0].Info.OS != "Essai" {
		t.Fatalf("%+v", s[0])
	}
	if _, err := st.systemByToken(secret); err == nil {
		t.Error("envoi accepté avec le jeton d'un système interrogé")
	}
	view := httptest.NewRecorder()
	app.Handler().ServeHTTP(view, fromHome("/api/state"))
	if body := view.Body.String(); strings.Contains(body, secret) || strings.Contains(body, agent.URL) {
		t.Error("jeton ou adresse publiés")
	}
}

func TestAssetsAndBeats(t *testing.T) {
	st := newStore(t)
	m := addMonitor(t, st, "tcp", "127.0.0.1:1")
	now := time.Now()
	if b, _ := st.Beats(m.ID); len(b) != 0 {
		t.Fatal(b)
	}
	for i := range 45 {
		st.Record(m.ID, i%2 == 0, i, "", now.Add(time.Duration(i-50)*time.Second))
	}
	cached, _ := st.Beats(m.ID)
	st.beats = map[int64][]Beat{}
	fresh, _ := st.Beats(m.ID)
	if len(cached) != 40 || !slices.Equal(cached, fresh) {
		t.Fatal("mémoire et base différentes :", len(cached), len(fresh))
	}
	up, err := st.Uptimes(now.Add(-24*time.Hour), now.Add(-30*24*time.Hour))
	if err != nil || up[m.ID][0] == nil || *up[m.ID][0] != *st.Uptime(m.ID, now.Add(-24*time.Hour)) {
		t.Fatal(err, up)
	}

	n := NewNotifier(st)
	app := &Server{st: st, notify: n, engine: NewEngine(st, n.Wake), metrics: NewMetrics(t.TempDir())}
	get := func(path, ifNoneMatch string) *httptest.ResponseRecorder {
		req := fromHome(path)
		req.Header.Set("Accept-Encoding", "gzip")
		if ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		rec := httptest.NewRecorder()
		app.Handler().ServeHTTP(rec, req)
		return rec
	}
	for _, path := range []string{"/", "/app.js", "/style.css", "/api/state"} {
		res := get(path, "")
		if res.Code != 200 || res.Header().Get("Content-Encoding") != "gzip" {
			t.Fatal(path, res.Code, res.Header())
		}
		zr, err := gzip.NewReader(res.Body)
		if err != nil {
			t.Fatal(path, err)
		}
		if body, err := io.ReadAll(zr); err != nil || len(body) == 0 {
			t.Fatal(path, err)
		}
		if tag := res.Header().Get("ETag"); tag != "" && get(path, tag).Code != 304 {
			t.Error("pas de 304 pour", path)
		}
	}
	if get("/absent", "").Code != 404 || get("/../api.go", "").Code == 200 {
		t.Error("fichier inexistant servi")
	}
}

func TestAlarms(t *testing.T) {
	st := newStore(t)
	if _, err := st.AddChannel("t", "discord", map[string]string{"url": "https://discord.com/api/webhooks/1/x"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	temp, charge := 90.0, 60
	bad := Sample{Disk: 95, DiskTotal: 100, Temp: &temp, Battery: &charge, OnBattery: true}
	cool := 50.0
	good := Sample{Disk: 40, DiskTotal: 100, Temp: &cool, Battery: &charge}
	machine := func(s Sample, online bool, seen time.Time) []SystemView {
		return []SystemView{{ID: 1, Name: "nas", Online: online, LastSeen: seen.Unix(), Sample: &s}}
	}
	a := NewAlarms(st, func() {})
	a.started = now.Add(-time.Hour)
	count := func() (down, up int) {
		events, _ := st.Events(0, 100)
		for _, e := range events {
			if e.Status == "down" {
				down++
			} else {
				up++
			}
		}
		return
	}
	for i := range 20 {
		at := now.Add(time.Duration(i) * alarmEvery)
		a.Check(machine(bad, true, at), at)
	}
	if d, u := count(); d != 3 || u != 0 {
		t.Fatalf("batterie, disque et température : %d pannes, %d retours", d, u)
	}
	for range 3 {
		a.Check(machine(good, true, now.Add(10*time.Minute)), now.Add(10*time.Minute))
	}
	if d, u := count(); d != 3 || u != 3 {
		t.Fatalf("retours : %d %d", d, u)
	}
	a.Check(machine(good, false, now.Add(-10*time.Minute)), now)
	events, _ := st.Events(0, 1)
	if events[0].Type != "offline" || events[0].Notify != "pending" || eventAlert("h", events[0]).Subtitle != "Machine injoignable" {
		t.Fatalf("%+v", events[0])
	}
	off := false
	if err := st.SetRules(rulesPatch{Disk: &off, Temp: &off, Battery: &off, Offline: &off}); err != nil {
		t.Fatal(err)
	}
	before, _ := count()
	for i := range 20 {
		at := now.Add(time.Duration(i) * alarmEvery)
		a.Check(machine(bad, false, at.Add(-time.Hour)), at)
		a.Check(machine(bad, true, at), at)
	}
	if after, _ := count(); after != before {
		t.Error("alertes désactivées pourtant envoyées")
	}
	tooHigh := 500
	if st.SetRules(rulesPatch{DiskPct: &tooHigh}) == nil {
		t.Error("seuil absurde accepté")
	}
}

func TestCertificateAndPrivacy(t *testing.T) {
	site := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer site.Close()
	st := newStore(t)
	m := addMonitor(t, st, "http", site.URL)
	res := Probe(context.Background(), Monitor{Type: "http", Target: site.URL, Codes: "200", Timeout: 3, IgnoreTLS: true})
	if !res.OK || res.CertExpiry == 0 {
		t.Fatal(res)
	}
	if err := st.SetCertExpiry(m.ID, time.Now().Add(5*24*time.Hour-time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	a := NewAlarms(st, func() {})
	a.Check(nil, time.Now())
	a.Check(nil, time.Now())
	events, _ := st.Events(0, 10)
	if len(events) != 1 || events[0].Type != "cert" || !strings.Contains(events[0].Message, "expire dans 4 jour") {
		t.Fatalf("%+v", events)
	}
	st.SetCertExpiry(m.ID, time.Now().Add(90*24*time.Hour).Unix())
	a.Check(nil, time.Now())
	if events, _ = st.Events(0, 10); len(events) != 2 || events[0].Status != "up" {
		t.Fatalf("renouvellement : %+v", events)
	}

	n := NewNotifier(st)
	app := &Server{st: st, notify: n, engine: NewEngine(st, n.Wake), metrics: NewMetrics(t.TempDir())}
	get := func(path string) (int, string) {
		rec := httptest.NewRecorder()
		app.Handler().ServeHTTP(rec, fromHome(path))
		return rec.Code, rec.Body.String()
	}
	if code, body := get("/api/state"); code != 200 || !strings.Contains(body, `"monitors"`) {
		t.Fatal(code, body)
	}
	st.setFlag("private", true)
	if code, body := get("/api/state"); code != 200 || !strings.Contains(body, `"locked":true`) || strings.Contains(body, "monitors") || strings.Contains(body, site.URL) {
		t.Error("état visible sans compte :", code, body)
	}
	for _, path := range []string{"/api/events", "/api/services", "/api/monitors/1/history?range=1h", "/api/system/history?range=1h"} {
		if code, _ := get(path); code != 401 {
			t.Error(path, code)
		}
	}
	for _, path := range []string{"/", "/app.js", "/healthz"} {
		if code, _ := get(path); code != 200 {
			t.Error(path, code)
		}
	}
}

func TestRemoteContainers(t *testing.T) {
	st := newStore(t)
	id, token, err := st.AddSystem("vps", "")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "containers.json")
	now := time.Now()
	cpu := 2.0
	if err := writeSnapshot(path, []ServiceUsage{{Name: "web", Mem: 123, CPU: &cpu}}, nil, now); err != nil {
		t.Fatal(err)
	}
	written, ok := loadSnapshot(path, now)
	if !ok || len(written.Containers) != 1 || written.Containers[0].Name != "web" {
		t.Fatal(written)
	}
	if _, ok := loadSnapshot(path, now.Add(2*time.Minute)); ok {
		t.Error("relevé périmé accepté")
	}
	n := NewNotifier(st)
	app := &Server{st: st, notify: n, engine: NewEngine(st, n.Wake), metrics: NewMetrics(t.TempDir())}
	report := Report{Sample: Sample{RAMTotal: 1000}, Containers: written.Containers}
	for _, at := range []time.Time{now.Add(-2 * time.Minute), now} {
		if err := app.ingest(id, report, at); err != nil {
			t.Fatal(err)
		}
	}
	_ = token
	h, err := st.ContainerHistory(id, ranges["1h"], now)
	if err != nil || len(h.List) != 1 || h.List[0].Name != "web" {
		t.Fatal(err, h)
	}
	if local, _ := st.ContainerHistory(0, ranges["1h"], now); len(local.List) != 0 {
		t.Error("mélangé avec la machine locale")
	}
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, fromHome(fmt.Sprintf("/api/services?system=%d", id)))
	if !strings.Contains(rec.Body.String(), `"web"`) || !strings.Contains(rec.Body.String(), `"ramTotal":1000`) {
		t.Fatal(rec.Body.String())
	}
	st.db.Exec(`UPDATE systems SET docker=0 WHERE id=?`, id)
	if s, _ := st.Systems(now); s[0].Docker {
		t.Error("conteneurs affichés malgré l'interrupteur")
	}
}

func TestEnglish(t *testing.T) {
	verbs := regexp.MustCompile(`%[-0-9.]*[a-z%]`)
	for fr, en := range english {
		want := strings.ReplaceAll(strings.Join(verbs.FindAllString(fr, -1), " "), "%w", "%s")
		got := strings.ReplaceAll(strings.Join(verbs.FindAllString(en, -1), " "), "%w", "%s")
		if fr != usage && want != got {
			t.Errorf("paramètres différents : %q → %q", fr, en)
		}
	}
	st := newStore(t)
	n := NewNotifier(st)
	app := &Server{st: st, notify: n, engine: NewEngine(st, n.Wake), metrics: NewMetrics(t.TempDir())}
	call := func(lang, method, path, body string) string {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("X-Vigie", "1")
		req.Header.Set("X-Lang", lang)
		rec := httptest.NewRecorder()
		app.Handler().ServeHTTP(rec, req)
		return rec.Body.String()
	}
	if got := call("en", "POST", "/api/cards", `{}`); !strings.Contains(got, "sign in to make changes") {
		t.Error(got)
	}
	if got := call("fr", "POST", "/api/cards", `{}`); !strings.Contains(got, "connecte-toi") {
		t.Error(got)
	}
	if got := translate("en", errorf("%s : %w", "Canal", errorf("%w (%d %s)", errRejected, 404, "Unknown"))); got != "Canal: the service refused the message (404 Unknown)" {
		t.Error(got)
	}
	if !errors.Is(errorf("%w (%d)", errRejected, 550), errRejected) {
		t.Error("errors.Is cassé")
	}
	setLanguage("en")
	defer setLanguage("fr")
	alert := eventAlert("nas", Event{Name: "web", Type: "docker", Status: "up", Duration: 90000, TS: time.Now().Unix()})
	text := alert.Subtitle + " " + alert.text()
	for _, want := range []string{"Back online", "Reason : The container is running again", "Type : Docker container", "Outage duration : 1 d 1 h", "nas · "} {
		if !strings.Contains(text, want) {
			t.Errorf("sans %q : %s", want, text)
		}
	}
	if senderName("nas") != "nas status" {
		t.Error(senderName("nas"))
	}
	if r := Probe(context.Background(), Monitor{Type: "tcp", Target: "127.0.0.1:1", Timeout: 2}); r.Msg != "Connection refused" {
		t.Error(r.Msg)
	}
	if got := call("", "GET", "/lang.js", ""); got != `window.VIGIE_LANG="en";` {
		t.Error(got)
	}
	call("fr", "GET", "/api/state", "")
	if st.UI().Language != "en" || normalizeLanguage("") != "en" || normalizeLanguage("fr_FR.UTF-8") != "fr" {
		t.Error("anglais par défaut :", st.UI().Language)
	}
}

func TestPterodactyl(t *testing.T) {
	const key = "ptlc_cle-de-test"
	var down, stopped bool
	var mu sync.Mutex
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		off, halted := down, stopped
		mu.Unlock()
		if off {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+key {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/client":
			io.WriteString(w, `{"object":"list","data":[
				{"object":"server","attributes":{"identifier":"bbb","name":"Zeta","node":"n1","status":null,"limits":{"memory":0,"disk":0,"cpu":0}}},
				{"object":"server","attributes":{"identifier":"aaa","name":"alpha","node":"n1","status":null,"limits":{"memory":4096,"disk":10240,"cpu":200},
					"relationships":{"allocations":{"object":"list","data":[{"object":"allocation","attributes":{"ip":"10.0.0.5","ip_alias":"jeu.exemple","port":25565,"is_default":true}}]}}}},
				{"object":"server","attributes":{"identifier":"ccc","name":"susp","status":"suspended","is_suspended":true,"limits":{}}}
			],"meta":{"pagination":{"total":3}}}`)
		case "/api/client/servers/aaa/resources":
			if halted {
				io.WriteString(w, `{"object":"stats","attributes":{"current_state":"offline","resources":{}}}`)
				return
			}
			io.WriteString(w, `{"object":"stats","attributes":{"current_state":"running","resources":{"memory_bytes":1073741824,"cpu_absolute":55.5,"disk_bytes":2048,"uptime":90000}}}`)
		case "/api/client/servers/bbb/resources":
			w.WriteHeader(http.StatusConflict)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer panel.Close()
	var leaked int
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		leaked++
		mu.Unlock()
		http.Redirect(w, r, panel.URL+r.URL.Path, http.StatusFound)
	}))
	defer other.Close()

	st := newStore(t)
	if err := st.SetPassword("admin", "mot-de-passe"); err != nil {
		t.Fatal(err)
	}
	app := &Server{st: st, engine: NewEngine(st, func() {}), notify: NewNotifier(st), metrics: NewMetrics(t.TempDir()), dataDir: t.TempDir()}
	web := httptest.NewServer(app.Handler())
	defer web.Close()
	jar, _ := cookiejar.New(nil)
	user, anonymous := &http.Client{Jar: jar}, &http.Client{}
	call := func(client *http.Client, method, path, body string) (int, string) {
		req, _ := http.NewRequest(method, web.URL+path, strings.NewReader(body))
		req.Header.Set("X-Vigie", "1")
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(data)
	}
	call(user, "POST", "/api/login", `{"username":"admin","password":"mot-de-passe"}`)

	if code, _ := call(anonymous, "POST", "/api/panels", `{"url":"`+panel.URL+`","key":"`+key+`"}`); code != 401 {
		t.Fatal("écriture sans compte :", code)
	}
	for body, want := range map[string]string{
		`{"url":"` + panel.URL + `","key":"ptlc_fausse"}`: "refusé la clé",
		`{"url":"` + panel.URL + `","key":"ptla_x"}`:      "Application",
		`{"url":"` + panel.URL + `"}`:                     "saisis la clé",
		`{"url":"ftp://panel","key":"x"}`:                 "illisible",
		`{"name":"sans adresse"}`:                         "illisible",
	} {
		if code, answer := call(user, "POST", "/api/panels", body); code != 400 || !strings.Contains(answer, want) {
			t.Error(body, code, answer)
		}
	}
	if list, _ := st.Panels(); len(list) != 0 {
		t.Fatal("clé refusée mais enregistrée")
	}
	code, answer := call(user, "POST", "/api/panels", `{"name":"Jeux","url":"`+panel.URL+`/api/client","key":"`+key+`"}`)
	if code != 200 || strings.Contains(answer, key) || !strings.Contains(answer, `"name":"Zeta"`) {
		t.Fatal(code, answer)
	}
	if code, answer := call(user, "PUT", "/api/panels/1", `{"url":"`+other.URL+`"}`); code != 400 || leaked != 0 {
		t.Error("la clé doit être redemandée pour une autre adresse :", code, answer, leaked)
	}
	if code, answer := call(user, "PUT", "/api/panels/1", `{"url":"`+other.URL+`","key":"`+key+`"}`); code != 400 || !strings.Contains(answer, "redirige") {
		t.Error("redirection suivie :", code, answer)
	}
	if code, _ := call(user, "POST", "/api/panels", `{"url":"`+panel.URL+`","key":"`+key+`"}`); code != 200 {
		t.Error("second panel refusé :", code)
	}

	var state struct {
		Games *struct {
			Panels []struct {
				Name, Error string
				Servers     []gameServer
			}
		}
	}
	read := func(client *http.Client) {
		state.Games = nil
		_, answer := call(client, "GET", "/api/state", "")
		if strings.Contains(answer, key) {
			t.Fatal("clé affichée")
		}
		if err := json.Unmarshal([]byte(answer), &state); err != nil {
			t.Fatal(err)
		}
	}
	read(user)
	if len(state.Games.Panels) != 2 || state.Games.Panels[0].Name != "Jeux" || state.Games.Panels[1].Name != "Pterodactyl" {
		t.Fatalf("%+v", state.Games)
	}
	g := state.Games.Panels[0].Servers
	if len(g) != 3 || g[0].Name != "alpha" || g[0].State != "running" || g[0].CPU != 55.5 || g[0].Memory != 1<<30 ||
		g[0].MemoryLimit != 4<<30 || g[0].Uptime != 90 || g[0].Address != "jeu.exemple:25565" || g[0].Link != panel.URL+"/server/aaa" ||
		g[1].State != "suspended" || g[2].State != "unknown" || g[2].Measured {
		t.Fatalf("%+v", g)
	}
	read(anonymous)
	if first := state.Games.Panels[0].Servers[0]; first.Address != "" || first.Link != "" {
		t.Error("adresse visible sans compte")
	}

	if _, err := st.AddChannel("t", "discord", map[string]string{"url": "https://discord.com/api/webhooks/1/x"}); err != nil {
		t.Fatal(err)
	}
	call(user, "DELETE", "/api/panels/2", "")
	watch := app.newGameWatch()
	events := func() (list []Event) {
		list, _ = st.Events(0, 10)
		return
	}
	halt := func(v bool) {
		mu.Lock()
		stopped = v
		mu.Unlock()
		app.refreshGames(t.Context(), watch)
	}
	halt(false)
	halt(true)
	if len(events()) != 0 {
		t.Fatal("alerte dès le premier relevé arrêté")
	}
	halt(true)
	halt(true)
	if got := events(); len(got) != 1 || got[0].Type != "game" || got[0].Name != "alpha" || got[0].Status != "down" || got[0].Notify != "pending" {
		t.Fatalf("%+v", got)
	}
	halt(false)
	if got := events(); len(got) != 2 || got[0].Status != "up" || eventAlert("h", got[0]).Subtitle != "Serveur de jeu relancé" {
		t.Fatalf("%+v", got)
	}

	mu.Lock()
	down = true
	mu.Unlock()
	app.refreshGames(t.Context(), watch)
	read(anonymous)
	if p := state.Games.Panels[0]; p.Servers[0].State != "unknown" || p.Servers[0].Memory != 0 || p.Error != "Le panel Pterodactyl ne répond pas" {
		t.Errorf("%+v", p)
	}
	if len(events()) != 2 {
		t.Error("panel injoignable pris pour un arrêt")
	}
	call(user, "PUT", "/api/settings", `{"gamesHome":false}`)
	read(anonymous)
	if state.Games != nil {
		t.Error("section masquée mais envoyée")
	}
	if code, _ := call(user, "DELETE", "/api/panels/1", ""); code != 200 {
		t.Error(code)
	}
	if list, _ := st.Panels(); len(list) != 0 {
		t.Error("clé conservée après suppression")
	}
}

func TestRoutes(t *testing.T) {
	st := newStore(t)
	add := func(name string) int64 {
		id, err := st.AddChannel(name, "discord", map[string]string{"url": "https://discord.com/api/webhooks/1/" + name})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	general, vps := add("general"), add("vps")
	no := false
	if err := st.UpdateChannel(vps, nil, nil, &no); err != nil {
		t.Fatal(err)
	}
	plain, special := addMonitor(t, st, "tcp", "127.0.0.1:1"), addMonitor(t, st, "tcp", "127.0.0.1:2")
	if err := st.SetRoute("mon:"+strconv.FormatInt(special.ID, 10), []int64{vps, 999}); err != nil {
		t.Fatal(err)
	}
	if st.SetRoute("mon:1; DROP TABLE routes", []int64{vps}) == nil {
		t.Error("source absurde acceptée")
	}
	sentTo := func() []int64 {
		var event int64
		st.db.QueryRow(`SELECT MAX(id) FROM events`).Scan(&event)
		rows, err := st.db.Query(`SELECT channel_id FROM deliveries WHERE event_id=? ORDER BY channel_id`, event)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []int64
		for rows.Next() {
			var id int64
			rows.Scan(&id)
			out = append(out, id)
		}
		return out
	}
	fall := func(m Monitor) {
		for range 3 {
			st.Record(m.ID, false, 1, "non", time.Now())
		}
	}
	fall(plain)
	if got := sentTo(); !slices.Equal(got, []int64{general}) {
		t.Errorf("sonde sans choix : %v", got)
	}
	fall(special)
	if got := sentTo(); !slices.Equal(got, []int64{vps}) {
		t.Errorf("sonde dirigée : %v", got)
	}
	a := NewAlarms(st, func() {})
	a.started = time.Now().Add(-time.Hour)
	if err := st.SetRoute("sys:7", []int64{general, vps}); err != nil {
		t.Fatal(err)
	}
	a.Check([]SystemView{{ID: 7, Name: "nas", LastSeen: time.Now().Add(-time.Hour).Unix()}}, time.Now())
	if got := sentTo(); !slices.Equal(got, []int64{general, vps}) {
		t.Errorf("machine dirigée : %v", got)
	}
	if err := st.DeleteChannel(vps); err != nil {
		t.Fatal(err)
	}
	routes, _ := st.Routes()
	if len(routes) != 1 || !slices.Equal(routes["sys:7"], []int64{general}) {
		t.Errorf("%v", routes)
	}
}

func TestOutsiders(t *testing.T) {
	st := newStore(t)
	if err := st.SetPassword("admin", "mot-de-passe"); err != nil {
		t.Fatal(err)
	}
	addMonitor(t, st, "http", "https://exemple.fr/chemin-secret?jeton=abc")
	app := &Server{st: st, engine: NewEngine(st, func() {}), notify: NewNotifier(st), metrics: NewMetrics(t.TempDir()), dataDir: t.TempDir()}
	h := app.Handler()
	call := func(host, remote, forwarded, path string) (int, string) {
		req := httptest.NewRequest("GET", path, nil)
		req.Host, req.RemoteAddr = host, remote
		if forwarded != "" {
			req.Header.Set("X-Forwarded-For", forwarded)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}
	for _, c := range []struct {
		host, remote, forwarded string
		open                    bool
	}{
		{"192.168.1.10:8095", "192.168.1.20:5000", "", true},
		{"100.101.102.103:8095", "100.64.0.9:5000", "", true},
		{"nas:8095", "10.0.0.2:5000", "", true},
		{"nas.tail0000.ts.net", "[fd7a:115c:a1e0::1]:5000", "", true},
		{"192.168.1.10:8095", "203.0.113.7:5000", "", false},
		{"203.0.113.1:8095", "192.168.1.20:5000", "", false},
		{"[2001:db8::1]:8095", "172.18.0.1:5000", "", false},
		{"pirate.exemple.com", "192.168.1.20:5000", "", false},
		{"nas:8095", "172.18.0.1:5000", "203.0.113.7", false},
		{"nas:8095", "172.18.0.1:5000", "192.168.1.5, 203.0.113.7", false},
	} {
		_, state := call(c.host, c.remote, c.forwarded, "/api/state")
		if open := !strings.Contains(state, `"locked":true`); open != c.open {
			t.Errorf("%+v : %s", c, state)
		}
		if code, _ := call(c.host, c.remote, c.forwarded, "/api/events"); (code == 200) != c.open {
			t.Error("journal :", c, code)
		}
		if strings.Contains(state, "chemin-secret") || strings.Contains(state, "jeton=abc") {
			t.Error("adresse complète montrée sans compte :", c)
		}
	}
	t.Setenv("VIGIE_HOSTS", "vigie.exemple.com")
	if _, state := call("vigie.exemple.com", "203.0.113.7:5000", "", "/api/state"); strings.Contains(state, `"locked":true`) {
		t.Error("nom autorisé refusé")
	}

	var l limiter
	now := time.Now()
	for i := range maxFailures + 3 {
		if ok := l.attempt(fmt.Sprintf("2001:db8:1:2::%d", i+1), now); ok != (i < maxFailures) {
			t.Fatal("un même bloc IPv6 doit partager sa limite", i)
		}
	}
	allowed := 0
	for i := range 200 {
		if l.attempt(fmt.Sprintf("198.51.100.%d", i), now) {
			allowed++
		}
	}
	if allowed != maxPublicAttempts-maxFailures {
		t.Error("essais venus d'internet :", allowed)
	}
	if !l.attempt("192.168.1.20", now) {
		t.Error("le réseau local ne doit pas être bloqué par internet")
	}

	for url, ok := range map[string]bool{
		"https://panel.exemple.com": true, "http://192.168.1.4": true, "http://panel:8080": true,
		"http://panel.exemple.com": false, "http://203.0.113.5": false,
	} {
		if clearTextAllowed(url) != ok {
			t.Error(url)
		}
	}
}

func rawColumn(t *testing.T, st *Store, query string) string {
	t.Helper()
	var v string
	if err := st.db.QueryRow(query).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func reopen(t *testing.T, st *Store, dir, key string) *Store {
	t.Helper()
	st.Close()
	t.Setenv("VIGIE_KEY", key)
	next, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	return next
}

func TestSecretsEncrypted(t *testing.T) {
	t.Setenv("VIGIE_KEY", "")
	dir := t.TempDir()
	st, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { st.Close() }()
	hook := "https://discord.com/api/webhooks/123/SECRET-DU-WEBHOOK"
	if _, err := st.AddChannel("Discord", "discord", map[string]string{"url": hook}); err != nil {
		t.Fatal(err)
	}
	if err := st.savePanel(&panel{Name: "Jeux", URL: "https://panel.exemple.com", Key: "ptlc_SECRET-DU-PANEL"}); err != nil {
		t.Fatal(err)
	}
	_, token, err := st.AddSystem("vps", "http://100.64.0.2:8096")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`INSERT INTO channels(name,type,config) VALUES('Ancien','webhook','{"url":"https://exemple.com/ANCIEN-EN-CLAIR"}')`); err != nil {
		t.Fatal(err)
	}
	check := func(label string) {
		t.Helper()
		for _, q := range []string{`SELECT config FROM channels WHERE id=1`, `SELECT config FROM channels WHERE id=2`, `SELECT key FROM panels`, `SELECT secret FROM systems`} {
			if v := rawColumn(t, st, q); !strings.HasPrefix(v, sealedPrefix) {
				t.Errorf("%s : en clair après %s", q, label)
			}
		}
		channels, err := st.Channels()
		if err != nil || len(channels) != 2 || channels[0].Config["url"] != hook || channels[1].Config["url"] != "https://exemple.com/ANCIEN-EN-CLAIR" {
			t.Fatal(label, err, channels)
		}
		panels, err := st.Panels()
		if err != nil || len(panels) != 1 || panels[0].Key != "ptlc_SECRET-DU-PANEL" {
			t.Fatal(label, err)
		}
		targets, err := st.agentTargets()
		if err != nil || len(targets) != 1 || targets[0].secret != token {
			t.Fatal(label, err)
		}
	}
	st = reopen(t, st, dir, "")
	check("réouverture")
	for _, name := range []string{"vigie.db", "vigie.db-wal"} {
		data, _ := os.ReadFile(filepath.Join(dir, name))
		for _, secret := range []string{"SECRET-DU-WEBHOOK", "ANCIEN-EN-CLAIR", "SECRET-DU-PANEL", token} {
			if strings.Contains(string(data), secret) {
				t.Errorf("%s contient %s", name, secret)
			}
		}
	}
	st = reopen(t, st, dir, "une-cle-de-test-assez-longue")
	check("changement de clé")
	if _, err := os.Stat(filepath.Join(dir, keyFile)); !os.IsNotExist(err) {
		t.Error("ancienne clé conservée")
	}
	sealed := rawColumn(t, st, `SELECT config FROM channels WHERE id=1`)
	st = reopen(t, st, dir, "une-autre-cle-de-test-assez-longue")
	channels, err := st.Channels()
	if err != nil || len(channels) != 2 || !channels[0].Broken || len(channels[0].Config) != 0 {
		t.Fatal("mauvaise clé :", err, channels)
	}
	if err := NewNotifier(st).send(context.Background(), channels[0], testAlert("h", "t")); !errors.Is(err, errRejected) {
		t.Error("envoi avec un secret illisible :", err)
	}
	if rawColumn(t, st, `SELECT config FROM channels WHERE id=1`) != sealed {
		t.Error("secret illisible écrasé")
	}
	st = reopen(t, st, dir, "une-cle-de-test-assez-longue")
	check("retour à la bonne clé")
	t.Setenv("VIGIE_KEY", "courte")
	if _, err := openVault(dir); err == nil {
		t.Error("clé trop courte acceptée")
	}
}

func TestHTTPS(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	pair, own, err := tlsCertificate(dir, now)
	if err != nil || !own {
		t.Fatal(err, own)
	}
	again, _, err := tlsCertificate(dir, now)
	if err != nil || fingerprint(again) != fingerprint(pair) {
		t.Fatal("certificat non conservé", err)
	}
	renewed, _, err := tlsCertificate(dir, now.Add(certLife-time.Hour))
	if err != nil || fingerprint(renewed) == fingerprint(pair) {
		t.Fatal("certificat non renouvelé", err)
	}
	st := newStore(t)
	if err := st.SetPassword("admin", "mot-de-passe"); err != nil {
		t.Fatal(err)
	}
	n := NewNotifier(st)
	app := &Server{st: st, notify: n, engine: NewEngine(st, n.Wake), metrics: NewMetrics(t.TempDir())}
	srv := httptest.NewUnstartedServer(app.Handler())
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{pair}}
	srv.StartTLS()
	defer srv.Close()
	roots := x509.NewCertPool()
	roots.AddCert(pair.Leaf)
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}}
	req, _ := http.NewRequest("POST", srv.URL+"/api/login", strings.NewReader(`{"username":"admin","password":"mot-de-passe"}`))
	req.Header.Set("X-Vigie", "1")
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	cookies := res.Cookies()
	if res.StatusCode != 200 || len(cookies) != 1 || cookies[0].Name != cookieName+"_tls" || !cookies[0].Secure || !cookies[0].HttpOnly {
		t.Fatal(res.StatusCode, cookies)
	}
	req, _ = http.NewRequest("GET", srv.URL+"/api/settings", nil)
	req.AddCookie(cookies[0])
	res, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Error("session HTTPS refusée :", res.StatusCode)
	}
}

func TestDockerSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "containers.json")
	dockerSnapshot = path
	defer func() { dockerSnapshot = "" }()
	ctx := context.Background()
	if dockerAvailable() {
		t.Error("relevé absent accepté")
	}
	states := []containerState{
		{Name: "web", Running: true, Status: "running"},
		{Name: "arret", Status: "exited"},
		{Name: "malade", Running: true, Status: "running", Health: "unhealthy"},
		{Name: "demarre", Running: true, Status: "running", Health: "starting"},
	}
	if err := writeSnapshot(path, []ServiceUsage{{Name: "web", Mem: 42}}, states, time.Now()); err != nil {
		t.Fatal(err)
	}
	if !dockerAvailable() {
		t.Fatal("relevé ignoré")
	}
	if r := probeDocker(ctx, "web"); !r.OK {
		t.Error(r.Msg)
	}
	for _, name := range []string{"arret", "malade"} {
		if r := probeDocker(ctx, name); r.OK || r.Skip {
			t.Error(name, r)
		}
	}
	if r := probeDocker(ctx, "demarre"); !r.Skip {
		t.Error("démarrage non ignoré")
	}
	seen := time.Now()
	for range 2 {
		if r := probeSnapshot(path, "absent", seen); r.OK || !r.Skip {
			t.Error("absent d'un seul relevé :", r)
		}
	}
	if err := writeSnapshot(path, []ServiceUsage{{Name: "web", Mem: 42}}, states, seen.Add(10*time.Second)); err != nil {
		t.Fatal(err)
	}
	if r := probeSnapshot(path, "absent", seen.Add(10*time.Second)); r.OK || r.Skip {
		t.Error("absent de deux relevés :", r)
	}
	var u Usage
	if list, err := u.Get(ctx); err != nil || len(list) != 1 || list[0].Mem != 42 {
		t.Fatal(err, list)
	}
	app := &Server{st: newStore(t)}
	if choices := app.containers(ctx); len(choices) != 4 {
		t.Error(choices)
	}
	later := time.Now().Add(2 * time.Minute)
	if r := probeSnapshot(path, "web", later); r.OK || r.Skip {
		t.Error("relevé périmé :", r)
	}
	if r := probeSnapshot(filepath.Join(t.TempDir(), "absent.json"), "web", startedAt); !r.Skip {
		t.Error("démarrage sans relevé non toléré")
	}
}

func TestHostInfo(t *testing.T) {
	old := procDir
	procDir = t.TempDir()
	defer func() { procDir = old }()
	for cpuinfo, want := range map[string]HostInfo{
		"processor\t: 0\nmodel name\t: Intel N100\nmodel\t\t: 190\nprocessor\t: 1\nmodel name\t: Intel N100\n":  {CPU: "Intel N100", Cores: 2},
		"processor\t: 0\nprocessor\t: 1\nprocessor\t: 2\nprocessor\t: 3\n\nModel\t\t: Raspberry Pi 4 Model B\n": {CPU: "Raspberry Pi 4 Model B", Cores: 4},
	} {
		if err := os.WriteFile(filepath.Join(procDir, "cpuinfo"), []byte(cpuinfo), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := readHostInfo(); got.CPU != want.CPU || got.Cores != want.Cores {
			t.Error(got, want)
		}
	}
}

func TestMessageStyle(t *testing.T) {
	a := sampleAlert("atlas", "down")
	plain, _ := json.Marshal(discordMessage(a))
	for _, want := range []string{`"username":"Statut atlas"`, `# Mon service`, `### Hors ligne`, `> **Raison** : Réponse HTTP 502`, `-# atlas · `, `"allowed_mentions":{"parse":[]}`} {
		if !strings.Contains(string(plain), strings.ReplaceAll(want, ">", `\u003e`)) {
			t.Error("message par défaut sans", want, string(plain))
		}
	}
	if strings.Contains(string(plain), "accent_color") || strings.Contains(string(plain), "avatar_url") {
		t.Error("message par défaut modifié :", string(plain))
	}

	st := newStore(t)
	id, err := st.AddChannel("Discord", "discord", map[string]string{"url": "https://discord.com/api/webhooks/1/x"})
	if err != nil {
		t.Fatal(err)
	}
	style := messageStyle{Sender: "Alerte {host}", Avatar: "https://exemple.com/a.png",
		Down: stateStyle{Title: "{name} est tombé", Subtitle: "{type}", Extra: "Cause : {reason}", Footer: "{address}",
			Color: "#ff0000", Mention: "role", MentionID: "123456789012345678", HideReason: true, HideType: true, HideAddress: true}}
	if err := st.SetChannelStyle(id, style); err != nil {
		t.Fatal(err)
	}
	saved, err := st.Channel(id)
	if err != nil || saved.Style == nil || *saved.Style != style {
		t.Fatal(err, saved.Style)
	}
	a.Style = saved.Style
	payload := discordMessage(a)
	data, _ := json.Marshal(payload)
	for _, want := range []string{`"username":"Alerte atlas"`, `"avatar_url":"https://exemple.com/a.png"`, `# Mon service est tombé`, `### HTTP`, `Cause : Réponse HTTP 502`, `-# https://exemple.com`, `"accent_color":16711680`, `"roles":["123456789012345678"]`, `"parse":[]`} {
		if !strings.Contains(string(data), want) {
			t.Error("style sans", want, string(data))
		}
	}
	if strings.Contains(string(data), "**Raison**") {
		t.Error("ligne masquée présente :", string(data))
	}
	up := sampleAlert("atlas", "up")
	up.Style = saved.Style
	if data, _ := json.Marshal(discordMessage(up)); strings.Contains(string(data), "accent_color") || !strings.Contains(string(data), "De retour en ligne") {
		t.Error("le retour a pris le style de la panne :", string(data))
	}

	for _, bad := range []messageStyle{
		{Sender: "Discord"}, {Avatar: "http://exemple.com/a.png"}, {Down: stateStyle{Color: "rouge"}},
		{Up: stateStyle{Mention: "role", MentionID: "abc"}}, {Up: stateStyle{Mention: "tous"}}, {Down: stateStyle{Extra: strings.Repeat("a", 1001)}},
	} {
		if err := st.SetChannelStyle(id, bad); err == nil {
			t.Error("style accepté :", bad)
		}
	}
	if err := st.SetChannelStyle(id, messageStyle{}); err != nil {
		t.Fatal(err)
	}
	if saved, _ := st.Channel(id); saved.Style != nil {
		t.Error("style non effacé")
	}
	other, err := st.AddChannel("Web", "webhook", map[string]string{"url": "https://exemple.com/x"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetChannelStyle(other, style); err == nil {
		t.Error("style accepté hors Discord")
	}
}

func TestUpdates(t *testing.T) {
	for _, c := range []struct {
		candidate, current string
		want               bool
	}{{"1.1.0", "1.0.9", true}, {"v2.0.0", "1.9.9", true}, {"1.10.0", "1.9.0", true}, {"1.1.0", "1.1.0", false}, {"1.0.0", "1.1.0", false}, {"1.2", "1.0.0", false}, {"", "1.0.0", false}} {
		if got := newer(c.candidate, c.current); got != c.want {
			t.Error(c.candidate, c.current, got)
		}
	}
	if _, ok := parseVersion(version); !ok {
		t.Fatal("VERSION illisible : ", version)
	}
	answer := `{"tag_name":"v999.0.0"}`
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, answer) }))
	defer github.Close()
	old := releaseAPI
	releaseAPI = github.URL
	defer func() { releaseAPI = old }()
	st := newStore(t)
	if _, err := st.AddChannel("Web", "webhook", map[string]string{"url": "http://127.0.0.1:9/x"}); err != nil {
		t.Fatal(err)
	}
	n := NewNotifier(st)
	app := &Server{st: st, notify: n, engine: NewEngine(st, n.Wake), metrics: NewMetrics(t.TempDir())}
	for range 2 {
		if err := app.checkUpdate(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	events, err := st.Events(0, 10)
	if err != nil || len(events) != 1 || events[0].Type != "update" || events[0].Status != "info" || !strings.Contains(events[0].Message, "999.0.0") {
		t.Fatal("une seule annonce attendue :", err, events)
	}
	if a := eventAlert("h", events[0]); a.Subtitle != "Mise à jour disponible" {
		t.Error(a.Subtitle)
	}

	box := t.TempDir()
	t.Setenv("VIGIE_UPDATE_DIR", box)
	if v := app.updateView(); !v.Available || v.Updater || v.State != "" {
		t.Fatalf("%+v", v)
	}
	if err := app.requestUpdate(); err == nil {
		t.Error("mise à jour demandée sans service")
	}
	if err := os.WriteFile(filepath.Join(box, "alive"), []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := app.requestUpdate(); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(box, "request")); err != nil || string(data) != "999.0.0\n" {
		t.Fatal(err, string(data))
	}
	if v := app.updateView(); v.State != "running" || app.requestUpdate() == nil {
		t.Errorf("%+v", v)
	}
	os.Remove(filepath.Join(box, "request"))
	os.WriteFile(filepath.Join(box, "status"), []byte("failed 999.0.0\n"), 0o644)
	os.WriteFile(filepath.Join(box, "log"), []byte("erreur de compilation"), 0o644)
	if v := app.updateView(); v.State != "failed" || v.Log != "erreur de compilation" {
		t.Errorf("%+v", v)
	}

	w := httptest.NewRecorder()
	app.Handler().ServeHTTP(w, fromHome("/api/state"))
	if strings.Contains(w.Body.String(), "999.0.0") {
		t.Error("version visible sans compte :", w.Body.String())
	}
	w = httptest.NewRecorder()
	app.Handler().ServeHTTP(w, fromHome("/api/events"))
	if strings.Contains(w.Body.String(), "999.0.0") {
		t.Error("annonce visible sans compte :", w.Body.String())
	}

	request := filepath.Join(box, "request")
	if err := app.autoUpdate(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(request); err == nil {
		t.Error("installation automatique sans l'avoir demandée")
	}
	if err := st.SetSetting("update_auto", "1"); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(box, "status"))
	for attempt := range maxAutoTries + 2 {
		os.Remove(request)
		if err := app.checkUpdate(context.Background()); err != nil {
			t.Fatal(err)
		}
		_, err := os.Stat(request)
		if asked := err == nil; asked != (attempt < maxAutoTries) {
			t.Error("essai", attempt+1, ":", asked)
		}
	}
	os.Remove(request)

	if err := st.SetSetting("update_check", "0"); err != nil {
		t.Fatal(err)
	}
	if app.updateView().Available {
		t.Error("mise à jour proposée alors que la recherche est coupée")
	}
	answer = `{"tag_name":"; rm -rf /"}`
	if err := app.checkUpdate(context.Background()); err == nil {
		t.Error("étiquette invalide acceptée")
	}
}

func TestServerNames(t *testing.T) {
	const uuid = "11111111-2222-3333-4444-555555555555"
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/client" {
			io.WriteString(w, `{"object":"list","data":[{"attributes":{"identifier":"11111111","uuid":"`+uuid+`","name":"Serveur-A"}}]}`)
			return
		}
		io.WriteString(w, `{"attributes":{"current_state":"running","resources":{}}}`)
	}))
	defer fake.Close()
	games, err := fetchGames(context.Background(), fake.URL, "ptlc_essai", false)
	if err != nil || len(games) != 1 || games[0].UUID != uuid {
		t.Fatal(err, games)
	}

	st := newStore(t)
	p := panel{Name: "Jeux", URL: fake.URL, Key: "ptlc_essai"}
	if err := st.savePanel(&p); err != nil {
		t.Fatal(err)
	}
	id, _, err := st.AddSystem("vps", "")
	if err != nil {
		t.Fatal(err)
	}
	n := NewNotifier(st)
	app := &Server{st: st, notify: n, engine: NewEngine(st, n.Wake), metrics: NewMetrics(t.TempDir())}
	app.games.set(p.ID, games)
	report := Report{Sample: Sample{RAMTotal: 1000}, Containers: []ServiceUsage{{Name: uuid, Mem: 10, Label: "faux"}, {Name: "base-exemple", Mem: 5, Label: "faux"}}}
	for _, at := range []time.Time{time.Now().Add(-2 * time.Minute), time.Now()} {
		if err := app.ingest(id, report, at); err != nil {
			t.Fatal(err)
		}
	}
	get := func(path string) string {
		w := httptest.NewRecorder()
		app.Handler().ServeHTTP(w, fromHome(path))
		return w.Body.String()
	}
	number := strconv.FormatInt(id, 10)
	for _, path := range []string{"/api/services?system=" + number, "/api/system/history?range=1h&system=" + number} {
		body := get(path)
		if !strings.Contains(body, `"label":"Serveur-A"`) || !strings.Contains(body, uuid) || strings.Contains(body, "faux") {
			t.Error(path, body)
		}
	}
	if body := get("/api/state"); strings.Contains(body, uuid) {
		t.Error("identifiant complet visible sans compte :", body)
	}
	if err := st.SetSetting("ptero_home", "0"); err != nil {
		t.Fatal(err)
	}
	if body := get("/api/services?system=" + number); strings.Contains(body, "Serveur-A") {
		t.Error("nom visible sans compte alors que l'accueil le masque :", body)
	}
	if app.serverNames("admin")[uuid] != "Serveur-A" {
		t.Error("nom absent pour le compte connecté")
	}
}

func TestAliasesAndMute(t *testing.T) {
	const uuid = "66666666-7777-8888-9999-000000000000"
	st := newStore(t)
	for _, bad := range [][2]string{{"../x", "a"}, {"web", strings.Repeat("a", 61)}, {"web", "a\nb"}} {
		if err := st.setAlias(bad[0], bad[1]); err == nil {
			t.Error("alias accepté :", bad)
		}
	}
	if err := st.setAlias(uuid, "  Serveur B  "); err != nil {
		t.Fatal(err)
	}
	id, _, err := st.AddSystem("vps", "")
	if err != nil {
		t.Fatal(err)
	}
	n := NewNotifier(st)
	app := &Server{st: st, notify: n, engine: NewEngine(st, n.Wake), metrics: NewMetrics(t.TempDir())}
	report := Report{Sample: Sample{RAMTotal: 1000}, Containers: []ServiceUsage{{Name: uuid, Mem: 10}}}
	if err := app.ingest(id, report, time.Now()); err != nil {
		t.Fatal(err)
	}
	services := func() string {
		w := httptest.NewRecorder()
		app.Handler().ServeHTTP(w, fromHome("/api/services?system="+strconv.FormatInt(id, 10)))
		return w.Body.String()
	}
	if body := services(); !strings.Contains(body, `"label":"Serveur B"`) {
		t.Error(body)
	}
	if err := st.setAlias(uuid, ""); err != nil {
		t.Fatal(err)
	}
	if body := services(); strings.Contains(body, "label") {
		t.Error("alias non retiré :", body)
	}

	if _, err := st.AddChannel("Web", "webhook", map[string]string{"url": "http://127.0.0.1:9/x"}); err != nil {
		t.Fatal(err)
	}
	m := addMonitor(t, st, "tcp", "127.0.0.1:9")
	m.Retries = 0
	if err := st.SaveMonitor(&m); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	record := func(ok bool, at time.Time) string {
		if _, err := st.Record(m.ID, ok, 1, "x", at); err != nil {
			t.Fatal(err)
		}
		events, err := st.Events(m.ID, 1)
		if err != nil || len(events) != 1 {
			t.Fatal(err, events)
		}
		return events[0].Notify
	}
	if _, err := st.Record(m.ID, true, 1, "x", now); err != nil {
		t.Fatal(err)
	}
	if err := st.mute(60, now); err != nil {
		t.Fatal(err)
	}
	if st.mutedUntil(now.Unix()) == 0 {
		t.Error("pause non prise en compte")
	}
	if got := record(false, now.Add(time.Minute)); got != "skipped" {
		t.Error("alerte envoyée pendant la pause :", got)
	}
	if got := record(true, now.Add(2*time.Hour)); got != "pending" {
		t.Error("alerte perdue après la pause :", got)
	}
	if err := st.mute(maxMute+1, now); err == nil {
		t.Error("pause trop longue acceptée")
	}
	if err := st.mute(0, now); err != nil || st.mutedUntil(now.Unix()) != 0 {
		t.Error("pause non levée", err)
	}
}

func TestUnits(t *testing.T) {
	root := t.TempDir()
	old := hostCgroup
	hostCgroup = root
	defer func() { hostCgroup = old }()
	unit := func(path string, pids, mem, cache, usec int) {
		dir := filepath.Join(root, "system.slice", path)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, value := range map[string]string{"pids.current": strconv.Itoa(pids), "memory.current": strconv.Itoa(mem),
			"memory.stat": "anon 1\ninactive_file " + strconv.Itoa(cache) + "\n", "cpu.stat": "usage_usec " + strconv.Itoa(usec) + "\n"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(value+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	unit("nginx.service", 3, 5000, 1000, 1000000)
	unit("system-postgresql.slice/postgresql@15-main.service", 2, 900, 0, 10)
	unit("systemd-journald.service", 1, 800, 0, 10)
	unit("vide.service", 0, 100, 0, 10)
	unit("docker-abc.scope", 1, 100, 0, 10)

	var r unitReader
	now := time.Now()
	read := func(at time.Time) map[string]ServiceUsage {
		out := map[string]ServiceUsage{}
		for _, c := range r.sample(at) {
			out[c.Name] = c
		}
		return out
	}
	first := read(now)
	if len(first) != 3 || first["nginx.service"].Mem != 4000 || first["nginx.service"].CPU != nil {
		t.Fatalf("%+v", first)
	}
	unit("nginx.service", 3, 5000, 1000, 1000000+10_000_000*runtime.NumCPU()/2)
	if cpu := read(now.Add(10 * time.Second))["nginx.service"].CPU; cpu == nil || *cpu < 49 || *cpu > 51 {
		t.Error("processeur :", cpu)
	}
	if !isSystemUnit("systemd-journald.service") || !isSystemUnit("docker.service") || isSystemUnit("mariadb.service") || isSystemUnit("docker") {
		t.Error("tri des services système")
	}

	st := newStore(t)
	list := []ServiceUsage{{Name: "nginx.service"}, {Name: "cron.service"}, {Name: "web"}}
	if got := st.keptUsage(list); len(got) != 2 {
		t.Error(got)
	}
	if err := st.setAlias("postgresql@15-main.service", "Base"); err != nil {
		t.Error(err)
	}

	id, _, err := st.AddSystem("vps", "")
	if err != nil {
		t.Fatal(err)
	}
	follow := false
	if _, err := st.db.Exec(`UPDATE systems SET docker=? WHERE id=?`, follow, id); err != nil {
		t.Fatal(err)
	}
	n := NewNotifier(st)
	app := &Server{st: st, notify: n, engine: NewEngine(st, n.Wake), metrics: NewMetrics(t.TempDir())}
	report := Report{Sample: Sample{RAMTotal: 1000}, Containers: []ServiceUsage{{Name: "web", Mem: 1}, {Name: "mariadb.service", Mem: 2}, {Name: "cron.service", Mem: 3}}}
	for _, at := range []time.Time{time.Now().Add(-2 * time.Minute), time.Now()} {
		if err := app.ingest(id, report, at); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{"/api/services?system=", "/api/system/history?range=1h&system="} {
		w := httptest.NewRecorder()
		app.Handler().ServeHTTP(w, fromHome(path+strconv.FormatInt(id, 10)))
		body := w.Body.String()
		if !strings.Contains(body, "mariadb.service") || strings.Contains(body, "cron.service") || strings.Contains(body, `"web"`) {
			t.Error(path, body)
		}
	}
}

func TestHiddenAndKinds(t *testing.T) {
	st := newStore(t)
	if err := st.SetPassword("admin", "mot-de-passe"); err != nil {
		t.Fatal(err)
	}
	id, _, err := st.AddSystem("vps", "")
	if err != nil {
		t.Fatal(err)
	}
	n := NewNotifier(st)
	app := &Server{st: st, notify: n, engine: NewEngine(st, n.Wake), metrics: NewMetrics(t.TempDir())}
	report := Report{Sample: Sample{RAMTotal: 1000}, Containers: []ServiceUsage{{Name: "web", Mem: 1, Hidden: true}, {Name: "mariadb.service", Mem: 2}}}
	if err := app.ingest(id, report, time.Now()); err != nil {
		t.Fatal(err)
	}
	token, _, ok := st.Login("admin", "mot-de-passe", false, time.Now())
	if !ok {
		t.Fatal("connexion")
	}
	call := func(signed bool, method, path, body string) string {
		req := fromHome(path)
		req.Method, req.Body = method, io.NopCloser(strings.NewReader(body))
		req.Header.Set("X-Vigie", "1")
		if signed {
			req.AddCookie(&http.Cookie{Name: cookieName, Value: token})
		}
		w := httptest.NewRecorder()
		app.Handler().ServeHTTP(w, req)
		return w.Body.String()
	}
	number := strconv.FormatInt(id, 10)
	path := "/api/services?system=" + number
	if body := call(true, "GET", path, ""); strings.Contains(body, `"hidden":true`) {
		t.Error("l'agent ne doit pas pouvoir masquer :", body)
	}
	if body := call(true, "PUT", "/api/settings", `{"hide":{"system":`+number+`,"names":["web","mariadb.service"],"hidden":true}}`); !strings.Contains(body, "ok") && strings.Contains(body, "error") {
		t.Fatal(body)
	}
	if body := call(false, "GET", path, ""); strings.Contains(body, "web") || strings.Contains(body, "mariadb") {
		t.Error("caché visible sans compte :", body)
	}
	if body := call(true, "GET", path, ""); strings.Count(body, `"hidden":true`) != 2 {
		t.Error(body)
	}
	call(true, "PUT", "/api/settings", `{"hide":{"system":`+number+`,"names":["web"],"hidden":false}}`)
	if body := call(false, "GET", path, ""); !strings.Contains(body, "web") || strings.Contains(body, "mariadb") {
		t.Error("réaffichage :", body)
	}
	call(true, "PUT", "/api/settings", `{"hide":{"system":`+number+`,"names":["mariadb.service"],"hidden":false},"showDocker":false}`)
	if body := call(true, "GET", path, ""); strings.Contains(body, `"web"`) || !strings.Contains(body, "mariadb.service") {
		t.Error("conteneurs coupés :", body)
	}
	call(true, "PUT", "/api/settings", `{"showDocker":true,"showServices":false}`)
	if body := call(true, "GET", path, ""); !strings.Contains(body, `"web"`) || strings.Contains(body, "mariadb") {
		t.Error("services coupés :", body)
	}
	if err := st.setHidden(0, []string{"../x"}, true); err == nil {
		t.Error("nom invalide accepté")
	}
}

func TestHiddenPerMachine(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { st.Close() }()
	first, _, err := st.AddSystem("alpha", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetSetting("hidden_containers", `["ancien","outil.service"]`); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if st, err = OpenStore(dir); err != nil {
		t.Fatal(err)
	}
	for _, system := range []int64{0, first} {
		if hidden := st.hiddenOn(system); !hidden["ancien"] || !hidden["outil.service"] || len(hidden) != 2 {
			t.Error("ancienne liste non reprise sur", system, hidden)
		}
	}
	if st.Setting("hidden_containers", "") != "" {
		t.Error("ancienne liste conservée")
	}
	later, _, err := st.AddSystem("beta", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(st.hiddenOn(later)) != 0 {
		t.Error("une nouvelle machine hérite de l'ancienne liste")
	}
	if err := st.setHidden(first, []string{"outil.service"}, false); err != nil {
		t.Fatal(err)
	}
	if st.hiddenOn(first)["outil.service"] || !st.hiddenOn(0)["outil.service"] {
		t.Error("le réaffichage a touché une autre machine")
	}
	if err := st.setHidden(later, []string{"web"}, true); err != nil {
		t.Fatal(err)
	}
	if st.hiddenOn(0)["web"] || st.hiddenOn(first)["web"] || !st.hiddenOn(later)["web"] {
		t.Error("le masquage a touché une autre machine")
	}

	n := NewNotifier(st)
	app := &Server{st: st, notify: n, engine: NewEngine(st, n.Wake), metrics: NewMetrics(t.TempDir())}
	report := Report{Sample: Sample{RAMTotal: 1000}, Containers: []ServiceUsage{{Name: "web", Mem: 1}}}
	for _, system := range []int64{first, later} {
		for _, at := range []time.Time{time.Now().Add(-2 * time.Minute), time.Now()} {
			if err := app.ingest(system, report, at); err != nil {
				t.Fatal(err)
			}
		}
	}
	for system, visible := range map[int64]bool{first: true, later: false} {
		w := httptest.NewRecorder()
		app.Handler().ServeHTTP(w, fromHome("/api/system/history?range=1h&system="+strconv.FormatInt(system, 10)))
		if strings.Contains(w.Body.String(), `"web"`) != visible {
			t.Error("graphes de la machine", system, w.Body.String())
		}
	}
	machines, err := app.machines(context.Background(), map[string]string{"web": "Site"})
	if err != nil || len(machines) != 3 {
		t.Fatal(err, machines)
	}
	for _, m := range machines {
		for _, c := range m.Items {
			if c.Name == "web" && (c.Label != "Site" || c.Hidden != (m.ID == later)) {
				t.Error("réglages de", m.Name, c)
			}
		}
	}
	if err := st.DeleteSystem(later); err != nil {
		t.Fatal(err)
	}
	if len(st.hiddenOn(later)) != 0 {
		t.Error("liste d'une machine supprimée conservée")
	}
}

func TestAddressShortcuts(t *testing.T) {
	st := newStore(t)
	if err := st.SetPassword("admin", "mot-de-passe"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.AddSystem("alpha", "http://100.64.0.2:8096"); err != nil {
		t.Fatal(err)
	}
	_, token, err := st.AddSystem("beta", "")
	if err != nil {
		t.Fatal(err)
	}
	n := NewNotifier(st)
	app := &Server{st: st, notify: n, engine: NewEngine(st, n.Wake), metrics: NewMetrics(t.TempDir())}
	report := httptest.NewRequest("POST", "/api/agent/report", strings.NewReader(`{"sample":{},"info":{}}`))
	report.Header.Set("X-Vigie", "1")
	report.Header.Set("Authorization", "Bearer "+token)
	report.RemoteAddr = "100.64.0.9:50000"
	w := httptest.NewRecorder()
	app.Handler().ServeHTTP(w, report)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	session, _, ok := st.Login("admin", "mot-de-passe", false, time.Now())
	if !ok {
		t.Fatal("connexion")
	}
	state := func(signed bool) string {
		req := fromHome("/api/state")
		if signed {
			req.AddCookie(&http.Cookie{Name: cookieName, Value: session})
		}
		w := httptest.NewRecorder()
		app.Handler().ServeHTTP(w, req)
		return w.Body.String()
	}
	body := state(true)
	for _, want := range []string{`"address":"192.168.1.10"`, `{"name":"alpha","address":"100.64.0.2"}`, `{"name":"beta","address":"100.64.0.9"}`} {
		if !strings.Contains(body, want) {
			t.Error("raccourci absent :", want, body)
		}
	}
	if anonymous := state(false); strings.Contains(anonymous, "100.64.0.2") || strings.Contains(anonymous, "100.64.0.9") {
		t.Error("adresses visibles sans compte")
	}
}

func TestDirectAddress(t *testing.T) {
	var seen string
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { seen = r.Host + " " + r.UserAgent() }))
	defer site.Close()
	m := NewMonitor()
	m.Name, m.Type, m.Target = "Site", "http", "http://site.invalid/page"
	m.Connect = strings.TrimPrefix(site.URL, "http://")
	if r := Probe(context.Background(), m); !r.OK {
		t.Fatal(r.Msg)
	}
	if seen != "site.invalid Vigie" {
		t.Error("nom du site ou agent perdu :", seen)
	}
	st := newStore(t)
	if err := st.SaveMonitor(&m); err != nil {
		t.Fatal(err)
	}
	saved, err := st.Monitor(m.ID)
	if err != nil || saved.Connect != m.Connect {
		t.Fatal(err, saved.Connect)
	}
	n := NewNotifier(st)
	app := &Server{st: st, notify: n, engine: NewEngine(st, n.Wake), metrics: NewMetrics(t.TempDir())}
	w := httptest.NewRecorder()
	app.Handler().ServeHTTP(w, fromHome("/api/state"))
	if strings.Contains(w.Body.String(), m.Connect) {
		t.Error("adresse directe visible sans compte")
	}
	for _, bad := range []string{"http://x", "a b", "hote:99999", "-x/y"} {
		broken := saved
		broken.Connect = bad
		if broken.Validate() == nil {
			t.Error("adresse acceptée :", bad)
		}
	}
	for _, good := range []string{"100.64.0.2", "serveur.lan:8443", "fd00::1", "[fd00::1]:443"} {
		fine := saved
		fine.Connect = good
		if err := fine.Validate(); err != nil {
			t.Error(good, err)
		}
	}
	saved.Type, saved.Target = "ping", "exemple.com"
	if err := saved.Validate(); err != nil || saved.Connect != "" {
		t.Error("adresse directe conservée hors HTTP", err, saved.Connect)
	}
}

func TestRemoteDockerProbe(t *testing.T) {
	st := newStore(t)
	id, _, err := st.AddSystem("alpha", "")
	if err != nil {
		t.Fatal(err)
	}
	n := NewNotifier(st)
	app := &Server{st: st, notify: n, engine: NewEngine(st, n.Wake), metrics: NewMetrics(t.TempDir())}
	later := time.Now().Add(snapshotGrace)
	if r := st.probeRemote(id+9, "web", later); r.OK || r.Msg != "Machine introuvable" {
		t.Error(r)
	}
	if r := st.probeRemote(id, "web", later); r.OK || r.Skip || r.Msg != "La machine ne répond plus" {
		t.Error(r)
	}
	at := time.Now()
	report := Report{Sample: Sample{RAMTotal: 1}}
	if err := app.ingest(id, report, at); err != nil {
		t.Fatal(err)
	}
	if r := st.probeRemote(id, "web", at); r.OK || !strings.Contains(r.Msg, "agent") {
		t.Error("agent sans état :", r)
	}
	report.States = []containerState{{Name: "web", Running: true, Status: "running"}, {Name: "arret", Status: "exited"}}
	if err := app.ingest(id, report, at); err != nil {
		t.Fatal(err)
	}
	if r := st.probeRemote(id, "web", at); !r.OK {
		t.Error(r)
	}
	if r := st.probeRemote(id, "arret", at); r.OK || r.Skip {
		t.Error(r)
	}
	if r := st.probeRemote(id, "absent", at); r.OK || !r.Skip {
		t.Error("absent d'un seul relevé :", r)
	}
	if err := app.ingest(id, report, at.Add(10*time.Second)); err != nil {
		t.Fatal(err)
	}
	if r := st.probeRemote(id, "absent", at.Add(10*time.Second)); r.OK || r.Skip {
		t.Error("absent de deux relevés :", r)
	}
	names, err := app.dockerNames(context.Background(), id)
	if err != nil || strings.Join(names, ",") != "arret,web" {
		t.Error(names, err)
	}
	m := NewMonitor()
	m.Name, m.Type, m.Target, m.System = "Distant", "docker", "web", id
	if err := st.SaveMonitor(&m); err != nil {
		t.Fatal(err)
	}
	if saved, err := st.Monitor(m.ID); err != nil || saved.System != id {
		t.Fatal(err, saved.System)
	}
	m.Type, m.Target = "ping", "exemple.com"
	if err := m.Validate(); err != nil || m.System != 0 {
		t.Error("machine conservée hors Docker", err, m.System)
	}
}

func TestMain(m *testing.M) {
	hostCgroup, cgroupDir, dockerSocket = "absent", "absent", "absent"
	setLanguage("fr")
	os.Exit(m.Run())
}

func TestCorrections(t *testing.T) {
	st := newStore(t)
	if err := st.SetSystemDocker(999, true); !errors.Is(err, sql.ErrNoRows) {
		t.Error("système inconnu accepté", err)
	}
	off, tooHigh := false, 200
	if st.SetRules(rulesPatch{Disk: &off, DiskPct: &tooHigh}) == nil {
		t.Error("seuil hors limites accepté")
	}
	if !st.Rules().Disk {
		t.Error("réglage enregistré malgré un seuil refusé")
	}

	now := time.Now()
	l := &limiter{fails: map[string][]time.Time{"gardé": {now.Add(-2 * failWindow), now, now}}}
	for i := range 1001 {
		l.fails[strconv.Itoa(i)] = []time.Time{now}
	}
	l.attempt("192.168.1.2", now)
	if got := l.fails["gardé"]; len(got) != 2 {
		t.Error("compteur faussé par la purge", len(got))
	}

	if _, err := hashPassword(strings.Repeat("é", 40), "motdepasse"); err != nil {
		t.Error("nom accentué refusé", err)
	}
	path := filepath.Join(t.TempDir(), "journal")
	if err := os.WriteFile(path, []byte("abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}
	if tail(path, 3) != "def" || tail(path, 100) != "abcdef" || tail(path+".absent", 3) != "" {
		t.Error("fin de journal", tail(path, 3))
	}
}
