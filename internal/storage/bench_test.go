package storage

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func logPayload(n int) []byte {
	var sb strings.Builder
	for i := 0; sb.Len() < n; i++ {
		fmt.Fprintf(&sb, "2026-01-01T00:00:%02dZ INFO http request id=%d status=200 path=/api/v1/items\n", i%60, i)
	}
	return []byte(sb.String()[:n])
}

func BenchmarkPut(b *testing.B) {
	s := open(b, b.TempDir(), false)
	data := logPayload(64 << 10)
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := s.Put(data, PutOptions{TTL: time.Hour}); err != nil {
			b.Fatal(err)
		}
	}
}

func benchGet(b *testing.B, cacheBytes int64) {
	s, err := Open(Options{Dir: b.TempDir(), CacheBytes: cacheBytes, MaxPasteBytes: 1 << 20})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(s.Close)
	data := logPayload(64 << 10)
	res, err := s.Put(data, PutOptions{TTL: time.Hour})
	if err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			c, err := s.Get(res.Key)
			if err != nil {
				b.Error(err)
				return
			}
			c.Release()
		}
	})
}

func BenchmarkGetCached(b *testing.B) { benchGet(b, 8<<20) }
func BenchmarkGetDisk(b *testing.B)   { benchGet(b, 0) }
