package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func BenchmarkPages(b *testing.B) {
	h := newHandler(b, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/documents", strings.NewReader(benchBody())))
	var paste createResponse
	if err := json.Unmarshal(w.Body.Bytes(), &paste); err != nil {
		b.Fatal(err)
	}
	for name, path := range map[string]string{"Index": "/", "Viewer": "/" + paste.Key} {
		b.Run(name, func(b *testing.B) {
			req := httptest.NewRequest("GET", path, nil)
			b.ReportAllocs()
			for b.Loop() {
				h.ServeHTTP(&discard{h: http.Header{}}, req)
			}
		})
	}
}
