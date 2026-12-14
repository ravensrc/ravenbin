package httpapi

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ravensrc/ravenbin/internal/config"
	"github.com/ravensrc/ravenbin/internal/storage"
)

func newServer(t testing.TB, edit func(*config.Config)) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(newHandler(t, edit))
	t.Cleanup(ts.Close)
	return ts
}

func newHandler(t testing.TB, edit func(*config.Config)) http.Handler {
	t.Helper()
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.RateLimitRPS = 0
	if edit != nil {
		edit(&cfg)
	}
	store, err := storage.Open(storage.Options{
		Dir: cfg.DataDir, MaxStorageBytes: cfg.MaxStorageBytes, CacheBytes: cfg.CacheSizeMB << 20,
		MaxPasteBytes: int(cfg.MaxBodyBytes), Deduplicate: cfg.Deduplicate,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	s, err := New(cfg, store, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s.Handler()
}

func do(t testing.TB, method, url, body string, headers ...string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res, string(b)
}

func create(t testing.TB, base, path, body string, headers ...string) createResponse {
	t.Helper()
	res, out := do(t, "POST", base+path, body, headers...)
	if res.StatusCode != 200 {
		t.Fatalf("create: %d %s", res.StatusCode, out)
	}
	var c createResponse
	if err := json.Unmarshal([]byte(out), &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestRoundTrip(t *testing.T) {
	ts := newServer(t, nil)
	// The content type curl --data-binary sends by default; the body contains
	// characters that form parsing would mangle.
	body := "a=1&b=%zz+c\r\nERROR ünïcode <script>alert(1)</script>\n"
	c := create(t, ts.URL, "/documents", body, "Content-Type", "application/x-www-form-urlencoded")
	if c.URL != ts.URL+"/"+c.Key || c.DeleteToken == "" {
		t.Fatalf("bad response: %+v", c)
	}
	exp, err := time.Parse(time.RFC3339, c.ExpiresAt)
	if err != nil || time.Until(exp) < 167*time.Hour {
		t.Fatalf("bad expiry %q", c.ExpiresAt)
	}

	res, got := do(t, "GET", ts.URL+"/raw/"+c.Key, "")
	if res.StatusCode != 200 || got != body {
		t.Fatalf("raw: %d %q", res.StatusCode, got)
	}
	if ct := res.Header.Get("Content-Type"); ct != "text/plain; charset=utf-8" {
		t.Fatal(ct)
	}
	tag := res.Header.Get("ETag")
	if tag == "" || res.Header.Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("cache headers: %v", res.Header)
	}
	if res, got := do(t, "GET", ts.URL+"/raw/"+c.Key, "", "If-None-Match", tag); res.StatusCode != 304 || got != "" {
		t.Fatalf("conditional get: %d", res.StatusCode)
	}

	res, page := do(t, "GET", ts.URL+"/"+c.Key, "")
	if res.StatusCode != 200 || !strings.Contains(page, `data-key="`+c.Key+`"`) || strings.Contains(page, "alert(1)") {
		t.Fatalf("view: %d %s", res.StatusCode, page)
	}
}

func TestSecurityHeadersEverywhere(t *testing.T) {
	ts := newServer(t, nil)
	for _, p := range []string{"/", "/healthz", "/static/view.js", "/raw/aaaaaaaaaaaa", "/aaaaaaaaaaaa", "/no/such/route"} {
		res, _ := do(t, "GET", ts.URL+p, "")
		for h, want := range map[string]string{
			"X-Content-Type-Options":  "nosniff",
			"X-Frame-Options":         "DENY",
			"Referrer-Policy":         "no-referrer",
			"Content-Security-Policy": csp,
		} {
			if got := res.Header.Get(h); got != want {
				t.Errorf("%s: %s = %q", p, h, got)
			}
		}
	}
}

func TestStaticAndIndex(t *testing.T) {
	ts := newServer(t, nil)
	if res, body := do(t, "GET", ts.URL+"/", ""); res.StatusCode != 200 || !strings.Contains(body, `<textarea`) {
		t.Fatal(res.StatusCode, body)
	}
	for name, prefix := range map[string]string{"app.css": "text/css", "view.js": "text/javascript", "theme.js": "text/javascript"} {
		res, body := do(t, "GET", ts.URL+"/static/"+name, "")
		if res.StatusCode != 200 || body == "" || !strings.HasPrefix(res.Header.Get("Content-Type"), prefix) {
			t.Errorf("%s: %d %s", name, res.StatusCode, res.Header.Get("Content-Type"))
		}
	}
	res, body := do(t, "GET", ts.URL+"/healthz", "")
	if res.StatusCode != 200 || !strings.Contains(body, `"status":"ok"`) || !strings.Contains(body, `"active_pastes":0`) {
		t.Fatal(res.StatusCode, body)
	}
}

func TestBurnAfterRead(t *testing.T) {
	ts := newServer(t, nil)
	c := create(t, ts.URL, "/documents?burn=true", "one time")

	// Neither the viewer page nor HEAD consumes it.
	if res, page := do(t, "GET", ts.URL+"/"+c.Key, ""); res.StatusCode != 200 || strings.Contains(page, "one time") {
		t.Fatal(res.StatusCode)
	}
	if res, _ := do(t, "HEAD", ts.URL+"/raw/"+c.Key, ""); res.StatusCode != 200 || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatal(res.StatusCode, res.Header)
	}

	var ok, gone atomic.Int32
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := http.Get(ts.URL + "/raw/" + c.Key)
			if err != nil {
				t.Error(err)
				return
			}
			defer res.Body.Close()
			b, _ := io.ReadAll(res.Body)
			switch {
			case res.StatusCode == 200 && string(b) == "one time" && res.Header.Get("ETag") == "" &&
				res.Header.Get("Cache-Control") == "no-store":
				ok.Add(1)
			case res.StatusCode == 404:
				gone.Add(1)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 1 || gone.Load() != 31 {
		t.Fatalf("ok=%d gone=%d", ok.Load(), gone.Load())
	}
}

func TestTTLModifiers(t *testing.T) {
	ts := newServer(t, nil)
	expiresIn := func(c createResponse) time.Duration {
		at, _ := time.Parse(time.RFC3339, c.ExpiresAt)
		return time.Until(at).Round(time.Minute)
	}
	for _, tc := range []struct {
		path, header string
		want         time.Duration
	}{
		{"/documents?ttl=1h", "", time.Hour},
		{"/documents?ttl=1s", "", 5 * time.Minute},
		{"/documents?ttl=365d", "", 720 * time.Hour},
		{"/documents?ttl=1h", "24h", 24 * time.Hour}, // header wins
	} {
		var h []string
		if tc.header != "" {
			h = []string{"X-Expire-After", tc.header}
		}
		if got := expiresIn(create(t, ts.URL, tc.path, tc.path+tc.header, h...)); got != tc.want {
			t.Errorf("%s %s: %v", tc.path, tc.header, got)
		}
	}
	for _, p := range []string{"/documents?ttl=soon", "/documents?ttl=", "/documents?burn=ture", "/documents?burn="} {
		if res, _ := do(t, "POST", ts.URL+p, "x"); res.StatusCode != 400 {
			t.Errorf("%s: %d", p, res.StatusCode)
		}
	}
}

func TestTTLExpiry(t *testing.T) {
	ts := newServer(t, func(c *config.Config) { c.MinTTL = 50 * time.Millisecond })
	c := create(t, ts.URL, "/documents?ttl=100ms", "short")
	time.Sleep(200 * time.Millisecond)
	for _, p := range []string{"/raw/" + c.Key, "/" + c.Key} {
		if res, _ := do(t, "GET", ts.URL+p, ""); res.StatusCode != 404 {
			t.Errorf("%s: %d", p, res.StatusCode)
		}
	}
}

func TestPathTraversalRejected(t *testing.T) {
	ts := newServer(t, nil)
	for _, key := range []string{
		"..%2F..%2F..%2Fetc%2Fpasswd", "%2e%2e%2f%2e%2e%2fetc", "....%5C....%5Cwin",
		"abcdefgh%00", "short", strings.Repeat("a", 25), "abcd.efgh",
	} {
		if res, body := do(t, "GET", ts.URL+"/raw/"+key, ""); res.StatusCode != 400 || strings.Contains(body, "root:") {
			t.Errorf("GET %s: %d %s", key, res.StatusCode, body)
		}
		if res, _ := do(t, "DELETE", ts.URL+"/documents/"+key, "", "Authorization", "Bearer x"); res.StatusCode != 400 {
			t.Errorf("DELETE %s: %d", key, res.StatusCode)
		}
		if res, _ := do(t, "GET", ts.URL+"/"+key, ""); res.StatusCode != 404 {
			t.Errorf("view %s: %d", key, res.StatusCode)
		}
	}
}

func TestUploadLimits(t *testing.T) {
	ts := newServer(t, func(c *config.Config) { c.MaxBodyBytes = 1024 })
	big := strings.Repeat("x", 1025)
	if res, _ := do(t, "POST", ts.URL+"/documents", big); res.StatusCode != 413 {
		t.Fatal("declared length:", res.StatusCode)
	}
	// Unknown length forces the MaxBytesReader path.
	req, _ := http.NewRequest("POST", ts.URL+"/documents", io.MultiReader(strings.NewReader(big)))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 413 {
		t.Fatal("chunked:", res.StatusCode)
	}
	create(t, ts.URL, "/documents", strings.Repeat("x", 1024))
	for _, tc := range []struct {
		body, header, value string
		want                int
	}{
		{"", "Content-Type", "text/plain", 400},
		{"x", "Content-Type", "multipart/form-data; boundary=a", 415},
		{"x", "Content-Encoding", "gzip", 415},
	} {
		if res, _ := do(t, "POST", ts.URL+"/documents", tc.body, tc.header, tc.value); res.StatusCode != tc.want {
			t.Errorf("%s %s: %d", tc.header, tc.value, res.StatusCode)
		}
	}
}

func TestDelete(t *testing.T) {
	ts := newServer(t, nil)
	c := create(t, ts.URL, "/documents", "delete me")
	url := ts.URL + "/documents/" + c.Key
	for _, tc := range []struct {
		auth string
		want int
	}{
		{"", 401},
		{"Basic abc", 401},
		{"Bearer nope", 403},
		{"Bearer " + c.DeleteToken, 204},
		{"Bearer " + c.DeleteToken, 404},
	} {
		if res, _ := do(t, "DELETE", url, "", "Authorization", tc.auth); res.StatusCode != tc.want {
			t.Errorf("%q: %d want %d", tc.auth, res.StatusCode, tc.want)
		}
	}
	if res, _ := do(t, "GET", ts.URL+"/raw/"+c.Key, ""); res.StatusCode != 404 {
		t.Fatal("still readable")
	}
}

func TestWriteTokens(t *testing.T) {
	ts := newServer(t, func(c *config.Config) { c.WriteTokens = []string{"alpha", "bravo"} })
	for _, auth := range []string{"", "Bearer ", "Bearer alph", "Bearer alphaa", "alpha"} {
		if res, _ := do(t, "POST", ts.URL+"/documents", "x", "Authorization", auth); res.StatusCode != 401 {
			t.Errorf("%q: %d", auth, res.StatusCode)
		}
	}
	c := create(t, ts.URL, "/documents", "x", "Authorization", "Bearer bravo")
	if res, _ := do(t, "GET", ts.URL+"/raw/"+c.Key, ""); res.StatusCode != 200 {
		t.Fatal("reads must stay public")
	}
}

func TestRateLimiting(t *testing.T) {
	limit := func(c *config.Config) { c.RateLimitRPS, c.RateLimitBurst = 0.001, 2 }

	t.Run("spoofed header ignored", func(t *testing.T) {
		ts := newServer(t, limit)
		var codes []int
		for _, ip := range []string{"1.1.1.1", "2.2.2.2", "3.3.3.3"} {
			res, _ := do(t, "POST", ts.URL+"/documents", ip, "X-Forwarded-For", ip, "CF-Connecting-IP", ip)
			codes = append(codes, res.StatusCode)
			if res.StatusCode == 429 && res.Header.Get("Retry-After") == "" {
				t.Error("missing Retry-After")
			}
		}
		if codes[0] != 200 || codes[1] != 200 || codes[2] != 429 {
			t.Fatal(codes)
		}
		if res, _ := do(t, "GET", ts.URL+"/healthz", ""); res.StatusCode != 200 {
			t.Fatal("healthz must not be limited")
		}
	})

	t.Run("trusted proxy", func(t *testing.T) {
		ts := newServer(t, func(c *config.Config) {
			limit(c)
			c.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")}
		})
		for _, ip := range []string{"1.1.1.1", "2.2.2.2", "3.3.3.3"} {
			if res, _ := do(t, "POST", ts.URL+"/documents", ip, "X-Forwarded-For", ip); res.StatusCode != 200 {
				t.Fatal(ip, res.StatusCode)
			}
		}
	})
}

func TestDeduplication(t *testing.T) {
	ts := newServer(t, nil)
	a := create(t, ts.URL, "/documents", "dup")
	b := create(t, ts.URL, "/documents", "dup")
	if a.Key != b.Key || !b.Deduplicated || b.DeleteToken != "" {
		t.Fatalf("%+v %+v", a, b)
	}
}

func TestBaseURL(t *testing.T) {
	ts := newServer(t, func(c *config.Config) { c.BaseURL = "https://paste.example.com" })
	c := create(t, ts.URL, "/documents", "x")
	if c.URL != "https://paste.example.com/"+c.Key {
		t.Fatal(c.URL)
	}
}
