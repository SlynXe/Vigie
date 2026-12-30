package main

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type gameServer struct {
	ID          string  `json:"id"`
	UUID        string  `json:"-"`
	Name        string  `json:"name"`
	Node        string  `json:"node"`
	State       string  `json:"state"`
	CPU         float64 `json:"cpu"`
	CPULimit    int64   `json:"cpuLimit"`
	Memory      int64   `json:"memory"`
	MemoryLimit int64   `json:"memoryLimit"`
	Disk        int64   `json:"disk"`
	DiskLimit   int64   `json:"diskLimit"`
	Uptime      int64   `json:"uptime"`
	Measured    bool    `json:"measured"`
	Address     string  `json:"address,omitempty"`
	Link        string  `json:"link,omitempty"`
}

const panelSchema = `
CREATE TABLE IF NOT EXISTS panels(id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, url TEXT NOT NULL,
	key TEXT NOT NULL, all_servers INTEGER NOT NULL DEFAULT 0);
`

const (
	maxPanels = 10
	maxGames  = 100
)

var gameID = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

func truncate(v string, limit int) string {
	if len(v) > limit {
		return strings.ToValidUTF8(v[:limit], "")
	}
	return v
}

type panel struct {
	ID             int64
	Name, URL, Key string
	All            bool
}

type panelState struct {
	servers []gameServer
	err     error
	fetched bool
	retryAt time.Time
}

type gameList struct {
	sync.Mutex
	panels  map[int64]panelState
	version int
	wake    chan struct{}
}

func (g *gameList) bell() chan struct{} {
	g.Lock()
	defer g.Unlock()
	if g.wake == nil {
		g.wake = make(chan struct{}, 1)
	}
	return g.wake
}

func (g *gameList) get(id int64) panelState {
	g.Lock()
	defer g.Unlock()
	state := g.panels[id]
	state.servers = slices.Clone(state.servers)
	return state
}

func (g *gameList) put(id int64, state panelState) {
	if g.panels == nil {
		g.panels = map[int64]panelState{}
	}
	g.panels[id] = state
}

func (g *gameList) set(id int64, servers []gameServer) {
	g.Lock()
	defer g.Unlock()
	g.put(id, panelState{servers: servers, fetched: true})
	g.version++
}

func (g *gameList) drop(id int64) {
	g.Lock()
	defer g.Unlock()
	delete(g.panels, id)
	g.version++
}

func (s *Store) Panels() ([]panel, error) {
	rows, err := s.db.Query(`SELECT id,name,url,key,all_servers FROM panels ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []panel
	for rows.Next() {
		var p panel
		if err := rows.Scan(&p.ID, &p.Name, &p.URL, &p.Key, &p.All); err != nil {
			return nil, err
		}
		if p.Key, err = s.vault.open("panels", p.Key); err != nil {
			p.Key = ""
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) savePanel(p *panel) error {
	key := s.vault.seal("panels", p.Key)
	if p.ID != 0 {
		_, err := s.db.Exec(`UPDATE panels SET name=?,url=?,key=?,all_servers=? WHERE id=?`, p.Name, p.URL, key, p.All, p.ID)
		return err
	}
	res, err := s.db.Exec(`INSERT INTO panels(name,url,key,all_servers) VALUES(?,?,?,?)`, p.Name, p.URL, key, p.All)
	if err != nil {
		return err
	}
	p.ID, err = res.LastInsertId()
	return err
}

func (s *Store) DeletePanel(id int64) error {
	res, err := s.db.Exec(`DELETE FROM panels WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	number := strconv.FormatInt(id, 10)
	if _, err := s.db.Exec(`DELETE FROM routes WHERE source=?1 OR source LIKE ?2||'%'`, "panel:"+number, "game:"+number+":"); err != nil {
		return err
	}
	return s.clearAlarms("game:" + number + ":")
}

func (s *Store) migratePanel() error {
	base, key := s.Setting("ptero_url", ""), s.Setting("ptero_key", "")
	if key == "" {
		return nil
	}
	p := panel{Name: "Pterodactyl", URL: base, Key: key, All: s.Setting("ptero_all", "0") == "1"}
	if err := s.savePanel(&p); err != nil {
		return err
	}
	_, err := s.db.Exec(`DELETE FROM settings WHERE key IN ('ptero_url','ptero_key','ptero_all')`)
	return err
}

var pteroHTTP = &http.Client{
	Timeout:       10 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func pteroURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return "", errors.New("adresse du panel illisible (exemple : https://panel.exemple.com)")
	}
	path := strings.TrimRight(u.Path, "/")
	path = strings.TrimSuffix(strings.TrimSuffix(path, "/client"), "/api")
	return u.Scheme + "://" + u.Host + path, nil
}

func sameOrigin(a, b string) bool {
	x, errX := url.Parse(a)
	y, errY := url.Parse(b)
	return errX == nil && errY == nil && x.Scheme == y.Scheme && x.Host == y.Host
}

func pteroGet(ctx context.Context, base, key, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return errors.New("adresse illisible")
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Vigie")
	res, err := pteroHTTP.Do(req)
	if err != nil {
		return errorf("panel injoignable : %s", explain(err))
	}
	defer res.Body.Close()
	switch code := res.StatusCode; {
	case code == http.StatusOK:
		if json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(out) != nil {
			return errors.New("ce n'est pas l'API d'un panel Pterodactyl")
		}
		return nil
	case code >= 300 && code < 400:
		return errors.New("le panel redirige : indique son adresse définitive (souvent en https)")
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return errorf("le panel a refusé la clé (%d)", code)
	case code == http.StatusNotFound:
		return errors.New("aucune API à cette adresse (404)")
	case code == http.StatusTooManyRequests:
		sec, _ := strconv.Atoi(res.Header.Get("Retry-After"))
		return retryLater{time.Duration(max(sec, 60)) * time.Second}
	default:
		return errorf("le panel a répondu %d", code)
	}
}

type pteroServer struct {
	Identifier, Name, Node string
	UUID                   string
	Status                 *string
	Maintenance            bool `json:"is_node_under_maintenance"`
	Suspended              bool `json:"is_suspended"`
	Installing             bool `json:"is_installing"`
	Transferring           bool `json:"is_transferring"`
	Limits                 struct{ Memory, Disk, CPU int64 }
	Relationships          struct {
		Allocations struct {
			Data []struct {
				Attributes struct {
					IP      string
					Alias   string `json:"ip_alias"`
					Port    int
					Default bool `json:"is_default"`
				}
			}
		}
	}
}

func (p pteroServer) fixedState() string {
	status := ""
	if p.Status != nil {
		status = *p.Status
	}
	switch {
	case p.Suspended || status == "suspended":
		return "suspended"
	case p.Transferring:
		return "transferring"
	case status == "install_failed" || status == "reinstall_failed":
		return "failed"
	case status == "restoring_backup":
		return "restoring"
	case p.Installing || status == "installing":
		return "installing"
	case p.Maintenance:
		return "maintenance"
	}
	return ""
}

func (p pteroServer) address() string {
	for _, a := range p.Relationships.Allocations.Data {
		if at := a.Attributes; at.Default {
			return net.JoinHostPort(cmp.Or(at.Alias, at.IP), strconv.Itoa(at.Port))
		}
	}
	return ""
}

func (g *gameServer) measure(ctx context.Context, base, key string) error {
	var out struct {
		Attributes struct {
			State     string `json:"current_state"`
			Resources struct {
				Memory int64   `json:"memory_bytes"`
				CPU    float64 `json:"cpu_absolute"`
				Disk   int64   `json:"disk_bytes"`
				Uptime int64   `json:"uptime"`
			}
		}
	}
	if err := pteroGet(ctx, base, key, "/api/client/servers/"+url.PathEscape(g.ID)+"/resources", &out); err != nil {
		return err
	}
	a := out.Attributes
	switch a.State {
	case "running", "offline", "starting", "stopping":
		g.State = a.State
	}
	g.CPU, g.Memory, g.Disk, g.Uptime = a.Resources.CPU, a.Resources.Memory, a.Resources.Disk, a.Resources.Uptime/1000
	g.Measured = true
	return nil
}

func fetchGames(ctx context.Context, base, key string, all bool) ([]gameServer, error) {
	path := "/api/client?per_page=100"
	if all {
		path += "&type=admin-all"
	}
	var list struct {
		Object string
		Data   []struct{ Attributes pteroServer }
	}
	if err := pteroGet(ctx, base, key, path, &list); err != nil {
		return nil, err
	}
	if list.Object != "list" {
		return nil, errors.New("ce n'est pas l'API d'un panel Pterodactyl")
	}
	list.Data = slices.DeleteFunc(list.Data, func(d struct{ Attributes pteroServer }) bool {
		return !gameID.MatchString(d.Attributes.Identifier)
	})
	list.Data = list.Data[:min(len(list.Data), maxGames)]
	out := make([]gameServer, len(list.Data))
	failures := make([]error, len(list.Data))
	gate := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, d := range list.Data {
		p := d.Attributes
		out[i] = gameServer{
			ID: p.Identifier, UUID: truncate(p.UUID, 64), Name: truncate(p.Name, 80), Node: truncate(p.Node, 80), State: "unknown", CPULimit: p.Limits.CPU,
			MemoryLimit: p.Limits.Memory << 20, DiskLimit: p.Limits.Disk << 20,
			Address: p.address(), Link: base + "/server/" + url.PathEscape(p.Identifier),
		}
		if fixed := p.fixedState(); fixed != "" {
			out[i].State = fixed
			continue
		}
		gate <- struct{}{}
		wg.Go(func() {
			defer func() { <-gate }()
			failures[i] = out[i].measure(ctx, base, key)
		})
	}
	wg.Wait()
	for _, err := range failures {
		var later retryLater
		if errors.As(err, &later) {
			return nil, err
		}
	}
	slices.SortFunc(out, func(a, b gameServer) int {
		return cmp.Or(strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), strings.Compare(a.ID, b.ID))
	})
	return out, nil
}

type gameWatch struct {
	alarms  *Alarms
	running map[string]bool
}

func (s *Server) newGameWatch() *gameWatch {
	return &gameWatch{alarms: NewAlarms(s.st, s.notify.Wake), running: map[string]bool{}}
}

func (w *gameWatch) check(p panel, servers []gameServer, enabled bool, now time.Time) {
	before, _ := w.alarms.st.lastEventID()
	number := strconv.FormatInt(p.ID, 10)
	for _, g := range servers {
		source := "game:" + number + ":" + g.ID
		subject := source + ":down"
		if g.State == "running" {
			w.running[subject] = true
		}
		x := alarm{subject: subject, kind: "game", name: g.Name, notify: true, need: 2, enabled: enabled,
			sources: []string{source, "panel:" + number},
			known:   g.State == "running" || g.State == "offline",
			bad:     g.State == "offline" && w.running[subject], clear: g.State == "running",
			down: say("Le serveur s'est arrêté"), up: say("Le serveur tourne à nouveau")}
		if err := w.alarms.apply(x, now); err != nil {
			log.Print(say("alerte %s : %v", x.subject, err))
		}
	}
	if after, _ := w.alarms.st.lastEventID(); after != before {
		w.alarms.wake()
	}
}

func (s *Server) refreshGames(ctx context.Context, watch *gameWatch) {
	s.games.Lock()
	version := s.games.version
	s.games.Unlock()
	panels, err := s.st.Panels()
	if err != nil {
		log.Print(say("lecture des panels : %v", err))
		return
	}
	enabled := s.st.Rules().Game
	var wg sync.WaitGroup
	for _, p := range panels {
		if time.Now().Before(s.games.get(p.ID).retryAt) {
			continue
		}
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
			defer cancel()
			var servers []gameServer
			err := errUnreadable
			if p.Key != "" {
				servers, err = fetchGames(ctx, p.URL, p.Key, p.All)
			}
			s.games.Lock()
			defer s.games.Unlock()
			if s.games.version != version {
				return
			}
			state := s.games.panels[p.ID]
			state.err, state.fetched, state.retryAt = err, true, time.Time{}
			var later retryLater
			switch {
			case err == nil:
				state.servers = servers
				watch.check(p, servers, enabled, time.Now())
			case errors.As(err, &later):
				state.retryAt = time.Now().Add(later.after)
			default:
				unknown := make([]gameServer, len(state.servers))
				for i, g := range state.servers {
					unknown[i] = gameServer{ID: g.ID, UUID: g.UUID, Name: g.Name, Node: g.Node, State: "unknown", Address: g.Address, Link: g.Link}
				}
				state.servers = unknown
			}
			s.games.put(p.ID, state)
		})
	}
	wg.Wait()
}

func (s *Server) PollGames(ctx context.Context) {
	wake := s.games.bell()
	watch := s.newGameWatch()
	for {
		s.refreshGames(ctx, watch)
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-time.After(30 * time.Second):
		}
	}
}

func (s *Server) serverNames(user string) map[string]string {
	if user == "" && s.st.Setting("ptero_home", "1") != "1" {
		return nil
	}
	panels, err := s.st.Panels()
	if err != nil {
		return nil
	}
	names := map[string]string{}
	for _, p := range panels {
		for _, g := range s.games.get(p.ID).servers {
			if g.UUID != "" && g.Name != "" {
				names[g.UUID] = g.Name
			}
		}
	}
	return names
}

func (s *Server) gamesView(lang, user string) any {
	if s.st.Setting("ptero_home", "1") != "1" {
		return nil
	}
	panels, err := s.st.Panels()
	if err != nil || len(panels) == 0 {
		return nil
	}
	out := []map[string]any{}
	for _, p := range panels {
		state := s.games.get(p.ID)
		if state.servers == nil {
			state.servers = []gameServer{}
		}
		problem := ""
		if state.err != nil {
			problem = sayIn(lang, "Le panel Pterodactyl ne répond pas")
			if user != "" {
				problem = translate(lang, state.err)
			}
		}
		if user == "" {
			for i := range state.servers {
				g := &state.servers[i]
				g.ID, g.Node, g.Address, g.Link = strconv.Itoa(i), "", "", ""
			}
		}
		out = append(out, map[string]any{"name": p.Name, "servers": state.servers, "error": problem, "loading": !state.fetched})
	}
	return map[string]any{"panels": out}
}

func (s *Server) gameSettings(lang string) any {
	panels, _ := s.st.Panels()
	out := []map[string]any{}
	for _, p := range panels {
		state := s.games.get(p.ID)
		problem := ""
		if state.err != nil {
			problem = translate(lang, state.err)
		}
		servers := []map[string]string{}
		for _, g := range state.servers {
			servers = append(servers, map[string]string{"id": g.ID, "name": g.Name})
		}
		out = append(out, map[string]any{"id": p.ID, "name": p.Name, "url": p.URL, "all": p.All, "servers": servers, "error": problem})
	}
	return map[string]any{"home": s.st.Setting("ptero_home", "1") == "1", "panels": out}
}

type panelPatch struct {
	Name, URL, Key *string
	All            *bool
}

func (s *Server) applyPanel(ctx context.Context, p panel, in panelPatch) error {
	connect := p.ID == 0
	if in.Name != nil && strings.TrimSpace(*in.Name) != "" {
		name, err := shortName(*in.Name)
		if err != nil {
			return err
		}
		p.Name = name
	}
	if p.Name == "" {
		p.Name = "Pterodactyl"
	}
	key := ""
	if in.Key != nil {
		key = strings.TrimSpace(*in.Key)
	}
	if in.URL != nil && strings.TrimSpace(*in.URL) != "" {
		base, err := pteroURL(*in.URL)
		if err != nil {
			return err
		}
		if key == "" && !sameOrigin(base, p.URL) {
			p.Key = ""
		}
		connect = connect || base != p.URL || key != ""
		p.URL = base
	}
	if key != "" {
		p.Key, connect = key, true
	}
	if in.All != nil && *in.All != p.All {
		p.All, connect = *in.All, true
	}
	if !connect {
		return s.st.savePanel(&p)
	}
	switch {
	case p.URL == "":
		return errors.New("adresse du panel illisible (exemple : https://panel.exemple.com)")
	case p.Key == "":
		return errors.New("saisis la clé API du panel")
	case strings.HasPrefix(p.Key, "ptla_"):
		return errors.New("c'est une clé « Application » : il faut une clé « client », créée dans Account > API Credentials")
	case len(p.Key) > 200 || strings.ContainsAny(p.Key, " \t\r\n"):
		return errors.New("clé API illisible")
	case !clearTextAllowed(p.URL):
		return errors.New("en http, la clé circulerait en clair : utilise https (http n'est accepté que sur un réseau privé)")
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	servers, err := fetchGames(ctx, p.URL, p.Key, p.All)
	if err != nil {
		return err
	}
	if err := s.st.savePanel(&p); err != nil {
		return err
	}
	s.games.set(p.ID, servers)
	return nil
}

func (s *Server) savePanel(w http.ResponseWriter, r *http.Request) {
	var in panelPatch
	if !readJSON(w, r, &in) {
		return
	}
	panels, err := s.st.Panels()
	if err != nil {
		fail(w, http.StatusInternalServerError, "lecture impossible")
		return
	}
	var p panel
	if id := pathID(r); id != 0 {
		i := slices.IndexFunc(panels, func(x panel) bool { return x.ID == id })
		if i < 0 {
			fail(w, http.StatusNotFound, "élément introuvable")
			return
		}
		p = panels[i]
	} else if len(panels) >= maxPanels {
		fail(w, http.StatusBadRequest, "10 panels au maximum")
		return
	}
	if err := s.applyPanel(r.Context(), p, in); err != nil {
		saveError(w, err)
		return
	}
	s.getSettings(w, r)
}

func (s *Server) deletePanel(w http.ResponseWriter, r *http.Request) {
	id := pathID(r)
	if err := s.st.DeletePanel(id); err != nil {
		saveError(w, err)
		return
	}
	s.games.drop(id)
	s.getSettings(w, r)
}
