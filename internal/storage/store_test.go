package storage

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func open(t testing.TB, dir string, dedupe bool) *Store {
	t.Helper()
	s, err := Open(Options{Dir: dir, CacheBytes: 8 << 20, MaxPasteBytes: 1 << 20, Deduplicate: dedupe})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func put(t testing.TB, s *Store, body string, o PutOptions) PutResult {
	t.Helper()
	if o.TTL == 0 {
		o.TTL = time.Hour
	}
	res, err := s.Put([]byte(body), o)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func read(s *Store, key string) (string, error) {
	c, err := s.Get(key)
	if err != nil {
		return "", err
	}
	defer c.Release()
	return string(c.Data), nil
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func fileGone(s *Store, key string) bool {
	_, err := os.Stat(s.path(key))
	return errors.Is(err, fs.ErrNotExist)
}

func TestRoundTripAndCache(t *testing.T) {
	s := open(t, t.TempDir(), false)
	body := strings.Repeat("2026-01-01T00:00:00Z INFO request ok\n", 2000)
	res := put(t, s, body, PutOptions{})

	for range 2 { // disk, then cache
		got, err := read(s, res.Key)
		if err != nil || got != body {
			t.Fatalf("read mismatch: %v", err)
		}
	}
	st := s.Stats()
	if st.ActivePastes != 1 || st.CacheEntries != 1 || st.StoredBytes >= st.RawBytes {
		t.Fatalf("unexpected stats: %+v", st)
	}
	// A cached paste is served even if the file disappears underneath us.
	if err := os.Remove(s.path(res.Key)); err != nil {
		t.Fatal(err)
	}
	if got, err := read(s, res.Key); err != nil || got != body {
		t.Fatalf("expected cache hit: %v", err)
	}
}

func TestTTLExpiry(t *testing.T) {
	s := open(t, t.TempDir(), true)
	long := put(t, s, "long lived", PutOptions{TTL: time.Hour})
	// Added second but expires first: the sleeping reaper must wake early.
	short := put(t, s, "short lived", PutOptions{TTL: 80 * time.Millisecond})

	waitFor(t, "expiry", func() bool { return s.Stats().ActivePastes == 1 && fileGone(s, short.Key) })
	if _, err := read(s, short.Key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired paste: got %v", err)
	}
	if _, err := read(s, long.Key); err != nil {
		t.Fatal(err)
	}
}

func TestBurnAtomicity(t *testing.T) {
	s := open(t, t.TempDir(), true)
	res := put(t, s, "secret", PutOptions{Burn: true})

	var wins, misses atomic.Int32
	var wg sync.WaitGroup
	for range 64 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			switch got, err := read(s, res.Key); {
			case err == nil && got == "secret":
				wins.Add(1)
			case errors.Is(err, ErrNotFound):
				misses.Add(1)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 || misses.Load() != 63 {
		t.Fatalf("wins=%d misses=%d", wins.Load(), misses.Load())
	}
	if !fileGone(s, res.Key) || s.Stats().ActivePastes != 0 || s.Stats().CacheEntries != 0 {
		t.Fatalf("burned paste left traces: %+v", s.Stats())
	}
}

func TestDeduplication(t *testing.T) {
	s := open(t, t.TempDir(), true)
	first := put(t, s, "same", PutOptions{TTL: time.Hour})
	second := put(t, s, "same", PutOptions{TTL: time.Hour})
	if !second.Deduplicated || second.Key != first.Key || second.DeleteToken != "" {
		t.Fatalf("expected dedup without token: %+v", second)
	}
	if r := put(t, s, "same", PutOptions{TTL: 48 * time.Hour}); r.Deduplicated {
		t.Fatal("reused a paste with too little time left")
	}
	if r := put(t, s, "same", PutOptions{TTL: time.Minute}); r.Deduplicated {
		t.Fatal("reused a paste that outlives the requested ttl")
	}
	burn := put(t, s, "same", PutOptions{Burn: true})
	if burn.Deduplicated || burn.Key == first.Key {
		t.Fatal("burn pastes must never be shared")
	}

	off := open(t, t.TempDir(), false)
	if a, b := put(t, off, "x", PutOptions{}), put(t, off, "x", PutOptions{}); a.Key == b.Key {
		t.Fatal("dedup should be disabled")
	}
}

func TestDelete(t *testing.T) {
	s := open(t, t.TempDir(), true)
	res := put(t, s, "bye", PutOptions{})
	if err := s.Delete(res.Key, "wrong"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("got %v", err)
	}
	if err := s.Delete(res.Key, res.DeleteToken); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(res.Key, res.DeleteToken); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
	if !fileGone(s, res.Key) {
		t.Fatal("file not removed")
	}
	if r := put(t, s, "bye", PutOptions{}); r.Deduplicated {
		t.Fatal("deduplicated against a deleted paste")
	}
}

func TestReloadFromDisk(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, true)
	keep := put(t, s, "persisted", PutOptions{})
	burn := put(t, s, "burn me", PutOptions{Burn: true})
	dead := put(t, s, "expiring", PutOptions{TTL: 30 * time.Millisecond})
	s.Close()
	time.Sleep(60 * time.Millisecond)

	s2 := open(t, dir, true)
	if got := s2.Stats().ActivePastes; got != 2 {
		t.Fatalf("active = %d", got)
	}
	if got, err := read(s2, keep.Key); err != nil || got != "persisted" {
		t.Fatal(got, err)
	}
	if !fileGone(s2, dead.Key) {
		t.Fatal("expired file survived reload")
	}
	if r := put(t, s2, "persisted", PutOptions{}); !r.Deduplicated {
		t.Fatal("dedup index not rebuilt")
	}
	if m, err := s2.Stat(burn.Key); err != nil || !m.Burn {
		t.Fatal("burn flag lost", err)
	}
	if err := s2.Delete(keep.Key, keep.DeleteToken); err != nil {
		t.Fatal("delete token lost", err)
	}
}

func TestCorruptFile(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, false)
	res := put(t, s, "hello", PutOptions{})
	if err := os.WriteFile(s.path(res.Key), []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := read(s, res.Key); err == nil {
		t.Fatal("expected an error")
	}
	s.Close()
	if got := open(t, dir, false).Stats().ActivePastes; got != 0 {
		t.Fatalf("corrupt file indexed: %d", got)
	}
}

func TestValidKeyMatchesRegexp(t *testing.T) {
	re := regexp.MustCompile(`^[a-zA-Z0-9_-]{8,24}$`)
	cases := []string{"", "abcdefg", "abcdefgh", strings.Repeat("a", 24), strings.Repeat("a", 25),
		"../../etc/passwd", "..%2F..%2Fx", "abcd/efgh", "abcd.efgh", "abcdefgh\n", "abc\x00defgh",
		"ABC_def-123", "ключключ"}
	for _, k := range cases {
		if ValidKey(k) != re.MatchString(k) {
			t.Errorf("mismatch for %q", k)
		}
	}
	for range 200 {
		k, err := newKey()
		if err != nil || len(k) != keyLen || !re.MatchString(k) {
			t.Fatalf("bad key %q: %v", k, err)
		}
	}
}

func TestLRUEviction(t *testing.T) {
	c := newCache(10, 10) // one segment of 10 bytes
	c.put("a", []byte("aaaa"))
	c.put("b", []byte("bbbb"))
	c.get("a") // b is now least recently used
	c.put("c", []byte("cccc"))
	if _, ok := c.get("b"); ok {
		t.Fatal("b should have been evicted")
	}
	if _, ok := c.get("a"); !ok {
		t.Fatal("a should remain")
	}
	c.put("big", bytes.Repeat([]byte("x"), 11))
	if used, n := c.usage(); used != 8 || n != 2 {
		t.Fatalf("usage = %d, %d", used, n)
	}
}
