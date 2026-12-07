package config

import (
	"strings"
	"testing"
	"time"
)

func TestLoadAPIDefault(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
	}{
		{name: "unset", env: map[string]string{}},
		{name: "empty", env: map[string]string{EnvAPIAddr: ""}},
		{name: "whitespace", env: map[string]string{EnvAPIAddr: "   "}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := loadAPI(lookupFrom(tt.env))
			if err != nil {
				t.Fatalf("loadAPI() error: %v", err)
			}
			if cfg.Addr != DefaultAPIAddr {
				t.Fatalf("API address = %q, want %q", cfg.Addr, DefaultAPIAddr)
			}
		})
	}
}

func TestLoadAPICustom(t *testing.T) {
	tests := []struct {
		name string
		addr string
	}{
		{name: "ipv4", addr: "127.0.0.1:9090"},
		{name: "wildcard", addr: ":8081"},
		{name: "hostname", addr: "localhost:8080"},
		{name: "ipv6", addr: "[::1]:8080"},
		{name: "trimmed", addr: "  127.0.0.1:9090  "},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := map[string]string{EnvAPIAddr: tt.addr}
			cfg, err := loadAPI(lookupFrom(env))
			if err != nil {
				t.Fatalf("loadAPI() error: %v", err)
			}
			if cfg.Addr != strings.TrimSpace(tt.addr) {
				t.Fatalf("API address = %q, want %q", cfg.Addr, strings.TrimSpace(tt.addr))
			}
		})
	}
}

func TestLoadAPIFromEnvironment(t *testing.T) {
	t.Setenv(EnvAPIAddr, "127.0.0.1:9090")

	cfg, err := LoadAPI()
	if err != nil {
		t.Fatalf("LoadAPI() error: %v", err)
	}
	if cfg.Addr != "127.0.0.1:9090" {
		t.Fatalf("API address = %q", cfg.Addr)
	}
}

func TestLoadAPIInvalid(t *testing.T) {
	tests := []string{
		"localhost",
		"localhost:",
		"localhost:0",
		"localhost:65536",
		"localhost:not-a-port",
		"localhost:8080/extra",
		"http://localhost:8080",
		"bad host:8080",
		"::1:8080",
	}

	for _, addr := range tests {
		t.Run(addr, func(t *testing.T) {
			env := map[string]string{EnvAPIAddr: addr}
			_, err := loadAPI(lookupFrom(env))
			if err == nil {
				t.Fatal("loadAPI() succeeded with an invalid address")
			}
			if !strings.Contains(err.Error(), EnvAPIAddr) {
				t.Fatalf("error does not identify %s: %v", EnvAPIAddr, err)
			}
			if strings.Contains(err.Error(), addr) {
				t.Fatalf("error repeats the invalid address: %v", err)
			}
		})
	}
}

func TestLoadDoesNotReadAPIAddr(t *testing.T) {
	getenv := func(key string) (string, bool) {
		if key == EnvAPIAddr {
			t.Fatalf("database configuration read %s", EnvAPIAddr)
		}
		value, ok := baseEnv()[key]
		return value, ok
	}

	cfg, err := load(getenv)
	if err != nil {
		t.Fatalf("load() error: %v", err)
	}
	if cfg.Database.Port != 5433 {
		t.Fatalf("database port = %d", cfg.Database.Port)
	}
}

func TestLoadAPIRateLimitTrustedProxiesAndAuthCache(t *testing.T) {
	// Defaults: rate limiting enabled, zero auth cache, no trusted proxies.
	cfg, err := loadAPI(lookupFrom(map[string]string{}))
	if err != nil {
		t.Fatalf("loadAPI() defaults error: %v", err)
	}
	if !cfg.RateLimit.Enabled || cfg.RateLimit.PreAuthRPS != 20 || cfg.RateLimit.IngestOrgRPS != 100 ||
		cfg.RateLimit.ManagementOrgRPS != 30 || cfg.RateLimit.MaxEntries != 10000 ||
		len(cfg.RateLimit.TrustedProxyCIDRs) != 0 || cfg.AuthCacheTTL != 0 {
		t.Fatalf("unexpected API defaults: %+v", cfg)
	}

	// Valid overrides including opt-in 30s auth cache and trusted proxy CIDRs.
	env := map[string]string{
		EnvAPIRateLimitEnabled:    "true",
		EnvAPIPreAuthRPS:          "10",
		EnvAPIPreAuthBurst:        "15",
		EnvAPIIngestOrgRPS:        "50",
		EnvAPIIngestOrgBurst:      "75",
		EnvAPIManagementOrgRPS:    "15",
		EnvAPIManagementOrgBurst:  "25",
		EnvAPIRateLimitMaxEntries: "500",
		EnvAPITrustedProxyCIDRs:   "10.0.0.0/8, fd00::/8",
		EnvAPIAuthCacheTTL:        "30s",
	}
	cfg, err = loadAPI(lookupFrom(env))
	if err != nil {
		t.Fatalf("loadAPI() overrides error: %v", err)
	}
	if cfg.AuthCacheTTL != 30*time.Second || len(cfg.RateLimit.TrustedProxyCIDRs) != 2 || cfg.RateLimit.MaxEntries != 500 {
		t.Fatalf("unexpected overrides: %+v", cfg)
	}

	// Auth cache TTL > 30s must fail closed.
	if _, err := loadAPI(lookupFrom(map[string]string{EnvAPIAuthCacheTTL: "31s"})); err == nil {
		t.Fatal("accepted AuthCacheTTL > 30s")
	}
	if _, err := loadAPI(lookupFrom(map[string]string{EnvAPIAuthCacheTTL: "-1s"})); err == nil {
		t.Fatal("accepted negative AuthCacheTTL")
	}
	// Invalid CIDR must fail closed.
	if _, err := loadAPI(lookupFrom(map[string]string{EnvAPITrustedProxyCIDRs: "not-a-cidr"})); err == nil {
		t.Fatal("accepted invalid trusted proxy CIDR")
	}
}

func TestLoadAPISessionConfigAndValidation(t *testing.T) {
	cfg, err := loadAPI(lookupFrom(map[string]string{}))
	if err != nil {
		t.Fatalf("loadAPI() session defaults error: %v", err)
	}
	if cfg.Session.CookieInsecureDev || cfg.Session.IdleTTL != DefaultSessionIdleTTL ||
		cfg.Session.AbsoluteTTL != DefaultSessionAbsoluteTTL || cfg.Session.MaxActive != DefaultSessionMaxActive {
		t.Fatalf("unexpected session defaults: %+v", cfg.Session)
	}

	cfg, err = loadAPI(lookupFrom(map[string]string{
		EnvSessionCookieInsecureDev: "true",
		EnvAllowedOrigins:           "https://Console.Example.COM:8443, http://localhost:3000",
		EnvSessionIdleTTL:           "12h",
		EnvSessionAbsoluteTTL:       "72h",
		EnvSessionMaxActive:         "5",
	}))
	if err != nil {
		t.Fatalf("loadAPI() session overrides error: %v", err)
	}
	if !cfg.Session.CookieInsecureDev || cfg.Session.IdleTTL != 12*time.Hour ||
		cfg.Session.AbsoluteTTL != 72*time.Hour || cfg.Session.MaxActive != 5 ||
		len(cfg.Session.AllowedOrigins) != 2 ||
		cfg.Session.AllowedOrigins[0] != "https://console.example.com:8443" {
		t.Fatalf("unexpected session overrides: %+v", cfg.Session)
	}

	badCases := []map[string]string{
		{EnvSessionCookieInsecureDev: "maybe"},
		{EnvSessionIdleTTL: "0s"},
		{EnvSessionIdleTTL: "48h", EnvSessionAbsoluteTTL: "24h"},
		{EnvSessionMaxActive: "0"},
		{EnvAllowedOrigins: "*"},
		{EnvAllowedOrigins: "https://example.com/path"},
		{EnvAllowedOrigins: "ftp://example.com"},
		{EnvAllowedOrigins: "https://user@example.com"},
	}
	for _, env := range badCases {
		if _, err := loadAPI(lookupFrom(env)); err == nil {
			t.Fatalf("expected loadAPI failure for %+v", env)
		}
	}
}
