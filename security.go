package main

import (
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
)

var carrierGrade = netip.MustParsePrefix("100.64.0.0/10")

var localSuffixes = []string{".localhost", ".local", ".lan", ".home", ".home.arpa", ".internal", ".ts.net"}

func noRedirectClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

func privateAddress(a netip.Addr) bool {
	a = a.Unmap().WithZone("")
	return a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() || carrierGrade.Contains(a)
}

func hostOnly(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return h
	}
	return strings.Trim(hostport, "[]")
}

func localName(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	if a, err := netip.ParseAddr(h); err == nil {
		return privateAddress(a)
	}
	if h == "" {
		return false
	}
	return !strings.Contains(h, ".") || slices.ContainsFunc(localSuffixes, func(s string) bool { return strings.HasSuffix(h, s) })
}

func privateClient(r *http.Request) bool {
	seen := []string{clientIP(r)}
	for _, header := range []string{"X-Forwarded-For", "X-Real-Ip"} {
		for _, value := range r.Header.Values(header) {
			seen = append(seen, strings.Split(value, ",")...)
		}
	}
	for _, ip := range seen {
		a, err := netip.ParseAddr(strings.TrimSpace(ip))
		if err != nil || !privateAddress(a) {
			return false
		}
	}
	return true
}

func trustedViewer(r *http.Request) bool {
	host := hostOnly(r.Host)
	for _, allowed := range strings.Split(os.Getenv("VIGIE_HOSTS"), ",") {
		if allowed = strings.TrimSpace(allowed); allowed == "*" || (allowed != "" && strings.EqualFold(allowed, host)) {
			return true
		}
	}
	return localName(host) && privateClient(r)
}

func (s *Server) restricted(r *http.Request) bool {
	return s.st.Setting("private", "0") == "1" || !trustedViewer(r)
}

func anonymousTarget(target string) string {
	u, err := url.Parse(target)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return target
	}
	return u.Scheme + "://" + u.Host
}

func clearTextAllowed(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "https" || localName(u.Hostname()))
}
