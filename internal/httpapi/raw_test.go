package httpapi

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ravensrc/ravenbin/internal/config"
)

func raw(c *config.Config) { c.RawOnly = true }

func TestRawRootAndRoutes(t *testing.T) {
	h := newHandler(t, raw)
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{"GET", "/", 302}, {"HEAD", "/", 302}, {"POST", "/", 405}, {"PUT", "/documents", 405},
		{"GET", "/static/app.css", 404}, {"HEAD", "/static/view.js", 404}, {"GET", "/static/theme.js?v=x", 404},
		{"GET", "/missing", 404}, {"GET", "/aaaaaaaaaaaa", 404}, {"GET", "/raw/aaaaaaaaaaaa", 404},
		{"GET", "/foo/bar", 404}, {"GET", "//", 404}, {"GET", "/a/../", 404}, {"GET", "/raw//x", 404},
		{"GET", "/raw/%2e%2e", 400}, {"GET", "/healthz", 200}, {"POST", "/documents", 400},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != tc.want || strings.Contains(w.Header().Get("Content-Type"), "html") || strings.Contains(w.Body.String(), "<") {
			t.Errorf("%s %s: %d %v %q", tc.method, tc.path, w.Code, w.Header(), w.Body)
		}
		if tc.want == 302 && (w.Body.Len() != 0 || w.Header().Get("Location") != "https://ravensrc.net" || w.Header().Get("Cache-Control") != "no-store") {
			t.Fatal(w)
		}
	}
}

func TestRawOnlyRoundTrip(t *testing.T) {
	ts := newServer(t, raw)
	body := "λ 🐦\r\n<html><script>alert(1)</script></html>\n\x00\xff"
	c := create(t, ts.URL, "/documents", body)
	for _, url := range []string{c.URL, ts.URL + "/raw/" + c.Key} {
		for _, method := range []string{"HEAD", "GET"} {
			res, out := do(t, method, url, "")
			if res.StatusCode != 200 || res.ContentLength != int64(len(body)) || res.Header.Get("Content-Type") != "text/plain; charset=utf-8" || res.Header.Get("X-Content-Type-Options") != "nosniff" || method == "HEAD" && out != "" || method == "GET" && out != body {
				t.Fatalf("%s %v %q", method, res, out)
			}
		}
	}
	if res, _ := do(t, "DELETE", ts.URL+"/documents/"+c.Key, "", "Authorization", "Bearer "+c.DeleteToken); res.StatusCode != 204 {
		t.Fatal(res.Status)
	}
	burn := create(t, ts.URL, "/documents?burn=true", body)
	for i, method := range []string{"HEAD", "GET", "GET"} {
		res, out := do(t, method, burn.URL, "")
		if res.StatusCode != []int{200, 200, 404}[i] || i == 0 && (out != "" || res.Header.Get("X-Burn-After-Read") != "true") || i == 1 && out != body {
			t.Fatal(res, out)
		}
	}
}

func TestRawErrors(t *testing.T) {
	var dir string
	ts := newServer(t, func(c *config.Config) { raw(c); c.MaxBodyBytes = 4; dir = c.DataDir })
	c := create(t, ts.URL, "/documents", "test")
	if err := os.Truncate(filepath.Join(dir, c.Key[:2], c.Key+".s2"), 1); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, url, body string
		want              int
	}{
		{"GET", c.URL, "", 500}, {"POST", ts.URL + "/documents", "12345", 413},
		{"POST", ts.URL + "/documents?burn=%zz", "test", 400}, {"POST", ts.URL + "/documents?burn=false&burn=true", "test", 400},
	} {
		res, out := do(t, tc.method, tc.url, tc.body)
		if res.StatusCode != tc.want || !json.Valid([]byte(out)) || strings.Contains(out, dir) || res.Header.Get("Content-Type") != "application/json" {
			t.Fatal(res, out)
		}
	}
	limited := newServer(t, func(c *config.Config) { raw(c); c.RateLimitBurst = 1; c.RateLimitRPS = 0.01; c.MaxStorageBytes = 1 })
	for _, want := range []int{507, 429} {
		res, out := do(t, "POST", limited.URL+"/documents", "x")
		if res.StatusCode != want || !json.Valid([]byte(out)) {
			t.Fatal(res, out)
		}
	}
}

func TestConcurrencyLimit(t *testing.T) {
	cfg := config.Default()
	cfg.RawOnly = true
	cfg.MaxConcurrent = 1
	s, err := New(cfg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.ui != nil {
		t.Fatal("UI initialized in raw mode")
	}
	s.transfers.Store(1)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest("POST", "/documents", strings.NewReader("busy")))
	if w.Code != 503 || !json.Valid(w.Body.Bytes()) {
		t.Fatal(w)
	}
}

func TestFrontendModes(t *testing.T) {
	for _, v := range []string{"", "false"} {
		cfg, err := config.FromEnv(func(k string) (string, bool) { return v, k == "RAW_ONLY" })
		if err != nil {
			t.Fatal(err)
		}
		h := newHandler(t, func(c *config.Config) { c.RawOnly = cfg.RawOnly })
		for _, p := range []string{"/", "/static/index.js", "/static/view.js", "/static/app.css"} {
			req := httptest.NewRequest("GET", p, nil)
			req.Header.Set("Accept-Encoding", "br, gzip")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != 200 || w.Header().Get("Content-Encoding") != "gzip" || w.Header().Get("Vary") != "Accept-Encoding" {
				t.Fatal(p, w.Header())
			}
			z, err := gzip.NewReader(w.Body)
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := io.ReadAll(z)
			z.Close()
			plain := httptest.NewRecorder()
			h.ServeHTTP(plain, httptest.NewRequest("GET", p, nil))
			if err != nil || !bytes.Equal(decoded, plain.Body.Bytes()) {
				t.Fatal("gzip mismatch", p, err)
			}
		}
	}
}
