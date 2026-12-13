package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ravensrc/ravenbin/internal/config"
)

// discard is a ResponseWriter that does not buffer the body, so the numbers
// reflect the server rather than httptest.ResponseRecorder.
type discard struct {
	h      http.Header
	status int
}

func (d *discard) Header() http.Header         { return d.h }
func (d *discard) WriteHeader(s int)           { d.status = s }
func (d *discard) Write(p []byte) (int, error) { return len(p), nil }

func benchBody() string {
	var sb strings.Builder
	for i := 0; sb.Len() < 64<<10; i++ {
		fmt.Fprintf(&sb, "2026-01-01T00:00:%02dZ WARN upstream slow id=%d latency=512ms\n", i%60, i)
	}
	return sb.String()
}

func BenchmarkUpload(b *testing.B) {
	h := newHandler(b, func(c *config.Config) { c.Deduplicate = false })
	body := benchBody()
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			w := &discard{h: http.Header{}}
			h.ServeHTTP(w, httptest.NewRequest("POST", "/documents", strings.NewReader(body)))
			if w.status != 200 {
				b.Error("status", w.status)
				return
			}
		}
	})
}

func BenchmarkRawRead(b *testing.B) {
	h := newHandler(b, nil)
	body := benchBody()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/documents", strings.NewReader(body)))
	var c createResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &c); err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		req := httptest.NewRequest("GET", "/raw/"+c.Key, nil)
		for pb.Next() {
			w := &discard{h: http.Header{}}
			h.ServeHTTP(w, req.Clone(req.Context()))
		}
	})
}
