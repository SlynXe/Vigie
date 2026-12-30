package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
)

const reportEvery = 10 * time.Second

func sendReport(ctx context.Context, client *http.Client, server, token string, report Report) error {
	body, err := json.Marshal(report)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server+"/api/agent/report", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Vigie", "1")
	res, err := client.Do(req)
	if err != nil {
		return errors.New(explain(err))
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4<<10))
	switch res.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusUnauthorized:
		return errors.New("jeton refusé : vérifie VIGIE_TOKEN")
	}
	return errorf("Vigie a répondu %d", res.StatusCode)
}

func agentHandler(token string, latest func() Report) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		given, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || subtle.ConstantTimeCompare([]byte(given), []byte(token)) != 1 {
			fail(w, http.StatusUnauthorized, "jeton inconnu")
			return
		}
		writeJSON(w, http.StatusOK, latest())
	})
	return mux
}

func buildReport(metrics *Metrics, info HostInfo, units *unitReader, now time.Time) Report {
	snap, _ := loadSnapshot(snapshotPath(), now)
	return Report{Sample: metrics.sample(now), Info: info, Containers: append(snap.Containers, units.sample(now)...), States: snap.States}
}

func serveAgent(ctx context.Context, listen, token string) error {
	metrics := NewMetrics("/")
	info := readHostInfo()
	var mu sync.Mutex
	last := Report{Sample: metrics.Last(), Info: info}
	var units unitReader
	units.sample(time.Now())
	go func() {
		tick := time.NewTicker(reportEvery)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-tick.C:
				report := buildReport(metrics, info, &units, now)
				mu.Lock()
				last = report
				mu.Unlock()
			}
		}
	}()
	srv := &http.Server{
		Addr: listen, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, MaxHeaderBytes: 8 << 10,
		WriteTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second,
		Handler: agentHandler(token, func() Report {
			mu.Lock()
			defer mu.Unlock()
			return last
		}),
	}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	log.Print(say("Agent Vigie : en attente de Vigie sur %s", listen))
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func runAgent() error {
	server := strings.TrimRight(os.Getenv("VIGIE_SERVER"), "/")
	listen, token := os.Getenv("VIGIE_LISTEN"), os.Getenv("VIGIE_TOKEN")
	if len(token) < 20 {
		return errors.New("VIGIE_TOKEN est vide : crée le système dans les réglages de Vigie")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if listen != "" {
		return serveAgent(ctx, listen, token)
	}
	u, err := url.Parse(server)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("il faut VIGIE_SERVER (adresse de Vigie) ou VIGIE_LISTEN (port d'écoute)")
	}
	metrics := NewMetrics("/")
	info := readHostInfo()
	client := agentClient()
	tick := time.NewTicker(reportEvery)
	defer tick.Stop()
	log.Print(say("Agent Vigie : mesures envoyées à %s", u.Host))
	problem := ""
	var units unitReader
	units.sample(time.Now())
	for {
		select {
		case <-ctx.Done():
			return nil
		case now := <-tick.C:
			err := sendReport(ctx, client, server, token, buildReport(metrics, info, &units, now))
			switch {
			case err != nil && err.Error() != problem && ctx.Err() == nil:
				problem = err.Error()
				log.Print(say("envoi impossible : %v", err))
			case err == nil && problem != "":
				problem = ""
				log.Print(say("envoi rétabli"))
			}
		}
	}
}
