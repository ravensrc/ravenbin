package httpapi

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ravensrc/ravenbin/internal/config"
)

// Run against an isolated loopback server with keep-alive and real disk writes.
func TestLoad(t *testing.T) {
	if os.Getenv("RAVENBIN_BENCH") != "1" {
		t.Skip("opt-in load test")
	}
	cfg, err := config.FromEnv(func(k string) (string, bool) { return os.Getenv(k), k == "RAW_ONLY" })
	if err != nil {
		t.Fatal(err)
	}
	ts := newServer(t, func(c *config.Config) {
		cfg.DataDir = c.DataDir
		cfg.RateLimitRPS = 0
		cfg.Deduplicate = false
		*c = cfg
	})
	body := benchBody()
	c := create(t, ts.URL, "/documents", body)
	const workers = 8
	client := ts.Client()
	client.Timeout = 10 * time.Second
	client.Transport.(*http.Transport).MaxIdleConnsPerHost = workers
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	for _, test := range []struct {
		method, path string
		count        int
	}{
		{"GET", "/", 2000}, {"GET", "/" + c.Key, 2000}, {"GET", "/raw/" + c.Key, 2000}, {"POST", "/documents", 400},
	} {
		if cfg.RawOnly && test.path == "/" {
			continue
		}
		request := func() error {
			var data io.Reader
			if test.method == "POST" {
				data = strings.NewReader(body)
			}
			req, err := http.NewRequest(test.method, ts.URL+test.path, data)
			if err != nil {
				return err
			}
			res, err := client.Do(req)
			if err != nil {
				return err
			}
			defer res.Body.Close()
			n, err := io.Copy(io.Discard, res.Body)
			if res.StatusCode != 200 || n == 0 {
				return fmt.Errorf("HTTP %d (%d bytes)", res.StatusCode, n)
			}
			return err
		}
		for range 16 {
			if err := request(); err != nil {
				t.Fatal(err)
			}
		}
		times := make([]time.Duration, test.count)
		start := time.Now()
		var wg sync.WaitGroup
		for i := range workers {
			wg.Go(func() {
				for j := i; j < len(times); j += workers {
					at := time.Now()
					if err := request(); err != nil {
						t.Error(err)
						return
					}
					times[j] = time.Since(at)
				}
			})
		}
		wg.Wait()
		elapsed := time.Since(start)
		slices.Sort(times)
		t.Logf("%s %s %.0f req/s p50 %s p95 %s p99 %s", test.method, test.path, float64(len(times))/elapsed.Seconds(), times[len(times)/2], times[len(times)*95/100], times[len(times)*99/100])
	}
}
