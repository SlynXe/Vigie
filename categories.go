package main

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"
)

func (s *Store) Categories() ([]string, error) {
	cards, err := s.Cards()
	if err != nil {
		return nil, err
	}
	return categoriesOf(s.list("categories"), cards), nil
}

func categoriesOf(saved []string, cards []Card) []string {
	for _, c := range cards {
		if !slices.Contains(saved, c.Group) {
			saved = append(saved, c.Group)
		}
	}
	return saved
}

func categoryName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 80 || len(name) > 80 {
		return "", errors.New("il faut un nom de catégorie (80 caractères au maximum)")
	}
	return name, nil
}

var errCategory = errors.New("catégorie introuvable")

func (s *Store) AddCategory(name string) error {
	name, err := categoryName(name)
	if err != nil {
		return err
	}
	list, err := s.Categories()
	if err != nil {
		return err
	}
	if slices.Contains(list, name) {
		return errors.New("cette catégorie existe déjà")
	}
	return s.setList("categories", append(list, name))
}

func (s *Store) replaceCategory(from, to string, remove bool) error {
	list, err := s.Categories()
	if err != nil {
		return err
	}
	i := slices.Index(list, from)
	if i < 0 {
		return errCategory
	}
	if remove {
		list = slices.Delete(list, i, i+1)
	} else {
		if from != to && slices.Contains(list, to) {
			return errors.New("cette catégorie existe déjà")
		}
		list[i] = to
	}
	hidden := []string{}
	for _, h := range s.list("hidden_groups") {
		switch {
		case h != from:
			hidden = append(hidden, h)
		case !remove:
			hidden = append(hidden, to)
		}
	}
	if _, err := s.db.Exec(`UPDATE cards SET grp=? WHERE grp=?`, to, from); err != nil {
		return err
	}
	if err := s.setList("categories", list); err != nil {
		return err
	}
	return s.setList("hidden_groups", hidden)
}

func (s *Store) RenameCategory(from, to string) error {
	to, err := categoryName(to)
	if err != nil {
		return err
	}
	return s.replaceCategory(from, to, false)
}

func (s *Store) DeleteCategory(name string) error {
	if name == "" {
		return errCategory
	}
	return s.replaceCategory(name, "", true)
}

func (s *Store) MoveCategory(name string, delta int) error {
	list, err := s.Categories()
	if err != nil {
		return err
	}
	i := slices.Index(list, name)
	if i < 0 {
		return errCategory
	}
	j := i + delta
	if (delta != 1 && delta != -1) || j < 0 || j >= len(list) {
		return nil
	}
	list[i], list[j] = list[j], list[i]
	return s.setList("categories", list)
}

func (s *Server) editCategory(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Action, Name, To string
		Delta            int
	}
	if !readJSON(w, r, &in) {
		return
	}
	var err error
	switch in.Action {
	case "add":
		err = s.st.AddCategory(in.Name)
	case "rename":
		err = s.st.RenameCategory(in.Name, in.To)
	case "delete":
		err = s.st.DeleteCategory(in.Name)
	case "move":
		err = s.st.MoveCategory(in.Name, in.Delta)
	default:
		err = errors.New("action inconnue")
	}
	if err != nil {
		saveError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
