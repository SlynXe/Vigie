package main

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

//go:embed web
var webFiles embed.FS

type Server struct {
	st        *Store
	engine    *Engine
	notify    *Notifier
	metrics   *Metrics
	logins    limiter
	usage     Usage
	info      HostInfo
	dataDir   string
	setupCode string
	agents    agents
	games     gameList
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		http.Error(w, `{"error":"réponse illisible"}`, http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	if c, ok := w.(compressible); ok && c.gzip && len(data) > 1024 {
		if zipped := compress(data); zipped != nil {
			h.Set("Content-Encoding", "gzip")
			h.Set("Vary", "Accept-Encoding")
			data = zipped
		}
	}
	w.WriteHeader(code)
	_, _ = w.Write(data)
}

func requestLanguage(w http.ResponseWriter) string {
	if c, ok := w.(compressible); ok && c.lang != "" {
		return c.lang
	}
	return language()
}

func fail(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": sayIn(requestLanguage(w), msg)})
}

func failErr(w http.ResponseWriter, code int, err error) {
	writeJSON(w, code, map[string]string{"error": translate(requestLanguage(w), err)})
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	if err := dec.Decode(v); err != nil {
		fail(w, http.StatusBadRequest, "requête illisible")
		return false
	}
	return true
}

func saveError(w http.ResponseWriter, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusNotFound, "élément introuvable")
		return
	}
	failErr(w, http.StatusBadRequest, err)
}

func pathID(r *http.Request) int64 {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id
}

func (s *Server) private(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.st.SessionUser(r) == "" {
			fail(w, http.StatusUnauthorized, "connecte-toi pour modifier")
			return
		}
		h(w, r)
	}
}

func (s *Server) readable(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.st.SessionUser(r) == "" && s.restricted(r) {
			fail(w, http.StatusUnauthorized, "connecte-toi pour voir")
			return
		}
		h(w, r)
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", serveAsset)
	mux.HandleFunc("GET /lang.js", serveLanguage)
	mux.HandleFunc("GET /licence", serveText(licenseText))
	mux.HandleFunc("GET /conditions", serveText(conditionsText))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		if err := s.st.db.Ping(); err != nil {
			fail(w, http.StatusServiceUnavailable, "base indisponible")
			return
		}
		_, _ = w.Write([]byte("ok"))
	})

	mux.HandleFunc("GET /api/state", s.getState)
	mux.HandleFunc("GET /api/events", s.readable(s.getEvents))
	mux.HandleFunc("GET /api/services", s.readable(s.getServices))
	mux.HandleFunc("GET /api/monitors/{id}/history", s.readable(s.getHistory))
	mux.HandleFunc("GET /api/system/history", s.readable(s.getSystemHistory))

	mux.HandleFunc("GET /api/background", s.readable(s.getBackground))

	mux.HandleFunc("POST /api/agent/report", s.agentReport)
	mux.HandleFunc("POST /api/setup", s.setup)
	mux.HandleFunc("POST /api/login", s.login)
	mux.HandleFunc("POST /api/logout", s.logout)

	mux.HandleFunc("POST /api/monitors", s.private(s.saveMonitor))
	mux.HandleFunc("PUT /api/monitors/{id}", s.private(s.saveMonitor))
	mux.HandleFunc("DELETE /api/monitors/{id}", s.private(s.deleteMonitor))
	mux.HandleFunc("POST /api/monitors/{id}/check", s.private(s.checkMonitor))
	mux.HandleFunc("POST /api/password", s.private(s.changePassword))
	mux.HandleFunc("POST /api/systems", s.private(s.addSystem))
	mux.HandleFunc("PUT /api/systems/{id}", s.private(s.renameSystem))
	mux.HandleFunc("DELETE /api/systems/{id}", s.private(s.deleteSystem))
	mux.HandleFunc("POST /api/categories", s.private(s.editCategory))
	mux.HandleFunc("POST /api/cards", s.private(s.saveCard))
	mux.HandleFunc("PUT /api/cards/{id}", s.private(s.saveCard))
	mux.HandleFunc("DELETE /api/cards/{id}", s.private(s.deleteCard))
	mux.HandleFunc("POST /api/cards/order", s.private(s.orderCards))
	mux.HandleFunc("GET /api/settings", s.private(s.getSettings))
	mux.HandleFunc("PUT /api/settings", s.private(s.putSettings))
	mux.HandleFunc("POST /api/panels", s.private(s.savePanel))
	mux.HandleFunc("PUT /api/panels/{id}", s.private(s.savePanel))
	mux.HandleFunc("DELETE /api/panels/{id}", s.private(s.deletePanel))
	mux.HandleFunc("PUT /api/routes", s.private(s.putRoute))
	mux.HandleFunc("POST /api/channels", s.private(s.addChannel))
	mux.HandleFunc("PUT /api/channels/{id}", s.private(s.updateChannel))
	mux.HandleFunc("DELETE /api/channels/{id}", s.private(s.deleteChannel))
	mux.HandleFunc("POST /api/channels/{id}/test", s.private(s.testChannel))
	mux.HandleFunc("POST /api/preview", s.private(s.previewMessage))
	mux.HandleFunc("POST /api/update", s.private(s.startUpdate))
	mux.HandleFunc("POST /api/update/check", s.private(s.lookForUpdate))
	mux.HandleFunc("POST /api/settings/background", s.private(s.putBackground))
	mux.HandleFunc("DELETE /api/settings/background", s.private(s.deleteBackground))

	return protect(mux)
}

func protect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lang := ""
		if requested := r.Header.Get("X-Lang"); requested != "" {
			lang = normalizeLanguage(requested)
		}
		wrapped := compressible{w, acceptsGzip(r), lang}
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data: http: https:; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Frame-Options", "DENY")
		switch {
		case r.URL.Path == "/fond-aurore.svg":
			h.Set("Cache-Control", "public, max-age=86400")
		case !strings.HasPrefix(r.URL.Path, "/api/"):
			h.Set("Cache-Control", "no-cache")
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get("X-Vigie") != "1" {
			fail(wrapped, http.StatusForbidden, "requête refusée")
			return
		}
		next.ServeHTTP(wrapped, r)
	})
}

type monitorView struct {
	Monitor
	Beats     []Beat   `json:"beats"`
	Uptime24h *float64 `json:"uptime24h"`
	Uptime30d *float64 `json:"uptime30d"`
}

func (s *Server) getState(w http.ResponseWriter, r *http.Request) {
	user := s.st.SessionUser(r)
	if user == "" && s.restricted(r) {
		writeJSON(w, http.StatusOK, map[string]any{"locked": true, "user": "", "hasUser": s.st.HasUser(),
			"ui": map[string]any{"title": s.st.UI().Title, "background": 0}})
		return
	}
	monitors, err := s.st.Monitors()
	if err != nil {
		fail(w, http.StatusInternalServerError, "lecture impossible")
		return
	}
	cards, err := s.st.Cards()
	if err != nil {
		fail(w, http.StatusInternalServerError, "lecture impossible")
		return
	}
	now := time.Now()
	uptimes, err := s.st.Uptimes(now.Add(-24*time.Hour), now.Add(-30*24*time.Hour))
	if err != nil {
		fail(w, http.StatusInternalServerError, "lecture impossible")
		return
	}
	views := make([]monitorView, 0, len(monitors))
	for _, m := range monitors {
		if user == "" {
			m.Target = anonymousTarget(m.Target)
		}
		beats, err := s.st.Beats(m.ID)
		if err != nil {
			fail(w, http.StatusInternalServerError, "lecture impossible")
			return
		}
		up := uptimes[m.ID]
		views = append(views, monitorView{m, beats, up[0], up[1]})
	}
	ui := s.st.UI()
	certDays := 0
	if rules := s.st.Rules(); rules.Cert {
		certDays = rules.CertDays
	}
	systems, err := s.allSystems(ui.Host, now)
	if err != nil {
		fail(w, http.StatusInternalServerError, "lecture impossible")
		return
	}
	var update any
	var mutedUntil int64
	if user != "" {
		update, mutedUntil = s.updateView(), s.st.mutedUntil(now.Unix())
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"update": update, "mutedUntil": mutedUntil,
		"user": user, "hasUser": user != "" || s.st.HasUser(), "now": now.Unix(), "ui": ui, "docker": dockerAvailable(), "units": len(s.usage.units.sample(now)) > 0,
		"systems": systems, "monitors": views, "cards": cards, "categories": categoriesOf(s.st.list("categories"), cards),
		"certDays": certDays, "games": s.gamesView(requestLanguage(w), user),
	})
}

func (s *Server) getServices(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	var services []ServiceUsage
	total := s.metrics.Last().RAMTotal
	system, _ := strconv.ParseInt(r.URL.Query().Get("system"), 10, 64)
	switch {
	case system != 0:
		others, err := s.st.Systems(time.Now())
		if err != nil {
			fail(w, http.StatusInternalServerError, "lecture impossible")
			return
		}
		total = 0
		for _, o := range others {
			if o.ID == system && o.Sample != nil {
				services, total = o.containers, o.Sample.RAMTotal
			}
		}
	default:
		list, err := s.usage.Local(ctx)
		if err != nil {
			fail(w, http.StatusBadGateway, "consommation des services indisponible")
			return
		}
		services = list
	}
	user := s.st.SessionUser(r)
	hidden, names := s.st.hiddenOn(system), s.containerLabels(user)
	visible := []ServiceUsage{}
	for _, c := range s.st.keptUsage(services) {
		if s.st.kindShown(c.Name) && (user != "" || !hidden[c.Name]) {
			c.Label, c.Hidden = names[c.Name], hidden[c.Name]
			visible = append(visible, c)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ramTotal": total, "services": visible})
}

func (s *Server) getEvents(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.URL.Query().Get("monitor"), 10, 64)
	events, err := s.st.Events(id, 100)
	if err != nil {
		fail(w, http.StatusInternalServerError, "lecture impossible")
		return
	}
	if s.st.SessionUser(r) == "" {
		events = slices.DeleteFunc(events, func(e Event) bool { return e.Type == "update" })
		for i := range events {
			events[i].Target = anonymousTarget(events[i].Target)
		}
	}
	writeJSON(w, http.StatusOK, events)
}

func (s *Server) getHistory(w http.ResponseWriter, r *http.Request) {
	rg, ok := ranges[r.URL.Query().Get("range")]
	if !ok {
		fail(w, http.StatusBadRequest, "période inconnue")
		return
	}
	now := time.Now()
	points, err := s.st.History(pathID(r), rg, now)
	if err != nil {
		fail(w, http.StatusInternalServerError, "lecture impossible")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"from": now.Add(-rg.Span).Unix(), "to": now.Unix(), "step": rg.Step,
		"uptime": s.st.Uptime(pathID(r), now.Add(-rg.Span)), "points": points,
	})
}

func (s *Server) getSystemHistory(w http.ResponseWriter, r *http.Request) {
	rg, ok := ranges[r.URL.Query().Get("range")]
	if !ok {
		fail(w, http.StatusBadRequest, "période inconnue")
		return
	}
	now := time.Now()
	system, _ := strconv.ParseInt(r.URL.Query().Get("system"), 10, 64)
	host, err := s.st.HostHistory(system, rg, now)
	if err != nil {
		fail(w, http.StatusInternalServerError, "lecture impossible")
		return
	}
	containers, err := s.st.ContainerHistory(system, rg, now)
	if err != nil {
		fail(w, http.StatusInternalServerError, "lecture impossible")
		return
	}
	hidden := s.st.hiddenOn(system)
	shown := s.st.systemUnitsShown()
	containers.List = slices.DeleteFunc(containers.List, func(c *ContainerSeries) bool {
		return hidden[c.Name] || !shown && isSystemUnit(c.Name) || !s.st.kindShown(c.Name)
	})
	names := s.containerLabels(s.st.SessionUser(r))
	for _, c := range containers.List {
		c.Label = names[c.Name]
	}
	last := s.metrics.Last()
	if system != 0 {
		last = Sample{}
		others, err := s.st.Systems(now)
		if err != nil {
			fail(w, http.StatusInternalServerError, "lecture impossible")
			return
		}
		for _, o := range others {
			if o.ID == system && o.Sample != nil {
				last = *o.Sample
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"from": now.Add(-rg.Span).Unix(), "to": now.Unix(), "step": rg.Step, "host": host, "containers": containers,
		"totals": map[string]uint64{"mem": last.RAMTotal, "disk": last.DiskTotal, "swap": last.SwapTotal},
	})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Username, Password string
		Remember           bool
	}
	if !readJSON(w, r, &in) {
		return
	}
	ip := clientIP(r)
	if !s.logins.attempt(ip, time.Now()) {
		fail(w, http.StatusTooManyRequests, "trop d'essais : réessaie dans quelques minutes")
		return
	}
	token, expires, ok := s.st.Login(in.Username, in.Password, in.Remember, time.Now())
	if !ok {
		log.Print(say("connexion refusée depuis %s", ip))
		fail(w, http.StatusUnauthorized, "nom d'utilisateur ou mot de passe incorrect")
		return
	}
	s.logins.reset(ip)
	s.writeSession(w, r, token, expires, in.Remember)
}

func (s *Server) openSession(w http.ResponseWriter, r *http.Request, username, password string, remember bool) {
	token, expires, ok := s.st.Login(username, password, remember, time.Now())
	if !ok {
		fail(w, http.StatusInternalServerError, "connexion impossible")
		return
	}
	s.writeSession(w, r, token, expires, remember)
}

func (s *Server) writeSession(w http.ResponseWriter, r *http.Request, token string, expires time.Time, remember bool) {
	c := &http.Cookie{Name: sessionCookie(r), Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode}
	c.Secure = r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
	if remember {
		c.Expires, c.MaxAge = expires, int(rememberFor.Seconds())
	}
	http.SetCookie(w, c)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	var in struct{ Current, Password string }
	if !readJSON(w, r, &in) {
		return
	}
	ip := clientIP(r)
	if !s.logins.attempt(ip, time.Now()) {
		fail(w, http.StatusTooManyRequests, "trop d'essais : réessaie dans quelques minutes")
		return
	}
	cookie, err := r.Cookie(sessionCookie(r))
	if err != nil {
		fail(w, http.StatusUnauthorized, "connecte-toi pour modifier")
		return
	}
	if err := s.st.ChangePassword(s.st.SessionUser(r), in.Current, in.Password, cookie.Value); err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, errWrongPassword) {
			code = http.StatusForbidden
		}
		failErr(w, code, err)
		return
	}
	s.logins.reset(ip)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	s.st.Logout(r)
	http.SetCookie(w, &http.Cookie{Name: sessionCookie(r), Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) saveMonitor(w http.ResponseWriter, r *http.Request) {
	m := NewMonitor()
	if !readJSON(w, r, &m) {
		return
	}
	m.ID = pathID(r)
	if r.Method == http.MethodPut && m.ID <= 0 {
		fail(w, http.StatusNotFound, "élément introuvable")
		return
	}
	if err := s.st.SaveMonitor(&m); err != nil {
		saveError(w, err)
		return
	}
	s.engine.Poke(m.ID)
	writeJSON(w, http.StatusOK, map[string]int64{"id": m.ID})
}

func (s *Server) deleteMonitor(w http.ResponseWriter, r *http.Request) {
	if err := s.st.DeleteMonitor(pathID(r)); err != nil {
		saveError(w, err)
		return
	}
	s.engine.Poke(pathID(r))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) checkMonitor(w http.ResponseWriter, r *http.Request) {
	s.engine.Poke(pathID(r))
	writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
}

func (s *Server) saveCard(w http.ResponseWriter, r *http.Request) {
	var c Card
	if !readJSON(w, r, &c) {
		return
	}
	c.ID = pathID(r)
	if r.Method == http.MethodPut && c.ID <= 0 {
		fail(w, http.StatusNotFound, "élément introuvable")
		return
	}
	if err := s.st.SaveCard(&c); err != nil {
		saveError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{"id": c.ID})
}

func (s *Server) deleteCard(w http.ResponseWriter, r *http.Request) {
	if err := s.st.DeleteCard(pathID(r)); err != nil {
		saveError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) orderCards(w http.ResponseWriter, r *http.Request) {
	var in struct{ IDs []int64 }
	if !readJSON(w, r, &in) {
		return
	}
	if err := s.st.OrderCards(in.IDs); err != nil {
		saveError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
