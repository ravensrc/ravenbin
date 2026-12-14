// Package httpapi implements ravenbin's HTTP API and embedded web UI.
package httpapi

import (
	"crypto/sha256"
	"log/slog"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ravensrc/ravenbin/internal/config"
	"github.com/ravensrc/ravenbin/internal/ratelimit"
	"github.com/ravensrc/ravenbin/internal/storage"
)

// base-uri and form-action do not fall back to default-src, so they are set
// explicitly.
const csp = "default-src 'none'; base-uri 'none'; form-action 'none'; " +
	"style-src 'self' 'unsafe-inline'; script-src 'self'; " +
	"img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'"

// Server wires the store, the rate limiter and the embedded assets together.
type Server struct {
	cfg         config.Config
	store       *storage.Store
	log         *slog.Logger
	ips         ratelimit.IPResolver
	limiter     *ratelimit.Limiter
	ui          *ui
	transfers   atomic.Int64
	writeTokens [][sha256.Size]byte
	started     time.Time
}

// New builds a Server. Call Close when done.
func New(cfg config.Config, store *storage.Store, log *slog.Logger) (*Server, error) {
	if log == nil {
		log = slog.Default()
	}
	s := &Server{
		cfg:     cfg,
		store:   store,
		log:     log,
		ips:     ratelimit.NewIPResolver(cfg.TrustedProxies),
		limiter: ratelimit.NewBounded(cfg.RateLimitRPS, cfg.RateLimitBurst, cfg.RateLimitClients),
		started: time.Now(),
	}
	if !cfg.RawOnly {
		u, err := s.loadUI()
		if err != nil {
			s.Close()
			return nil, err
		}
		s.ui = u
	}
	for _, t := range cfg.WriteTokens {
		s.writeTokens = append(s.writeTokens, sha256.Sum256([]byte(t)))
	}
	return s, nil
}

// Close releases background resources (not the store).
func (s *Server) Close() { s.limiter.Close() }

// HTTPServer returns an http.Server with hardened timeouts.
func (s *Server) HTTPServer() *http.Server {
	return &http.Server{
		Addr:              s.cfg.ListenAddr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
		ErrorLog:          slog.NewLogLogger(s.log.Handler(), slog.LevelWarn),
	}
}

// Handler returns the routed handler with security headers on every response.
// Static assets, /healthz and the raw-only redirect are exempt from rate limiting.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /documents", s.limited(s.withSlot(s.handleCreate)))
	mux.HandleFunc("DELETE /documents/{key}", s.limited(s.handleDelete))
	mux.HandleFunc("GET /raw/{key}", s.limited(s.withSlot(s.handleRaw)))
	mux.HandleFunc("GET /healthz", s.handleHealth)
	if s.cfg.RawOnly {
		mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "https://ravensrc.net")
			w.WriteHeader(http.StatusFound)
		})
		mux.HandleFunc("GET /{key}", s.limited(s.withSlot(s.handleRaw)))
	} else {
		mux.HandleFunc("GET /static/{file}", s.handleStatic)
		mux.HandleFunc("GET /{$}", s.limited(s.handleIndex))
		mux.HandleFunc("GET /{key}", s.limited(s.handleView))
	}
	return s.secured(mux)
}

func (s *Server) secured(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", csp)
		h.Set("Cache-Control", "no-store") // handlers opt in to caching
		// ServeMux otherwise generates an HTML redirect for unclean paths.
		if s.cfg.RawOnly {
			p := r.URL.EscapedPath()
			if !strings.HasPrefix(p, "/") || path.Clean(p) != p {
				http.NotFound(w, r)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) limited(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.RateLimitRPS > 0 && !s.limiter.Allow(s.ips.ClientIP(r)) {
			w.Header().Set("Retry-After", strconv.Itoa(s.limiter.RetryAfter()))
			writeError(w, http.StatusTooManyRequests, "rate limit exceeded")
			return
		}
		next(w, r)
	}
}

func (s *Server) withSlot(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.MaxConcurrent > 0 && r.Method != http.MethodHead {
			if s.transfers.Add(1) > int64(s.cfg.MaxConcurrent) {
				s.transfers.Add(-1)
				w.Header().Set("Retry-After", "1")
				writeError(w, http.StatusServiceUnavailable, "server busy")
				return
			}
			defer s.transfers.Add(-1)
		}
		next(w, r)
	}
}
