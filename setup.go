package main

import (
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"
)

const codeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"

func newSetupCode() (string, error) {
	out := make([]byte, 0, 9)
	buf := make([]byte, 1)
	for len(out) < 9 {
		if len(out) == 4 {
			out = append(out, '-')
			continue
		}
		if _, err := rand.Read(buf); err != nil {
			return "", err
		}
		if int(buf[0]) < 256-256%len(codeAlphabet) {
			out = append(out, codeAlphabet[int(buf[0])%len(codeAlphabet)])
		}
	}
	return string(out), nil
}

func normalizeCode(s string) string {
	return strings.NewReplacer("-", "", " ", "").Replace(strings.ToUpper(s))
}

func (s *Server) prepareSetup() error {
	if s.st.HasUser() {
		return nil
	}
	code, err := newSetupCode()
	if err != nil {
		return err
	}
	s.setupCode = code
	log.Print(say("Première installation : ouvre Vigie dans ton navigateur et saisis le code %s", code))
	return nil
}

var errUserExists = errors.New("un compte existe déjà : connecte-toi")

func (s *Server) setup(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Code, Username, Password string
		Remember, Accept         bool
	}
	if !readJSON(w, r, &in) {
		return
	}
	if s.st.HasUser() {
		failErr(w, http.StatusConflict, errUserExists)
		return
	}
	if !in.Accept {
		fail(w, http.StatusBadRequest, "il faut accepter la licence et les conditions")
		return
	}
	ip := clientIP(r)
	if !s.logins.attempt(ip, time.Now()) {
		fail(w, http.StatusTooManyRequests, "trop d'essais : réessaie dans quelques minutes")
		return
	}
	if s.setupCode == "" || subtle.ConstantTimeCompare([]byte(normalizeCode(in.Code)), []byte(normalizeCode(s.setupCode))) != 1 {
		log.Print(say("code d'installation refusé depuis %s", ip))
		fail(w, http.StatusForbidden, "code d'installation incorrect (il est écrit dans les journaux de Vigie)")
		return
	}
	if err := s.st.CreateFirstUser(in.Username, in.Password); err != nil {
		failErr(w, http.StatusBadRequest, err)
		return
	}
	s.logins.reset(ip)
	s.openSession(w, r, in.Username, in.Password, in.Remember)
}
