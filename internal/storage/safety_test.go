package storage

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCollisionAndReload(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, false)
	keys := []string{"Ab123456", "Ab123456", "ab789012", "ab999999"}
	s.generateKey = func() (string, error) { key := keys[0]; keys = keys[1:]; return key, nil }
	first := put(t, s, "first", PutOptions{})
	orphan := s.path("ab789012")
	if err := os.MkdirAll(filepath.Dir(orphan), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(orphan, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	second := put(t, s, "second", PutOptions{})
	if b, err := os.ReadFile(orphan); err != nil || string(b) != "keep" || second.Key != "ab999999" {
		t.Fatal(err, second.Key)
	}
	s.Close()
	reloaded := open(t, dir, false)
	for key, want := range map[string]string{first.Key: "first", second.Key: "second"} {
		if got, err := read(reloaded, key); err != nil || got != want {
			t.Fatal(key, got, err)
		}
	}
}

func TestConcurrentPut(t *testing.T) {
	for _, dedupe := range []bool{true, false} {
		s := open(t, t.TempDir(), dedupe)
		s.maxStorage = 150
		var created, reused, full atomic.Int32
		var wg sync.WaitGroup
		for range 32 {
			wg.Go(func() {
				res, err := s.Put([]byte("test"), PutOptions{TTL: time.Hour})
				switch {
				case errors.Is(err, ErrFull):
					full.Add(1)
				case err != nil:
					t.Error(err)
				case res.Deduplicated && res.DeleteToken == "":
					reused.Add(1)
				default:
					created.Add(1)
				}
			})
		}
		wg.Wait()
		if created.Load() != 1 || dedupe && reused.Load() != 31 || !dedupe && full.Load() != 31 || s.reserved.Load() != s.Stats().StoredBytes {
			t.Fatal(created.Load(), reused.Load(), full.Load(), s.Stats())
		}
	}
}

func TestFailedBurnAndQuotaRecovery(t *testing.T) {
	s := open(t, t.TempDir(), false)
	s.maxStorage = 150
	p := put(t, s, "test", PutOptions{Burn: true})
	path := s.path(p.Key)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	b[len(b)-1] ^= 1
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := read(s, p.Key); !errors.Is(err, errCorrupt) {
		t.Fatal(err)
	}
	b[len(b)-1] ^= 1
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := read(s, p.Key); err != nil || got != "test" {
		t.Fatal(got, err)
	}
	put(t, s, "next", PutOptions{})
}

func TestBadShard(t *testing.T) {
	s := open(t, t.TempDir(), false)
	s.generateKey = func() (string, error) { return "Ab123456", nil }
	if err := os.WriteFile(filepath.Join(s.dir, "Ab"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put([]byte("test"), PutOptions{TTL: time.Hour}); err == nil || s.Stats().ActivePastes != 0 || s.reserved.Load() != 0 {
		t.Fatal(err, s.Stats())
	}
}
