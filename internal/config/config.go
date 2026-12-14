// Package config loads ravenbin settings from the environment.
package config

import (
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds all runtime settings.
type Config struct {
	ListenAddr       string
	BaseURL          string // empty: derived from each request
	DataDir          string
	MaxBodyBytes     int64
	DefaultTTL       time.Duration
	MinTTL           time.Duration
	MaxTTL           time.Duration
	CacheSizeMB      int64
	RateLimitRPS     float64 // 0 disables rate limiting
	RateLimitBurst   int
	RateLimitClients int
	TrustedProxies   []netip.Prefix
	WriteTokens      []string
	Deduplicate      bool
	RawOnly          bool
	MaxStorageBytes  int64
	MaxConcurrent    int
}

const (
	maxBodyCeiling = 256 << 20
	maxCacheMB     = 1 << 20
)

// Default returns the zero-config settings.
func Default() Config {
	return Config{
		ListenAddr:       ":8080",
		DataDir:          "./data",
		MaxBodyBytes:     5 << 20,
		DefaultTTL:       168 * time.Hour,
		MinTTL:           5 * time.Minute,
		MaxTTL:           720 * time.Hour,
		CacheSizeMB:      64,
		RateLimitRPS:     2,
		RateLimitBurst:   10,
		RateLimitClients: 65536,
		MaxConcurrent:    32,
		Deduplicate:      true,
	}
}

// Load reads the process environment.
func Load() (Config, error) { return FromEnv(os.LookupEnv) }

// FromEnv builds a Config using lookup. Unset and empty variables keep their
// defaults. Malformed values are errors, never silently ignored.
func FromEnv(lookup func(string) (string, bool)) (Config, error) {
	c := Default()
	var errs []error

	read := func(name string, apply func(string) error) {
		v, ok := lookup(name)
		v = strings.TrimSpace(v)
		if !ok || v == "" {
			return
		}
		if err := apply(v); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}
	str := func(dst *string) func(string) error {
		return func(v string) error { *dst = v; return nil }
	}
	integer := func(dst *int64, lo, hi int64) func(string) error {
		return func(v string) error {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n < lo || n > hi {
				return fmt.Errorf("must be an integer in [%d, %d]", lo, hi)
			}
			*dst = n
			return nil
		}
	}
	duration := func(dst *time.Duration) func(string) error {
		return func(v string) (err error) {
			*dst, err = ParseDuration(v)
			return err
		}
	}

	read("LISTEN_ADDR", str(&c.ListenAddr))
	if _, _, err := net.SplitHostPort(c.ListenAddr); err != nil {
		errs = append(errs, errors.New("LISTEN_ADDR: expected host:port"))
	}
	read("DATA_DIR", str(&c.DataDir))
	read("BASE_URL", func(v string) error {
		u, err := url.Parse(v)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.ForceQuery ||
			strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
			return errors.New("must look like http(s)://host[:port] with no path")
		}
		c.BaseURL = u.Scheme + "://" + u.Host
		return nil
	})
	read("MAX_BODY_BYTES", integer(&c.MaxBodyBytes, 1, maxBodyCeiling))
	read("MAX_STORAGE_BYTES", integer(&c.MaxStorageBytes, 0, math.MaxInt64))
	concurrent := int64(c.MaxConcurrent)
	read("MAX_CONCURRENT", integer(&concurrent, 0, 1_000_000))
	c.MaxConcurrent = int(concurrent)
	defaultSet := false
	read("DEFAULT_TTL", func(v string) error {
		defaultSet = true
		return duration(&c.DefaultTTL)(v)
	})
	read("MIN_TTL", duration(&c.MinTTL))
	read("MAX_TTL", duration(&c.MaxTTL))
	read("CACHE_SIZE_MB", integer(&c.CacheSizeMB, 0, maxCacheMB))
	read("RATE_LIMIT_RPS", func(v string) error {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
			return errors.New("must be a number >= 0")
		}
		c.RateLimitRPS = f
		return nil
	})
	burst := int64(c.RateLimitBurst)
	read("RATE_LIMIT_BURST", integer(&burst, 1, 1_000_000))
	c.RateLimitBurst = int(burst)
	clients := int64(c.RateLimitClients)
	read("RATE_LIMIT_CLIENTS", integer(&clients, 0, 1<<30))
	c.RateLimitClients = int(clients)
	read("TRUSTED_PROXIES", func(v string) (err error) {
		c.TrustedProxies, err = parsePrefixes(v)
		return err
	})
	read("WRITE_TOKENS", func(v string) error {
		for _, t := range strings.Split(v, ",") {
			if t = strings.TrimSpace(t); t != "" {
				c.WriteTokens = append(c.WriteTokens, t)
			}
		}
		// Fail closed: a set-but-empty list must not open public uploads.
		if len(c.WriteTokens) == 0 {
			return errors.New("set but contains no tokens")
		}
		return nil
	})
	read("DEDUPLICATE", func(v string) (err error) {
		c.Deduplicate, err = strconv.ParseBool(v)
		return err
	})

	read("RAW_ONLY", func(v string) (err error) {
		c.RawOnly, err = strconv.ParseBool(v)
		return err
	})
	if time.Now().Add(c.MaxTTL).After(time.Unix(0, math.MaxInt64)) {
		errs = append(errs, errors.New("MAX_TTL exceeds the timestamp range of the storage format"))
	}

	// An untouched default follows the bounds, so lowering MAX_TTL alone works.
	if !defaultSet && c.MinTTL <= c.MaxTTL {
		c.DefaultTTL = c.ClampTTL(c.DefaultTTL)
	}
	if len(errs) == 0 && (c.MinTTL > c.DefaultTTL || c.DefaultTTL > c.MaxTTL) {
		errs = append(errs, errors.New("require MIN_TTL <= DEFAULT_TTL <= MAX_TTL"))
	}
	return c, errors.Join(errs...)
}

// ClampTTL bounds d to [MinTTL, MaxTTL].
func (c Config) ClampTTL(d time.Duration) time.Duration {
	return min(max(d, c.MinTTL), c.MaxTTL)
}

// ParseDuration is time.ParseDuration plus a whole-number "d" (day) suffix.
// The result is always positive.
func ParseDuration(s string) (time.Duration, error) {
	const day = 24 * time.Hour
	if n, ok := strings.CutSuffix(s, "d"); ok {
		days, err := strconv.ParseInt(n, 10, 64)
		if err != nil || days <= 0 || days > int64(math.MaxInt64/day) {
			return 0, fmt.Errorf("invalid duration %q", s)
		}
		return time.Duration(days) * day, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("invalid duration %q", s)
	}
	return d, nil
}

func parsePrefixes(list string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, item := range strings.Split(list, ",") {
		if item = strings.TrimSpace(item); item == "" {
			continue
		}
		if p, err := netip.ParsePrefix(item); err == nil {
			out = append(out, p.Masked())
			continue
		}
		a, err := netip.ParseAddr(item)
		if err != nil {
			return nil, fmt.Errorf("invalid CIDR or IP %q", item)
		}
		a = a.Unmap()
		out = append(out, netip.PrefixFrom(a, a.BitLen()))
	}
	return out, nil
}
