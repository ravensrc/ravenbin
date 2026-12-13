package httpapi

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"html/template"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"time"

	"github.com/ravensrc/ravenbin/internal/storage"
)

//go:embed templates/*.html static/*
var assets embed.FS

type ui struct {
	tmpl    *template.Template
	static  map[string][]byte
	version string // content hash used to bust static caches
}

func loadUI() (*ui, error) {
	tmpl, err := template.ParseFS(assets, "templates/*.html")
	if err != nil {
		return nil, fmt.Errorf("parse templates: %w", err)
	}
	u := &ui{tmpl: tmpl, static: map[string][]byte{}}
	entries, err := fs.ReadDir(assets, "static")
	if err != nil {
		return nil, err
	}
	sum := sha256.New()
	for _, e := range entries {
		b, err := assets.ReadFile(path.Join("static", e.Name()))
		if err != nil {
			return nil, err
		}
		u.static[e.Name()] = b
		sum.Write(b)
	}
	u.version = hex.EncodeToString(sum.Sum(nil)[:8])
	return u, nil
}

type ttlOption struct {
	Value, Label string
	Selected     bool
}

type indexData struct {
	Version      string
	TTLs         []ttlOption
	MaxBytes     int64
	AuthRequired bool
}

type viewData struct {
	Version   string
	Key       string
	ExpiresAt string
	Size      int64
	Burn      bool
}

type errorData struct {
	Version string
	Title   string
	Message string
}

func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("file")
	body, ok := s.ui.static[name] // map lookup only: no filesystem access
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", mime.TypeByExtension(path.Ext(name)))
	if r.URL.Query().Get("v") == s.ui.version {
		w.Header().Set("Cache-Control", immutableCache)
	}
	_, _ = w.Write(body)
}

func (s *Server) handleIndex(w http.ResponseWriter, _ *http.Request) {
	s.render(w, http.StatusOK, "index.html", indexData{
		Version:      s.ui.version,
		TTLs:         s.ttlOptions(),
		MaxBytes:     s.cfg.MaxBodyBytes,
		AuthRequired: len(s.writeTokens) > 0,
	})
}

// handleView renders the viewer shell from metadata only. The script fetches
// the text from /raw, so link previewers cannot burn a paste by loading this.
func (s *Server) handleView(w http.ResponseWriter, r *http.Request) {
	meta, err := s.store.Stat(r.PathValue("key"))
	if err != nil {
		s.render(w, http.StatusNotFound, "error.html", errorData{
			Version: s.ui.version,
			Title:   "Paste not found",
			Message: "It may have expired, been deleted, or already been read once.",
		})
		return
	}
	s.render(w, http.StatusOK, "view.html", viewFor(s.ui.version, meta))
}

func viewFor(version string, m storage.Meta) viewData {
	return viewData{
		Version:   version,
		Key:       m.Key,
		ExpiresAt: m.ExpiresAt.UTC().Format(time.RFC3339),
		Size:      m.Size,
		Burn:      m.Burn,
	}
}

func (s *Server) render(w http.ResponseWriter, status int, name string, data any) {
	var buf bytes.Buffer
	if err := s.ui.tmpl.ExecuteTemplate(&buf, name, data); err != nil {
		s.internalError(w, "render "+name, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// ttlOptions lists the presets allowed by the configured bounds, plus the
// default.
func (s *Server) ttlOptions() []ttlOption {
	const day = 24 * time.Hour
	presets := []time.Duration{5 * time.Minute, time.Hour, day, 7 * day, 30 * day}
	var out []ttlOption
	added := false
	add := func(d time.Duration) {
		out = append(out, ttlOption{Value: d.String(), Label: humanDuration(d), Selected: d == s.cfg.DefaultTTL})
	}
	for _, d := range presets {
		if !added && s.cfg.DefaultTTL <= d {
			if s.cfg.DefaultTTL < d {
				add(s.cfg.DefaultTTL)
			}
			added = true
		}
		if d >= s.cfg.MinTTL && d <= s.cfg.MaxTTL {
			add(d)
		}
	}
	if !added {
		add(s.cfg.DefaultTTL)
	}
	return out
}

func humanDuration(d time.Duration) string {
	unit := func(n time.Duration, name string) string {
		if n == 1 {
			return "1 " + name
		}
		return fmt.Sprintf("%d %ss", n, name)
	}
	switch {
	case d%(24*time.Hour) == 0:
		return unit(d/(24*time.Hour), "day")
	case d%time.Hour == 0:
		return unit(d/time.Hour, "hour")
	case d%time.Minute == 0:
		return unit(d/time.Minute, "minute")
	}
	return d.String()
}
