package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
)

const (
	cookieName  = "vigie_session"
	rememberFor = 30 * 24 * time.Hour
	sessionFor  = 24 * time.Hour
	maxFailures = 5
	failWindow  = 10 * time.Minute
)

func (s *Store) SetPassword(username, password string) error {
	username = strings.TrimSpace(username)
	hash, err := hashPassword(username, password)
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{`DELETE FROM sessions`, `DELETE FROM users`} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`INSERT INTO users(username,pass_hash) VALUES(?,?)`, username, hash); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) CreateFirstUser(username, password string) error {
	username = strings.TrimSpace(username)
	hash, err := hashPassword(username, password)
	if err != nil {
		return err
	}
	res, err := s.db.Exec(`INSERT INTO users(username,pass_hash) SELECT ?,? WHERE NOT EXISTS (SELECT 1 FROM users)`, username, hash)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errUserExists
	}
	return nil
}

func hashPassword(username, password string) (string, error) {
	if username == "" || utf8.RuneCountInString(username) > 40 {
		return "", errors.New("il faut un nom d'utilisateur (40 caractères au maximum)")
	}
	if len(password) < 8 || len(password) > 72 {
		return "", errors.New("le mot de passe doit faire entre 8 et 72 caractères")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	return string(hash), err
}

var errWrongPassword = errors.New("mot de passe actuel incorrect")

func (s *Store) ChangePassword(username, current, next, keepToken string) error {
	var hash string
	if err := s.db.QueryRow(`SELECT pass_hash FROM users WHERE username=?`, username).Scan(&hash); err != nil {
		return errWrongPassword
	}
	if !samePassword([]byte(hash), []byte(current)) {
		return errWrongPassword
	}
	fresh, err := hashPassword(username, next)
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE users SET pass_hash=? WHERE username=?`, fresh, username); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM sessions WHERE token_hash<>?`, hashToken(keepToken)); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) HasUser() bool {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&n)
	return n > 0
}

func hashToken(t string) string {
	sum := sha256.Sum256([]byte(t))
	return hex.EncodeToString(sum[:])
}

func newToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

var dummyHash = sync.OnceValue(func() []byte {
	hash, _ := bcrypt.GenerateFromPassword([]byte("vigie-comparaison"), bcrypt.DefaultCost)
	return hash
})

func (s *Store) Login(username, password string, remember bool, now time.Time) (string, time.Time, bool) {
	var id int64
	var hash string
	err := s.db.QueryRow(`SELECT id,pass_hash FROM users WHERE username=?`, strings.TrimSpace(username)).Scan(&id, &hash)
	if err != nil {
		_ = samePassword(dummyHash(), []byte(password))
		return "", time.Time{}, false
	}
	if !samePassword([]byte(hash), []byte(password)) {
		return "", time.Time{}, false
	}
	token, err := newToken()
	if err != nil {
		return "", time.Time{}, false
	}
	expires := now.Add(sessionFor)
	if remember {
		expires = now.Add(rememberFor)
	}
	if _, err := s.db.Exec(`INSERT INTO sessions(token_hash,user_id,expires) VALUES(?,?,?)`, hashToken(token), id, expires.Unix()); err != nil {
		return "", time.Time{}, false
	}
	return token, expires, true
}

func sessionCookie(r *http.Request) string {
	if r.TLS != nil {
		return cookieName + "_tls"
	}
	return cookieName
}

func (s *Store) SessionUser(r *http.Request) string {
	c, err := r.Cookie(sessionCookie(r))
	if err != nil {
		return ""
	}
	var name string
	_ = s.db.QueryRow(`SELECT u.username FROM sessions s JOIN users u ON u.id=s.user_id WHERE s.token_hash=? AND s.expires>?`,
		hashToken(c.Value), time.Now().Unix()).Scan(&name)
	return name
}

func (s *Store) Logout(r *http.Request) {
	if c, err := r.Cookie(sessionCookie(r)); err == nil {
		_, _ = s.db.Exec(`DELETE FROM sessions WHERE token_hash=?`, hashToken(c.Value))
	}
}

type limiter struct {
	mu     sync.Mutex
	fails  map[string][]time.Time
	public []time.Time
}

const maxPublicAttempts = 30

var hashing = make(chan struct{}, 2)

func samePassword(hash, password []byte) bool {
	hashing <- struct{}{}
	defer func() { <-hashing }()
	return bcrypt.CompareHashAndPassword(hash, password) == nil
}

func limitKey(ip string) string {
	if a, err := netip.ParseAddr(ip); err == nil && a.Is6() && !a.Is4In6() {
		if block, err := a.WithZone("").Prefix(64); err == nil {
			return block.String()
		}
	}
	return ip
}

func within(times []time.Time, now time.Time) []time.Time {
	recent := times[:0]
	for _, t := range times {
		if now.Sub(t) < failWindow {
			recent = append(recent, t)
		}
	}
	return recent
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (l *limiter) attempt(ip string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.fails == nil {
		l.fails = map[string][]time.Time{}
	}
	a, err := netip.ParseAddr(ip)
	public := err == nil && !privateAddress(a)
	if public {
		if l.public = within(l.public, now); len(l.public) >= maxPublicAttempts {
			return false
		}
	}
	if len(l.fails) > 1000 {
		for key, times := range l.fails {
			if kept := within(times, now); len(kept) > 0 {
				l.fails[key] = kept
			} else {
				delete(l.fails, key)
			}
		}
	}
	key := limitKey(ip)
	recent := within(l.fails[key], now)
	if len(recent) >= maxFailures {
		l.fails[key] = recent
		return false
	}
	l.fails[key] = append(recent, now)
	if public {
		l.public = append(l.public, now)
	}
	return true
}

func (l *limiter) reset(ip string) {
	l.mu.Lock()
	delete(l.fails, limitKey(ip))
	l.mu.Unlock()
}
