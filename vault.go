package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
)

const (
	sealedPrefix = "enc:v1:"
	keyFile      = "secret.key"
	minKeyLength = 20
)

var errUnreadable = errors.New("secret illisible : la clé de chiffrement a changé, saisis-le à nouveau")

type vault struct {
	current, previous cipher.AEAD
	retired           string
}

func newAEAD(secret []byte) (cipher.AEAD, error) {
	sum := sha256.Sum256(secret)
	block, err := aes.NewCipher(sum[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func readKeyFile(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if data = bytes.TrimSpace(data); len(data) < minKeyLength {
		return nil, errorf("clé de chiffrement illisible : %s", path)
	}
	return data, nil
}

func createKeyFile(path string) ([]byte, error) {
	token, err := newToken()
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return readKeyFile(path)
	}
	if err != nil {
		return nil, err
	}
	_, err = f.WriteString(token + "\n")
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		_ = os.Remove(path)
		return nil, err
	}
	return []byte(token), nil
}

func openVault(dir string) (v vault, err error) {
	path := filepath.Join(dir, keyFile)
	given := strings.TrimSpace(os.Getenv("VIGIE_KEY"))
	if given == "" {
		key, err := readKeyFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			key, err = createKeyFile(path)
		}
		if err != nil {
			return v, err
		}
		v.current, err = newAEAD(key)
		return v, err
	}
	if len(given) < minKeyLength {
		return v, errorf("VIGIE_KEY est trop courte (%d caractères au moins)", minKeyLength)
	}
	if v.current, err = newAEAD([]byte(given)); err != nil {
		return v, err
	}
	old, err := readKeyFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return v, nil
	}
	if err != nil {
		return v, err
	}
	v.previous, err = newAEAD(old)
	v.retired = path
	return v, err
}

func (v vault) seal(kind, value string) string {
	if value == "" {
		return ""
	}
	return sealedPrefix + base64.RawStdEncoding.EncodeToString(v.current.Seal(nil, nil, []byte(value), []byte(kind)))
}

func decrypt(aead cipher.AEAD, kind, value string) (string, bool) {
	body, sealed := strings.CutPrefix(value, sealedPrefix)
	if !sealed || aead == nil {
		return "", false
	}
	raw, err := base64.RawStdEncoding.DecodeString(body)
	if err != nil {
		return "", false
	}
	plain, err := aead.Open(nil, nil, raw, []byte(kind))
	return string(plain), err == nil
}

func (v vault) open(kind, value string) (string, error) {
	if !strings.HasPrefix(value, sealedPrefix) {
		return value, nil
	}
	for _, aead := range []cipher.AEAD{v.current, v.previous} {
		if plain, ok := decrypt(aead, kind, value); ok {
			return plain, nil
		}
	}
	return "", errUnreadable
}

var sealedColumns = []struct{ table, column string }{
	{"channels", "config"},
	{"panels", "key"},
	{"systems", "secret"},
}

func (s *Store) sealSecrets() error {
	changed, unreadable := false, 0
	for _, c := range sealedColumns {
		rows, err := s.db.Query(`SELECT id,` + c.column + ` FROM ` + c.table + ` WHERE ` + c.column + `<>''`)
		if err != nil {
			return err
		}
		values := map[int64]string{}
		for rows.Next() {
			var id int64
			var value string
			if err := rows.Scan(&id, &value); err != nil {
				rows.Close()
				return err
			}
			values[id] = value
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for id, value := range values {
			if _, ok := decrypt(s.vault.current, c.table, value); ok {
				continue
			}
			plain, err := s.vault.open(c.table, value)
			if err != nil {
				unreadable++
				continue
			}
			if _, err := s.db.Exec(`UPDATE `+c.table+` SET `+c.column+`=? WHERE id=?`, s.vault.seal(c.table, plain), id); err != nil {
				return err
			}
			changed = true
		}
	}
	if changed {
		for _, q := range []string{`VACUUM`, `PRAGMA wal_checkpoint(TRUNCATE)`} {
			if _, err := s.db.Exec(q); err != nil {
				log.Print(say("compactage de la base impossible : %v", err))
			}
		}
	}
	switch {
	case unreadable > 0:
		log.Print(say("%d secret(s) illisible(s) : remets la clé d'origine (VIGIE_KEY ou secret.key) ou saisis-les à nouveau", unreadable))
	case s.vault.retired != "":
		return os.Remove(s.vault.retired)
	}
	return nil
}
