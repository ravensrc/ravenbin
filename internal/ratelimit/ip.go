// Package ratelimit provides proxy-aware client IP extraction and a per-IP
// token-bucket limiter.
package ratelimit

import (
	"net/http"
	"net/netip"
	"strings"
)

// IPResolver determines the client address of a request.
type IPResolver struct{ trusted []netip.Prefix }

// NewIPResolver trusts forwarding headers only from the given networks.
func NewIPResolver(trusted []netip.Prefix) IPResolver { return IPResolver{trusted} }

// Trusted reports whether a belongs to a trusted proxy network.
func (r IPResolver) Trusted(a netip.Addr) bool {
	for _, p := range r.trusted {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// Peer is the address of the TCP connection.
func (r IPResolver) Peer(req *http.Request) netip.Addr {
	a, _ := parseIP(req.RemoteAddr)
	return a
}

// ClientIP returns the peer address unless the peer is a trusted proxy.
//
// Behind a trusted proxy, X-Forwarded-For is walked right to left and the first
// untrusted hop wins: entries further left are client-controlled.
// CF-Connecting-IP is consulted only when there is no X-Forwarded-For, because
// a non-Cloudflare proxy passes a forged one through untouched.
func (r IPResolver) ClientIP(req *http.Request) netip.Addr {
	peer := r.Peer(req)
	if !r.Trusted(peer) {
		return peer
	}
	if values := req.Header.Values("X-Forwarded-For"); len(values) > 0 {
		client := peer
		for i := len(values) - 1; i >= 0; i-- {
			hops := values[i]
			for {
				comma := strings.LastIndexByte(hops, ',')
				a, ok := parseIP(hops[comma+1:])
				if !ok {
					return client
				}
				if !r.Trusted(a) {
					return a
				}
				client = a
				if comma < 0 {
					break
				}
				hops = hops[:comma]
			}
		}
		return client
	}
	if a, ok := parseIP(req.Header.Get("CF-Connecting-IP")); ok {
		return a
	}
	return peer
}

// parseIP accepts "ip", "ip:port", "[ip6]" and "[ip6]:port".
func parseIP(s string) (netip.Addr, bool) {
	s = strings.TrimSpace(s)
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr().Unmap().WithZone(""), true
	}
	a, err := netip.ParseAddr(strings.Trim(s, "[]"))
	if err != nil {
		return netip.Addr{}, false
	}
	return a.Unmap().WithZone(""), true
}
