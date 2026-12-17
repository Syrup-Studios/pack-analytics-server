package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type heartbeat struct {
	Event              string `json:"event"`
	Pack               string `json:"pack"`
	PackVersion        string `json:"packVersion"`
	InstallID          string `json:"installId"`
	SessionID          string `json:"sessionId"`
	Side               string `json:"side"`
	MCVersion          string `json:"mcVersion"`
	Loader             string `json:"loader"`
	ModVersion         string `json:"modVersion"`
	OS                 string `json:"os"`
	Arch               string `json:"arch"`
	Java               string `json:"java"`
	MaxMemoryMB        int64  `json:"maxMemoryMb"`
	CPUCores           int64  `json:"cpuCores"`
	Mode               string `json:"mode"`
	PlayedSingleplayer bool   `json:"playedSingleplayer"`
	PlayedMultiplayer  bool   `json:"playedMultiplayer"`
	Players            int64  `json:"players"`
}

type group struct {
	pack, version, side string
}

func (g group) tags() string {
	return tag("pack", g.pack) + tag("pack_version", g.version) + tag("side", g.side)
}

type session struct {
	group
	installHash string
	mode        string
	players     int64
	updated     time.Time
}

type summary struct {
	installs                                  map[string]struct{}
	sessions, players                         int64
	singleplayerSessions, multiplayerSessions int64
}

type ingest struct {
	mu           sync.Mutex
	sessions     map[string]session
	allowedPacks map[string]struct{}
	ttl          time.Duration
	salt         string
	influx       influxWriter
}

type influxWriter struct {
	endpoint string
	token    string
	client   *http.Client
}

func (w influxWriter) write(ctx context.Context, body string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.endpoint, strings.NewReader(body))
	if err != nil {
		return errors.New("cannot create InfluxDB request")
	}
	req.Header.Set("Authorization", "Token "+w.token)
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")

	resp, err := w.client.Do(req)
	if err != nil {
		return errors.New("cannot reach InfluxDB")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("InfluxDB returned HTTP %d", resp.StatusCode)
	}
	return nil
}

// Line protocol cannot contain a literal newline in a value.
var tagEscaper = strings.NewReplacer("\\", "\\\\", ",", "\\,", " ", "\\ ", "=", "\\=", "\r", "\\r", "\n", "\\n")
var fieldEscaper = strings.NewReplacer("\\", "\\\\", "\"", "\\\"", "\r", "\\r", "\n", "\\n")

func tag(key, value string) string {
	if value == "" {
		return ""
	}
	return "," + key + "=" + tagEscaper.Replace(value)
}

func stringField(value string) string {
	return "\"" + fieldEscaper.Replace(value) + "\""
}

func (h heartbeat) point(g group, installHash string) string {
	tags := g.tags() + tag("event", h.Event) + tag("mc_version", h.MCVersion) +
		tag("loader", h.Loader) + tag("mod_version", h.ModVersion) +
		tag("os", h.OS) + tag("arch", h.Arch) + tag("mode", h.Mode)
	fields := fmt.Sprintf("install_hash=%s,session_id=%s,java=%s,max_memory_mb=%di,cpu_cores=%di",
		stringField(installHash), stringField(h.SessionID), stringField(h.Java), h.MaxMemoryMB, h.CPUCores)
	if h.Side == "server" {
		fields += fmt.Sprintf(",players=%di", h.Players)
	} else {
		fields += fmt.Sprintf(",played_singleplayer=%t,played_multiplayer=%t", h.PlayedSingleplayer, h.PlayedMultiplayer)
	}

	// Let InfluxDB assign the timestamp so events with the same tags can share a second.
	return "heartbeat" + tags + " " + fields
}

func (a *ingest) receive(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8192))
	if err != nil {
		var sizeErr *http.MaxBytesError
		if errors.As(err, &sizeErr) {
			http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "cannot read body", http.StatusBadRequest)
		return
	}

	var h heartbeat
	if err := json.Unmarshal(body, &h); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(h.Pack) == "" || strings.TrimSpace(h.SessionID) == "" ||
		(h.Event != "start" && h.Event != "ping" && h.Event != "stop") ||
		(h.Side != "client" && h.Side != "server") {
		http.Error(w, "invalid heartbeat", http.StatusBadRequest)
		return
	}
	if _, allowed := a.allowedPacks[h.Pack]; a.allowedPacks != nil && !allowed {
		http.Error(w, "pack is not allowed", http.StatusForbidden)
		return
	}

	digest := sha256.Sum256([]byte(a.salt + h.InstallID))
	installHash := hex.EncodeToString(digest[:8])
	g := group{pack: h.Pack, version: h.PackVersion, side: h.Side}

	a.mu.Lock()
	if h.Event == "stop" {
		delete(a.sessions, h.SessionID)
	} else {
		a.sessions[h.SessionID] = session{
			group: g, installHash: installHash, mode: h.Mode, players: h.Players, updated: time.Now(),
		}
	}
	a.mu.Unlock()

	if err := a.influx.write(r.Context(), h.point(g, installHash)); err != nil {
		log.Printf("Heartbeat write failed: %v", err)
		http.Error(w, "storage unavailable", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *ingest) summarize(now time.Time) map[group]*summary {
	totals := make(map[group]*summary)
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, s := range a.sessions {
		if now.Sub(s.updated) >= a.ttl {
			delete(a.sessions, id)
			continue
		}
		total := totals[s.group]
		if total == nil {
			total = &summary{installs: make(map[string]struct{})}
			totals[s.group] = total
		}
		total.sessions++
		total.installs[s.installHash] = struct{}{}
		if s.side == "server" {
			total.players += s.players
		} else {
			switch s.mode {
			case "singleplayer":
				total.singleplayerSessions++
			case "multiplayer":
				total.multiplayerSessions++
			}
		}
	}
	return totals
}

func (a *ingest) flush(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	previous := make(map[group]struct{})
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		now := time.Now()
		totals := a.summarize(now)
		current := make(map[group]struct{}, len(totals))
		for g := range totals {
			current[g] = struct{}{}
		}
		for g := range previous {
			if _, active := totals[g]; !active {
				totals[g] = &summary{}
			}
		}
		if len(totals) == 0 {
			continue
		}

		var points strings.Builder
		for g, total := range totals {
			fmt.Fprintf(&points, "active_sessions%s sessions=%di,unique_installs=%di,server_players=%di,singleplayer_sessions=%di,multiplayer_sessions=%di %d\n",
				g.tags(), total.sessions, len(total.installs), total.players,
				total.singleplayerSessions, total.multiplayerSessions, now.Unix())
		}
		if err := a.influx.write(ctx, points.String()); err != nil {
			log.Printf("Active sessions write failed: %v", err)
			continue
		}
		previous = current
	}
}

func envDefault(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func envDuration(name, fallback string, unit time.Duration) time.Duration {
	value, err := strconv.ParseInt(envDefault(name, fallback), 10, 64)
	if err != nil || value < 1 || value > int64((1<<63-1)/unit) {
		log.Fatalf("%s must be a positive integer in range", name)
	}
	return time.Duration(value) * unit
}

func main() {
	for _, name := range []string{"INFLUX_URL", "INFLUX_ORG", "INFLUX_BUCKET", "INFLUX_TOKEN", "HASH_SALT"} {
		if os.Getenv(name) == "" {
			log.Fatalf("%s is required", name)
		}
	}
	endpoint, err := url.Parse(os.Getenv("INFLUX_URL"))
	if err != nil || (endpoint.Scheme != "http" && endpoint.Scheme != "https") || endpoint.Host == "" ||
		endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		log.Fatal("INFLUX_URL must be an HTTP or HTTPS base URL")
	}
	endpoint = endpoint.JoinPath("api/v2/write")
	endpoint.RawQuery = url.Values{
		"org":       {os.Getenv("INFLUX_ORG")},
		"bucket":    {os.Getenv("INFLUX_BUCKET")},
		"precision": {"s"},
	}.Encode()

	a := &ingest{
		sessions: make(map[string]session),
		ttl:      envDuration("SESSION_TTL_MINUTES", "25", time.Minute),
		salt:     os.Getenv("HASH_SALT"),
		influx: influxWriter{
			endpoint: endpoint.String(),
			token:    os.Getenv("INFLUX_TOKEN"),
			client: &http.Client{
				Timeout: 5 * time.Second,
				CheckRedirect: func(*http.Request, []*http.Request) error {
					return http.ErrUseLastResponse
				},
			},
		},
	}
	if packs := os.Getenv("ALLOWED_PACKS"); packs != "" {
		a.allowedPacks = make(map[string]struct{})
		for _, pack := range strings.Split(packs, ",") {
			if pack = strings.TrimSpace(pack); pack != "" {
				a.allowedPacks[pack] = struct{}{}
			}
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "Pack Analytics ingest.")
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	})
	mux.HandleFunc("POST /v1/heartbeat", a.receive)

	server := &http.Server{
		Addr:              envDefault("LISTEN_ADDR", ":8080"),
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      20 * time.Second,
		IdleTimeout:       60 * time.Second,
		ErrorLog:          log.New(io.Discard, "", 0),
	}

	interval := envDuration("FLUSH_INTERVAL_SECONDS", "60", time.Second)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	flusherDone := make(chan struct{})
	go func() {
		defer close(flusherDone)
		a.flush(ctx, interval)
	}()
	serverDone := make(chan error, 1)
	go func() {
		serverDone <- server.ListenAndServe()
	}()

	select {
	case err := <-serverDone:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Fatal("HTTP server failed to start or stopped unexpectedly")
		}
		stop()
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			log.Print("HTTP shutdown timed out")
			_ = server.Close()
		}
	}
	<-flusherDone
}
