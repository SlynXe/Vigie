package main

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/netip"
	"slices"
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
	if !containerName.MatchString(name) && !isUnit(name) || len(name) > 200 {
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

func (s *Store) kinds() func(string) bool {
	services, containers := s.Setting("show_services", "1") == "1", s.Setting("show_docker", "1") == "1"
	return func(name string) bool {
		if isUnit(name) {
			return services
		}
		return containers
	}
}

func (s *Store) hiddenLists() map[string][]string {
	out := map[string][]string{}
	_ = json.Unmarshal([]byte(s.Setting("hidden_by_system", "{}")), &out)
	return out
}

func (s *Store) hiddenOn(system int64) map[string]bool {
	out := map[string]bool{}
	for _, name := range s.hiddenLists()[strconv.FormatInt(system, 10)] {
		out[name] = true
	}
	return out
}

func (s *Store) saveHidden(all map[string][]string) error {
	data, err := json.Marshal(all)
	if err != nil {
		return err
	}
	return s.SetSetting("hidden_by_system", string(data))
}

func (s *Store) setHidden(system int64, names []string, hidden bool) error {
	for _, name := range names {
		if !containerName.MatchString(name) && !isUnit(name) || len(name) > 200 {
			return errors.New("nom de conteneur invalide")
		}
	}
	if system < 0 {
		return errors.New("élément introuvable")
	}
	all, key := s.hiddenLists(), strconv.FormatInt(system, 10)
	list := slices.DeleteFunc(all[key], func(n string) bool { return slices.Contains(names, n) })
	if hidden {
		list = append(list, names...)
	}
	slices.Sort(list)
	if list = slices.Compact(list); len(list) > maxAliases {
		return errors.New("liste trop longue")
	}
	if len(list) == 0 {
		delete(all, key)
	} else {
		all[key] = list
	}
	return s.saveHidden(all)
}

func (s *Store) forgetHidden(system int64) error {
	all := s.hiddenLists()
	delete(all, strconv.FormatInt(system, 10))
	return s.saveHidden(all)
}

func (s *Store) migrateHidden() error {
	if s.Setting("hidden_containers", "") == "" {
		return nil
	}
	old := s.list("hidden_containers")
	machines := []int64{0}
	rows, err := s.db.Query(`SELECT id FROM systems`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		machines = append(machines, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	all := s.hiddenLists()
	for _, id := range machines {
		key := strconv.FormatInt(id, 10)
		list := append(all[key], old...)
		slices.Sort(list)
		if list = slices.Compact(list); len(list) > 0 {
			all[key] = list
		}
	}
	if err := s.saveHidden(all); err != nil {
		return err
	}
	_, err = s.db.Exec(`DELETE FROM settings WHERE key='hidden_containers'`)
	return err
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

type knownAddress struct {
	Name    string `json:"name"`
	Address string `json:"address"`
}

func (s *Store) seenFrom(system int64, address string) {
	_, _ = s.db.Exec(`UPDATE systems SET seen=?1 WHERE id=?2 AND seen<>?1`, address, system)
}

func (s *Server) rememberAddress(r *http.Request) {
	host := hostOnly(r.Host)
	ip, err := netip.ParseAddr(host)
	if err != nil || ip.IsLoopback() || !privateAddress(ip) || s.st.Setting("local_address", "") == host {
		return
	}
	if err := s.st.SetSetting("local_address", host); err != nil {
		log.Print(say("adresse de la machine : %v", err))
	}
}

func (s *Store) addresses(localName string) ([]knownAddress, error) {
	out := []knownAddress{}
	if local := s.Setting("local_address", ""); local != "" {
		out = append(out, knownAddress{localName, local})
	}
	rows, err := s.db.Query(`SELECT name,url,seen FROM systems ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var name, pulled, seen string
		if err := rows.Scan(&name, &pulled, &seen); err != nil {
			return nil, err
		}
		address := seen
		if pulled != "" {
			address = hostOnly(hostOf(pulled))
		}
		if address != "" {
			out = append(out, knownAddress{name, address})
		}
	}
	return out, rows.Err()
}

func muted(q querier, at int64) bool {
	until, _ := strconv.ParseInt(setting(q, "muted_until", "0"), 10, 64)
	return at < until
}
