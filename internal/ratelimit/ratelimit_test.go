package ratelimit

import (
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"
)

func TestLimiter(t *testing.T) {
	l := New(0.001, 3)
	defer l.Close()
	a, b := netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.2")
	for i := range 3 {
		if !l.Allow(a) {
			t.Fatalf("request %d rejected within burst", i)
		}
	}
	if l.Allow(a) {
		t.Fatal("burst exceeded but allowed")
	}
	if !l.Allow(b) {
		t.Fatal("buckets must be per IP")
	}
}

func TestIPv6SharesSlash64(t *testing.T) {
	l := New(0.001, 1)
	defer l.Close()
	if !l.Allow(netip.MustParseAddr("2001:db8::1")) || l.Allow(netip.MustParseAddr("2001:db8::ffff")) {
		t.Fatal("addresses in one /64 should share a bucket")
	}
	if !l.Allow(netip.MustParseAddr("2001:db8:0:1::1")) {
		t.Fatal("a different /64 should have its own bucket")
	}
}

func TestDisabledAndSweep(t *testing.T) {
	off := New(0, 1)
	for range 100 {
		if !off.Allow(netip.MustParseAddr("192.0.2.1")) {
			t.Fatal("rps=0 must disable limiting")
		}
	}
	l := New(1, 1)
	defer l.Close()
	l.Allow(netip.MustParseAddr("192.0.2.1"))
	l.sweep(time.Now())
	if l.size() != 1 {
		t.Fatal("active visitor removed")
	}
	l.sweep(time.Now().Add(time.Hour))
	if l.size() != 0 {
		t.Fatal("idle visitor kept")
	}
}

func TestClientIP(t *testing.T) {
	r := NewIPResolver([]netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")})
	cases := []struct {
		name, peer, xff, cf, want string
	}{
		{"untrusted peer ignores headers", "203.0.113.9:1", "1.1.1.1", "2.2.2.2", "203.0.113.9"},
		{"trusted peer uses xff", "10.0.0.1:1", "198.51.100.7", "", "198.51.100.7"},
		{"spoofed left entry ignored", "10.0.0.1:1", "1.1.1.1, 198.51.100.7, 10.0.0.2", "", "198.51.100.7"},
		{"forged cf header loses to xff", "10.0.0.1:1", "198.51.100.7", "1.1.1.1", "198.51.100.7"},
		{"cf used without xff", "10.0.0.1:1", "", "198.51.100.8", "198.51.100.8"},
		{"garbage xff falls back", "10.0.0.1:1", "junk", "", "10.0.0.1"},
		{"mapped v4 peer", "[::ffff:10.0.0.1]:1", "198.51.100.7", "", "198.51.100.7"},
	}
	for _, c := range cases {
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = c.peer
		if c.xff != "" {
			req.Header.Set("X-Forwarded-For", c.xff)
		}
		if c.cf != "" {
			req.Header.Set("CF-Connecting-IP", c.cf)
		}
		if got := r.ClientIP(req).String(); got != c.want {
			t.Errorf("%s: got %s want %s", c.name, got, c.want)
		}
	}
}
func TestOverflowBucket(t *testing.T) {
	l := NewBounded(0.0001, 1, shardCount)
	defer l.Close()
	accepted := 0
	for i := range 256 {
		if l.Allow(netip.AddrFrom4([4]byte{192, 0, 2, byte(i)})) {
			accepted++
		}
	}
	if l.size() > shardCount || accepted != l.size()+1 {
		t.Fatal(l.size(), accepted)
	}
}

func TestRepeatedForwardedHeaders(t *testing.T) {
	r := NewIPResolver([]netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")})
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "10.0.0.1:345"
	req.Header.Add("X-Forwarded-For", "192.0.2.1, 192.0.2.8")
	req.Header.Add("X-Forwarded-For", "10.0.0.2, 10.0.0.3")
	if got := r.ClientIP(req).String(); got != "192.0.2.8" {
		t.Fatal(got)
	}
}
