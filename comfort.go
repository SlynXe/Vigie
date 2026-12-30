package main

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
)

const (
	maxAliases    = 500
	maxAliasRunes = 60
	maxMute       = 7 * 24 * 60
)

func (s *Store) aliases() map[string]string {
	out := map[string]string{}
	_ = json.Unmarshal([]byte(s.Setting("aliases", "{}")), &out)
	return out
}

func (s *Store) setAlias(name, label string) error {
	label = strings.TrimSpace(label)
	if !containerName.MatchString(name) || len(name) > 200 {
		return errors.New("nom de conteneur invalide")
	}
	if tooLong(label, maxAliasRunes) || strings.ContainsAny(label, "\r\n\t") {
		return errors.New("texte trop long")
	}
	all := s.aliases()
	if label == "" || label == name {
		delete(all, name)
	} else {
		all[name] = label
	}
	if len(all) > maxAliases {
		return errors.New("liste trop longue")
	}
	data, err := json.Marshal(all)
	if err != nil {
		return err
	}
	return s.SetSetting("aliases", string(data))
}

func (s *Server) containerLabels(user string) map[string]string {
	labels := s.serverNames(user)
	if labels == nil {
		labels = map[string]string{}
	}
	for name, label := range s.st.aliases() {
		labels[name] = label
	}
	return labels
}

func (s *Store) mute(minutes int, now time.Time) error {
	if minutes < 0 || minutes > maxMute {
		return errorf("la valeur doit être entre %d et %d", 0, maxMute)
	}
	until := int64(0)
	if minutes > 0 {
		until = now.Add(time.Duration(minutes) * time.Minute).Unix()
	}
	return s.SetSetting("muted_until", strconv.FormatInt(until, 10))
}

func (s *Store) mutedUntil(now int64) int64 {
	until, _ := strconv.ParseInt(s.Setting("muted_until", "0"), 10, 64)
	if until <= now {
		return 0
	}
	return until
}

func muted(q querier, at int64) bool {
	until, _ := strconv.ParseInt(setting(q, "muted_until", "0"), 10, 64)
	return at < until
}
