package config

import (
	"testing"
	"time"
)

func env(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func TestDefaults(t *testing.T) {
	c, err := FromEnv(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.ListenAddr != ":8080" || c.MaxBodyBytes != 5242880 || c.DefaultTTL != 168*time.Hour || !c.Deduplicate {
		t.Fatalf("unexpected defaults: %+v", c)
	}
}

func TestOverrides(t *testing.T) {
	c, err := FromEnv(env(map[string]string{
		"BASE_URL":        "https://paste.example.com/",
		"MAX_TTL":         "30d",
		"TRUSTED_PROXIES": "10.0.0.0/8, 127.0.0.1",
		"WRITE_TOKENS":    "a, b,",
		"DEDUPLICATE":     "false",
		"RAW_ONLY":        "true",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if c.BaseURL != "https://paste.example.com" || c.MaxTTL != 720*time.Hour ||
		len(c.TrustedProxies) != 2 || len(c.WriteTokens) != 2 || c.Deduplicate || !c.RawOnly {
		t.Fatalf("unexpected config: %+v", c)
	}
}

func TestRejectsBadValues(t *testing.T) {
	for k, v := range map[string]string{
		"LISTEN_ADDR":       "localhost",
		"MAX_BODY_BYTES":    "0",
		"DEFAULT_TTL":       "1s", // below MIN_TTL
		"MIN_TTL":           "banana",
		"TRUSTED_PROXIES":   "not-an-ip",
		"WRITE_TOKENS":      " , ",
		"BASE_URL":          "https://host/sub",
		"RATE_LIMIT_RPS":    "NaN",
		"DEDUPLICATE":       "maybe",
		"RAW_ONLY":          "sometimes",
		"MAX_STORAGE_BYTES": "-1",
		"MAX_CONCURRENT":    "-1",
		"MAX_TTL":           "100000d",
	} {
		if _, err := FromEnv(env(map[string]string{k: v})); err == nil {
			t.Errorf("%s=%q: expected error", k, v)
		}
	}
}

func TestUnsetDefaultFollowsBounds(t *testing.T) {
	c, err := FromEnv(env(map[string]string{"MAX_TTL": "24h"}))
	if err != nil || c.DefaultTTL != 24*time.Hour {
		t.Fatal(c.DefaultTTL, err)
	}
}

func TestParseDuration(t *testing.T) {
	for in, want := range map[string]time.Duration{"1h": time.Hour, "7d": 168 * time.Hour, "90m": 90 * time.Minute} {
		if got, err := ParseDuration(in); err != nil || got != want {
			t.Errorf("ParseDuration(%q) = %v, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "d", "-1h", "0s", "1.5d", "999999999999d"} {
		if _, err := ParseDuration(in); err == nil {
			t.Errorf("ParseDuration(%q): expected error", in)
		}
	}
}
