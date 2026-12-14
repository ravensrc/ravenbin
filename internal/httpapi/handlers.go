package httpapi

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ravensrc/ravenbin/internal/config"
	"github.com/ravensrc/ravenbin/internal/storage"
)

const (
	immutableCache = "public, max-age=31536000, immutable"
	maxPooledBody  = 16 << 20
	maxPresize     = 1 << 20
)

var bodyPool = sync.Pool{New: func() any { return new(bytes.Buffer) }}

type createResponse struct {
	Key          string `json:"key"`
	URL          string `json:"url"`
	DeleteToken  string `json:"delete_token"`
	ExpiresAt    string `json:"expires_at"`
	Deduplicated bool   `json:"deduplicated,omitempty"`
}

type healthResponse struct {
	Status string `json:"status"`
	storage.Stats
	UptimeSeconds int64 `json:"uptime_seconds"`
}

func (s *Server) handleCreate(w http.ResponseWriter, r *http.Request) {
	if len(s.writeTokens) > 0 && !s.validWriteToken(bearerToken(r)) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="ravenbin"`)
		writeError(w, http.StatusUnauthorized, "a valid write token is required")
		return
	}
	// `curl --data-binary` labels bodies as form-urlencoded, so the content
	// type is not enforced and the body is never form-parsed. Multipart is
	// refused because it would be stored with its boundaries.
	ct := r.Header.Values("Content-Type")
	if len(ct) > 1 || len(ct) == 1 && strings.HasPrefix(strings.ToLower(strings.TrimSpace(ct[0])), "multipart/") {
		writeError(w, http.StatusUnsupportedMediaType, "send the text as the raw request body, not multipart")
		return
	}
	if ce := r.Header.Values("Content-Encoding"); len(ce) > 1 || len(ce) == 1 && !strings.EqualFold(ce[0], "identity") {
		writeError(w, http.StatusUnsupportedMediaType, "compressed request bodies are not supported")
		return
	}
	opts, err := s.uploadOptions(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	limit := s.cfg.MaxBodyBytes
	tooLarge := func() { writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("body exceeds %d bytes", limit)) }
	if r.ContentLength > limit {
		tooLarge()
		return
	}
	buf := bodyPool.Get().(*bytes.Buffer)
	defer func() {
		if buf.Cap() <= maxPooledBody {
			buf.Reset()
			bodyPool.Put(buf)
		}
	}()
	// Pre-size from the declared length, but never let a header alone reserve
	// much memory.
	if r.ContentLength > 0 {
		buf.Grow(int(min(r.ContentLength, maxPresize)) + bytes.MinRead)
	}
	if _, err := buf.ReadFrom(http.MaxBytesReader(w, r.Body, limit)); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			tooLarge()
		} else {
			writeError(w, http.StatusBadRequest, "could not read request body")
		}
		return
	}
	if buf.Len() == 0 {
		writeError(w, http.StatusBadRequest, "empty body")
		return
	}

	if r.Context().Err() != nil {
		return
	}
	res, err := s.store.Put(buf.Bytes(), opts)
	if errors.Is(err, storage.ErrFull) {
		writeError(w, http.StatusInsufficientStorage, "storage limit reached")
		return
	}
	if err != nil {
		s.internalError(w, "store paste", err)
		return
	}
	writeJSON(w, http.StatusOK, createResponse{
		Key:          res.Key,
		URL:          s.baseURL(r) + "/" + res.Key,
		DeleteToken:  res.DeleteToken,
		ExpiresAt:    res.ExpiresAt.UTC().Format(time.RFC3339),
		Deduplicated: res.Deduplicated,
	})
}

// uploadOptions reads headers first, then query parameters. Malformed values
// are rejected: a typo must not silently produce a non-burning paste.
func (s *Server) uploadOptions(r *http.Request) (storage.PutOptions, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return storage.PutOptions{}, errors.New("invalid query")
	}
	option := func(header, param string) (string, bool) {
		values := r.Header.Values(header)
		if len(values) == 0 {
			values = q[param]
		}
		if len(values) != 1 {
			// Repeated options must fail validation, just like an empty value.
			return "", len(values) > 0
		}
		return values[0], true
	}

	o := storage.PutOptions{TTL: s.cfg.DefaultTTL}
	if v, ok := option("X-Expire-After", "ttl"); ok {
		d, err := config.ParseDuration(v)
		if err != nil {
			return o, errors.New("invalid ttl: use a value such as 1h, 24h or 7d")
		}
		o.TTL = s.cfg.ClampTTL(d)
	}
	if v, ok := option("X-Burn-After-Read", "burn"); ok {
		burn, err := strconv.ParseBool(v)
		if err != nil {
			return o, errors.New("invalid burn flag: use true or false")
		}
		o.Burn = burn
	}
	return o, nil
}

func (s *Server) handleRaw(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !storage.ValidKey(key) {
		if r.Pattern == "GET /{key}" {
			writeError(w, http.StatusNotFound, "paste not found")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid key")
		return
	}
	if match := r.Header.Get("If-None-Match"); r.Method == http.MethodHead || match != "" {
		meta, err := s.store.Stat(key)
		if err != nil {
			writeError(w, http.StatusNotFound, "paste not found")
			return
		}
		if !meta.Burn && match != "" && etagMatches(match, etag(meta)) {
			setRawHeaders(w.Header(), meta)
			w.Header().Del("Content-Length")
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if r.Method == http.MethodHead {
			setRawHeaders(w.Header(), meta)
			return
		}
	}
	content, err := s.store.Get(key)
	if errors.Is(err, storage.ErrNotFound) {
		writeError(w, http.StatusNotFound, "paste not found")
		return
	}
	if err != nil {
		s.internalError(w, "read paste", err)
		return
	}
	defer content.Release()
	setRawHeaders(w.Header(), content.Meta)
	_, _ = w.Write(content.Data) // a client hang-up is not a server error
}

func setRawHeaders(h http.Header, m storage.Meta) {
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Content-Length", strconv.FormatInt(m.Size, 10))
	if m.Burn {
		h.Set("X-Burn-After-Read", "true")
		return
	}
	h.Set("ETag", etag(m))
	h.Set("Cache-Control", "private, no-cache")
}

func etag(m storage.Meta) string { return `"` + hex.EncodeToString(m.Hash[:16]) + `"` }

func etagMatches(header, tag string) bool {
	for v := range strings.SplitSeq(header, ",") {
		if v = strings.TrimPrefix(strings.TrimSpace(v), "W/"); v == tag || v == "*" {
			return true
		}
	}
	return false
}

func (s *Server) handleDelete(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !storage.ValidKey(key) {
		writeError(w, http.StatusBadRequest, "invalid key")
		return
	}
	token := bearerToken(r)
	if token == "" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="ravenbin"`)
		writeError(w, http.StatusUnauthorized, "delete token required")
		return
	}
	switch err := s.store.Delete(key, token); {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, storage.ErrNotFound):
		writeError(w, http.StatusNotFound, "paste not found")
	case errors.Is(err, storage.ErrForbidden):
		writeError(w, http.StatusForbidden, "invalid delete token")
	default:
		s.internalError(w, "delete paste", err)
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, healthResponse{
		Status:        "ok",
		Stats:         s.store.Stats(),
		UptimeSeconds: int64(time.Since(s.started).Seconds()),
	})
}

// baseURL prefers BASE_URL. Otherwise it echoes the request's Host, honouring
// X-Forwarded-Proto only from trusted proxies.
func (s *Server) baseURL(r *http.Request) string {
	if s.cfg.BaseURL != "" {
		return s.cfg.BaseURL
	}
	scheme := "http"
	if r.TLS != nil || (s.ips.Trusted(s.ips.Peer(r)) && r.Header.Get("X-Forwarded-Proto") == "https") {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

// validWriteToken compares hashes against every configured token so timing
// reveals neither which one matched nor its length.
func (s *Server) validWriteToken(token string) bool {
	sum := sha256.Sum256([]byte(token))
	ok := 0
	for i := range s.writeTokens {
		ok |= subtle.ConstantTimeCompare(sum[:], s.writeTokens[i][:])
	}
	return ok == 1 && token != ""
}

func bearerToken(r *http.Request) string {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}

func (s *Server) internalError(w http.ResponseWriter, what string, err error) {
	s.log.Error(what, "err", err)
	writeError(w, http.StatusInternalServerError, "internal error")
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, struct {
		Error string `json:"error"`
	}{msg})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
