package main

import (
	_ "embed"
	"net/http"
)

var (
	//go:embed LICENSE
	licenseText []byte
	//go:embed CONDITIONS.md
	conditionsText []byte
)

func serveText(text []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write(text)
	}
}
