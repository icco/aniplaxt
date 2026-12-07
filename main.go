// Command aniplaxt receives Plex webhooks and records what was watched on
// AniList.
package main

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"go.icco.me/aniplaxt/anilist"
	"go.icco.me/aniplaxt/mapping"
	"go.icco.me/aniplaxt/plex"
	"go.icco.me/aniplaxt/syncer"
	"go.icco.me/gutil/logging"
	"go.icco.me/gutil/render"
	"go.uber.org/zap"
)

const (
	service = "aniplaxt"
	// jobTimeout leaves room to wait out AniList rate limits.
	jobTimeout = 5 * time.Minute
	queueSize  = 256
	// drainTimeout is how long shutdown waits for queued events to sync.
	drainTimeout = 20 * time.Second
)

type config struct {
	port     string
	secret   string
	tokens   map[string]string
	mappings string
	cache    string
	plexURL  string
	plexTok  string
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func loadConfig(getenv func(string) string) (config, error) {
	c := config{
		port:     getenv("PORT"),
		secret:   getenv("WEBHOOK_SECRET"),
		mappings: getenv("MAPPINGS_FILE"),
		cache:    getenv("CACHE_FILE"),
		plexURL:  getenv("PLEX_URL"),
		plexTok:  getenv("PLEX_TOKEN"),
	}
	if c.port == "" {
		c.port = "8080"
	}
	if c.mappings == "" {
		c.mappings = "/config/custom_mappings.yaml"
	}
	if c.cache == "" {
		c.cache = "/data/search-cache.json"
	}
	if c.secret == "" {
		return c, errors.New("WEBHOOK_SECRET must be set")
	}
	if (c.plexURL == "") != (c.plexTok == "") {
		return c, errors.New("PLEX_URL and PLEX_TOKEN must be set together")
	}
	tokens, err := parseTokens(getenv("ANILIST_TOKENS"))
	if err != nil {
		return c, err
	}
	c.tokens = tokens
	return c, nil
}

// parseTokens reads "plexuser=token,plexuser=token" into a map keyed by
// lowercase Plex account name.
func parseTokens(s string) (map[string]string, error) {
	tokens := map[string]string{}
	for _, pair := range strings.Split(s, ",") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		user, token, ok := strings.Cut(pair, "=")
		user, token = strings.TrimSpace(user), strings.TrimSpace(token)
		if !ok || user == "" || token == "" {
			return nil, errors.New("ANILIST_TOKENS entries must look like plexuser=token")
		}
		tokens[strings.ToLower(user)] = token
	}
	if len(tokens) == 0 {
		return nil, errors.New("ANILIST_TOKENS must name at least one plexuser=token")
	}
	return tokens, nil
}

// tokenExpiry reads the expiry time from an AniList JWT without verifying it.
func tokenExpiry(token string) (time.Time, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return time.Time{}, errors.New("token is not a JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, fmt.Errorf("decode token: %w", err)
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return time.Time{}, fmt.Errorf("decode token claims: %w", err)
	}
	if claims.Exp == 0 {
		return time.Time{}, errors.New("token has no expiry")
	}
	return time.Unix(claims.Exp, 0), nil
}

func warnExpiry(log *zap.SugaredLogger, tokens map[string]string, now time.Time) {
	for user, token := range tokens {
		exp, err := tokenExpiry(token)
		switch {
		case err != nil:
			log.Warnw("could not read anilist token expiry", "account", user, zap.Error(err))
		case exp.Before(now):
			log.Errorw("anilist token has expired", "account", user, "expired", exp)
		case exp.Before(now.Add(30 * 24 * time.Hour)):
			log.Warnw("anilist token expires soon", "account", user, "expires", exp)
		}
	}
}

// reloader returns the mapping table, reading the file again when it changes
// on disk.
type reloader struct {
	mu    sync.Mutex
	path  string
	stamp time.Time
	size  int64
	table *mapping.Table
	log   *zap.SugaredLogger
}

func (r *reloader) get() (*mapping.Table, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	info, err := os.Stat(r.path)
	if err != nil {
		return nil, fmt.Errorf("stat mappings: %w", err)
	}
	if r.table != nil && info.ModTime().Equal(r.stamp) && info.Size() == r.size {
		return r.table, nil
	}
	table, err := mapping.Load(r.path)
	if err != nil {
		if r.table == nil {
			return nil, err
		}
		r.log.Errorw("keeping previous mappings, reload failed", zap.Error(err))
		return r.table, nil
	}
	r.table, r.stamp, r.size = table, info.ModTime(), info.Size()
	r.log.Infow("loaded mappings", "path", r.path, "keys", table.Len())
	return table, nil
}

type handler interface {
	Handle(ctx context.Context, e *plex.Event) error
}

// worker applies events one at a time so AniList sees a slow, steady client.
// Once stopping is closed it finishes what is queued and returns.
func worker(ctx context.Context, log *zap.SugaredLogger, h handler, queue <-chan *plex.Event, stopping <-chan struct{}) {
	handle := func(e *plex.Event) {
		jobCtx, cancel := context.WithTimeout(ctx, jobTimeout)
		defer cancel()
		if err := h.Handle(jobCtx, e); err != nil {
			log.Errorw("could not sync event", "event", e.Event, "account", e.Account.Title, zap.Error(err))
		}
	}
	for {
		select {
		case e := <-queue:
			handle(e)
		case <-stopping:
			for {
				select {
				case e := <-queue:
					handle(e)
				default:
					return
				}
			}
		}
	}
}

type authorized struct{}

// hideSecret checks the secret in a webhook path and takes it out of the
// request, so that nothing downstream can log it.
func hideSecret(secret string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got, ok := strings.CutPrefix(r.URL.Path, "/webhook/")
			if !ok {
				next.ServeHTTP(w, r)
				return
			}
			if subtle.ConstantTimeCompare([]byte(got), []byte(secret)) != 1 {
				http.Error(w, "not found", http.StatusNotFound)
				return
			}
			r = r.Clone(context.WithValue(r.Context(), authorized{}, true))
			r.URL.Path, r.URL.RawPath, r.RequestURI = "/webhook", "", "/webhook"
			next.ServeHTTP(w, r)
		})
	}
}

func router(log *zap.SugaredLogger, secret string, queue chan<- *plex.Event) http.Handler {
	r := chi.NewRouter()
	r.Use(hideSecret(secret))
	r.Use(logging.Middleware(log.Desugar()))

	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		render.JSON(log, w, http.StatusOK, map[string]string{"status": "ok"})
	})

	r.Post("/webhook", func(w http.ResponseWriter, req *http.Request) {
		l := logging.FromContext(req.Context())
		if req.Context().Value(authorized{}) == nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		e, err := plex.ParseWebhook(w, req)
		if err != nil {
			l.Warnw("bad webhook", zap.Error(err))
			http.Error(w, "bad webhook payload", http.StatusBadRequest)
			return
		}
		if e.Event != plex.EventScrobble && e.Event != plex.EventRate {
			render.JSON(l, w, http.StatusOK, map[string]string{"status": "ignored"})
			return
		}
		select {
		case queue <- e:
			render.JSON(l, w, http.StatusAccepted, map[string]string{"status": "queued"})
		default:
			l.Errorw("queue is full, dropping event", "event", e.Event, "account", e.Account.Title)
			http.Error(w, "queue full", http.StatusServiceUnavailable)
		}
	})

	return r
}

func run() error {
	log := logging.Must(logging.NewLogger(service))
	defer logging.Sync(log)

	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		return err
	}
	warnExpiry(log, cfg.tokens, time.Now())

	mappings := &reloader{path: cfg.mappings, log: log}
	if _, err := mappings.get(); err != nil {
		return err
	}
	cache, err := syncer.OpenCache(cfg.cache)
	if err != nil {
		return err
	}

	s := &syncer.Syncer{
		Log:      log,
		AniList:  anilist.NewClient(),
		Mappings: mappings.get,
		Cache:    cache,
		Tokens:   cfg.tokens,
	}
	if cfg.plexURL != "" {
		s.Plex = &plex.Client{BaseURL: cfg.plexURL, Token: cfg.plexTok, HTTP: &http.Client{Timeout: 30 * time.Second}}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	queue := make(chan *plex.Event, queueSize)
	stopping := make(chan struct{})
	workCtx, cancelWork := context.WithCancel(context.Background())
	defer cancelWork()
	done := make(chan struct{})
	go func() {
		defer close(done)
		worker(workCtx, log, s, queue, stopping)
	}()

	srv := &http.Server{
		Addr:              ":" + cfg.port,
		Handler:           router(log, cfg.secret, queue),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	serveErr := make(chan error, 1)
	go func() {
		log.Infow("http server starting", "addr", srv.Addr, "accounts", len(cfg.tokens))
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
	}()

	select {
	case err := <-serveErr:
		return fmt.Errorf("http server: %w", err)
	case <-ctx.Done():
	}
	log.Info("shutting down")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Errorw("http shutdown", zap.Error(err))
	}

	close(stopping)
	select {
	case <-done:
	case <-time.After(drainTimeout):
		log.Warn("giving up on queued events")
		cancelWork()
		<-done
	}
	return nil
}
