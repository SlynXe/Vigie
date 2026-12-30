package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type Result struct {
	OK         bool
	Skip       bool
	Ms         int
	Msg        string
	CertExpiry int64
}

var dockerSocket = "/var/run/docker.sock"

func Probe(ctx context.Context, m Monitor) Result {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(m.Timeout)*time.Second)
	defer cancel()
	start := time.Now()
	var r Result
	switch m.Type {
	case "http":
		r = probeHTTP(ctx, m)
	case "tcp":
		r = probeTCP(ctx, m.Target)
	case "ping":
		r = probePing(ctx, m.Target)
	case "docker":
		r = probeDocker(ctx, m.Target)
	default:
		r = Result{Msg: say("Type de sonde inconnu")}
	}
	if r.Ms == 0 {
		r.Ms = int(time.Since(start).Milliseconds())
	}
	return r
}

type codeRange struct{ from, to int }

func parseCodes(s string) ([]codeRange, error) {
	var out []codeRange
	for _, part := range strings.Split(s, ",") {
		a, b, found := strings.Cut(strings.TrimSpace(part), "-")
		if !found {
			b = a
		}
		from, err1 := strconv.Atoi(strings.TrimSpace(a))
		to, err2 := strconv.Atoi(strings.TrimSpace(b))
		if err1 != nil || err2 != nil || from < 100 || to > 599 || from > to {
			return nil, errors.New("codes HTTP invalides (exemple : 200-299,401)")
		}
		out = append(out, codeRange{from, to})
	}
	return out, nil
}

func newTransport(insecure bool) *http.Transport {
	return &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{InsecureSkipVerify: insecure}}
}

var verified, unverified = newTransport(false), newTransport(true)

func probeHTTP(ctx context.Context, m Monitor) Result {
	codes, err := parseCodes(m.Codes)
	if err != nil {
		return Result{Msg: translate(language(), err)}
	}
	client := &http.Client{Transport: verified}
	if m.IgnoreTLS {
		client.Transport = unverified
	}
	if m.Connect != "" {
		client.Transport = directTransport(m.Target, m.Connect, m.IgnoreTLS)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.Target, nil)
	if err != nil {
		return Result{Msg: say("Adresse invalide")}
	}
	req.Header.Set("User-Agent", "Vigie")
	start := time.Now()
	res, err := client.Do(req)
	if err != nil {
		return Result{Msg: explain(err)}
	}
	ms := int(time.Since(start).Milliseconds())
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
	res.Body.Close()
	var expiry int64
	if res.TLS != nil && len(res.TLS.PeerCertificates) > 0 {
		expiry = res.TLS.PeerCertificates[0].NotAfter.Unix()
	}
	for _, c := range codes {
		if res.StatusCode >= c.from && res.StatusCode <= c.to {
			return Result{OK: true, Ms: ms, Msg: fmt.Sprintf("HTTP %d", res.StatusCode), CertExpiry: expiry}
		}
	}
	return Result{Ms: ms, Msg: say("Réponse HTTP %d (attendu : %s)", res.StatusCode, m.Codes), CertExpiry: expiry}
}

func directAddress(value string) bool {
	host, port, err := net.SplitHostPort(value)
	if err != nil {
		return len(value) <= 200 && hostName.MatchString(value)
	}
	p, err := strconv.Atoi(port)
	return err == nil && p >= 1 && p <= 65535 && len(host) <= 200 && hostName.MatchString(host)
}

func directTransport(target, connect string, insecure bool) *http.Transport {
	transport, name := newTransport(insecure), ""
	if u, err := url.Parse(target); err == nil {
		name = u.Hostname()
	}
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if host, port, err := net.SplitHostPort(addr); err == nil && strings.EqualFold(host, name) {
			if _, _, err := net.SplitHostPort(connect); err == nil {
				addr = connect
			} else {
				addr = net.JoinHostPort(connect, port)
			}
		}
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
	return transport
}

func probeTCP(ctx context.Context, target string) Result {
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", target)
	if err != nil {
		return Result{Msg: explain(err)}
	}
	c.Close()
	return Result{OK: true, Msg: say("Port ouvert")}
}

func explain(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	var dns *net.DNSError
	var ua x509.UnknownAuthorityError
	var hn x509.HostnameError
	var ci x509.CertificateInvalidError
	switch {
	case errors.Is(err, context.DeadlineExceeded) || os.IsTimeout(err):
		return say("Délai dépassé")
	case errors.As(err, &dns):
		return say("Nom de domaine introuvable")
	case errors.Is(err, syscall.ECONNREFUSED):
		return say("Connexion refusée")
	case errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH):
		return say("Réseau ou hôte injoignable")
	case errors.Is(err, syscall.ECONNRESET) || errors.Is(err, io.EOF):
		return say("Connexion coupée par le serveur")
	case errors.As(err, &ua):
		return say("Certificat non reconnu")
	case errors.As(err, &hn):
		return say("Certificat émis pour un autre nom")
	case errors.As(err, &ci):
		return say("Certificat expiré ou invalide")
	}
	msg := err.Error()
	if len(msg) > 200 {
		msg = strings.ToValidUTF8(msg[:200], "")
	}
	return msg
}

var missing sync.Map

var docker struct {
	sync.Mutex
	socket string
	client *http.Client
}

func dockerClient() *http.Client {
	docker.Lock()
	defer docker.Unlock()
	if docker.client == nil || docker.socket != dockerSocket {
		socket := dockerSocket
		docker.socket, docker.client = socket, &http.Client{Transport: &http.Transport{
			MaxIdleConnsPerHost: 4,
			IdleConnTimeout:     90 * time.Second,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", socket)
			},
		}}
	}
	return docker.client
}

func probeDocker(ctx context.Context, name string) Result {
	if !containerName.MatchString(name) {
		return Result{Msg: say("Nom de conteneur invalide")}
	}
	if dockerSnapshot != "" {
		return probeSnapshot(dockerSnapshot, name, time.Now())
	}
	if !dockerAvailable() {
		return Result{Msg: say("Accès à Docker non activé ou refusé")}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker/containers/"+name+"/json", nil)
	if err != nil {
		return Result{Msg: say("Requête invalide")}
	}
	res, err := dockerClient().Do(req)
	if err != nil {
		return Result{Msg: say("Docker ne répond pas : %s", explain(err))}
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return Result{Msg: say("Conteneur introuvable")}
	}
	if res.StatusCode != http.StatusOK {
		return Result{Msg: say("Docker a répondu %d", res.StatusCode)}
	}
	var info struct {
		State struct {
			Running    bool
			Restarting bool
			Paused     bool
			Status     string
			Health     *struct{ Status string }
		}
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&info); err != nil {
		return Result{Msg: say("Réponse de Docker illisible")}
	}
	s := info.State
	state := containerState{Running: s.Running, Restarting: s.Restarting, Paused: s.Paused, Status: s.Status}
	if s.Health != nil {
		state.Health = s.Health.Status
	}
	return stateResult(state)
}

func probeSnapshot(path, name string, now time.Time) Result {
	snap, ok := loadSnapshot(path, now)
	if !ok {
		return Result{Skip: now.Sub(startedAt) < snapshotGrace, Msg: translate(language(), errNoSnapshot)}
	}
	return findContainer(path, name, snap.States, snap.TS)
}

func stateResult(s containerState) Result {
	switch {
	case !s.Running || s.Restarting || s.Paused:
		return Result{Msg: say("Conteneur arrêté, état : %s", s.Status)}
	case s.Health == "unhealthy":
		return Result{Msg: say("Conteneur en mauvaise santé")}
	case s.Health == "starting":
		return Result{Skip: true, Msg: say("Conteneur en cours de démarrage")}
	}
	return Result{OK: true, Msg: say("Conteneur en marche")}
}
