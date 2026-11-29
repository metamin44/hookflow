package config

import (
	"fmt"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"
)

// API environment variable names.
const (
	EnvAPIAddr                 = "HOOKFLOW_API_ADDR"
	EnvAPIRateLimitEnabled     = "HOOKFLOW_API_RATE_LIMIT_ENABLED"
	EnvAPIPreAuthRPS           = "HOOKFLOW_API_PREAUTH_RPS"
	EnvAPIPreAuthBurst         = "HOOKFLOW_API_PREAUTH_BURST"
	EnvAPIIngestOrgRPS         = "HOOKFLOW_API_INGEST_ORG_RPS"
	EnvAPIIngestOrgBurst       = "HOOKFLOW_API_INGEST_ORG_BURST"
	EnvAPIManagementOrgRPS     = "HOOKFLOW_API_MGMT_ORG_RPS"
	EnvAPIManagementOrgBurst   = "HOOKFLOW_API_MGMT_ORG_BURST"
	EnvAPIRateLimitMaxEntries  = "HOOKFLOW_API_RATE_LIMIT_MAX_ENTRIES"
	EnvAPITrustedProxyCIDRs    = "HOOKFLOW_TRUSTED_PROXY_CIDRS"
	EnvAPIAuthCacheTTL         = "HOOKFLOW_API_AUTH_CACHE_TTL"
	DefaultAPIAddr             = ":8080"
	MaxAPIAuthCacheTTL         = 30 * time.Second
	defaultPreAuthRPS          = 20
	defaultPreAuthBurst        = 40
	defaultIngestOrgRPS        = 100
	defaultIngestOrgBurst      = 200
	defaultManagementOrgRPS    = 30
	defaultManagementOrgBurst  = 60
	defaultRateLimitMaxEntries = 10000
)

// APIRateLimit contains bounded per-replica in-process rate-limiting settings.
// Limits are enforced per API replica (not globally exact across replicas).
type APIRateLimit struct {
	Enabled            bool
	PreAuthRPS         int
	PreAuthBurst       int
	IngestOrgRPS       int
	IngestOrgBurst     int
	ManagementOrgRPS   int
	ManagementOrgBurst int
	MaxEntries         int
	TrustedProxyCIDRs  []netip.Prefix
}

// API contains the HTTP server, rate-limiting, and optional positive auth-cache
// settings. AuthCacheTTL defaults to 0 (disabled / zero cache).
type API struct {
	Addr         string
	RateLimit    APIRateLimit
	AuthCacheTTL time.Duration
}

// LoadAPI reads and validates the API-specific configuration.
//
// It is deliberately separate from Load so cmd/migrate keeps its existing
// database-only configuration behavior.
func LoadAPI() (API, error) {
	return loadAPI(os.LookupEnv)
}

func loadAPI(getenv func(string) (string, bool)) (API, error) {
	raw, _ := getenv(EnvAPIAddr)
	addr := strings.TrimSpace(raw)
	if addr == "" {
		addr = DefaultAPIAddr
	}
	if err := validateAPIAddr(addr); err != nil {
		return API{}, err
	}

	rl := APIRateLimit{
		Enabled:            true,
		PreAuthRPS:         defaultPreAuthRPS,
		PreAuthBurst:       defaultPreAuthBurst,
		IngestOrgRPS:       defaultIngestOrgRPS,
		IngestOrgBurst:     defaultIngestOrgBurst,
		ManagementOrgRPS:   defaultManagementOrgRPS,
		ManagementOrgBurst: defaultManagementOrgBurst,
		MaxEntries:         defaultRateLimitMaxEntries,
	}

	if v, ok := getenv(EnvAPIRateLimitEnabled); ok {
		parsed, err := strconv.ParseBool(strings.TrimSpace(v))
		if err != nil {
			return API{}, fmt.Errorf("%s must be a boolean", EnvAPIRateLimitEnabled)
		}
		rl.Enabled = parsed
	}

	var err error
	if rl.PreAuthRPS, err = positiveIntWithDefault(getenv, EnvAPIPreAuthRPS, rl.PreAuthRPS); err != nil {
		return API{}, err
	}
	if rl.PreAuthBurst, err = positiveIntWithDefault(getenv, EnvAPIPreAuthBurst, rl.PreAuthBurst); err != nil {
		return API{}, err
	}
	if rl.IngestOrgRPS, err = positiveIntWithDefault(getenv, EnvAPIIngestOrgRPS, rl.IngestOrgRPS); err != nil {
		return API{}, err
	}
	if rl.IngestOrgBurst, err = positiveIntWithDefault(getenv, EnvAPIIngestOrgBurst, rl.IngestOrgBurst); err != nil {
		return API{}, err
	}
	if rl.ManagementOrgRPS, err = positiveIntWithDefault(getenv, EnvAPIManagementOrgRPS, rl.ManagementOrgRPS); err != nil {
		return API{}, err
	}
	if rl.ManagementOrgBurst, err = positiveIntWithDefault(getenv, EnvAPIManagementOrgBurst, rl.ManagementOrgBurst); err != nil {
		return API{}, err
	}
	if rl.MaxEntries, err = positiveIntWithDefault(getenv, EnvAPIRateLimitMaxEntries, rl.MaxEntries); err != nil {
		return API{}, err
	}

	if rawCIDRs, ok := getenv(EnvAPITrustedProxyCIDRs); ok && strings.TrimSpace(rawCIDRs) != "" {
		parts := strings.Split(rawCIDRs, ",")
		prefixes := make([]netip.Prefix, 0, len(parts))
		for _, part := range parts {
			trimmed := strings.TrimSpace(part)
			if trimmed == "" {
				continue
			}
			prefix, err := netip.ParsePrefix(trimmed)
			if err != nil {
				return API{}, fmt.Errorf("%s contains invalid CIDR %q", EnvAPITrustedProxyCIDRs, trimmed)
			}
			prefixes = append(prefixes, prefix)
		}
		rl.TrustedProxyCIDRs = prefixes
	}

	authCacheTTL, err := nonNegativeDurationWithDefault(getenv, EnvAPIAuthCacheTTL, 0)
	if err != nil {
		return API{}, err
	}
	if authCacheTTL > MaxAPIAuthCacheTTL {
		return API{}, fmt.Errorf("%s must not exceed %s", EnvAPIAuthCacheTTL, MaxAPIAuthCacheTTL)
	}

	return API{
		Addr:         addr,
		RateLimit:    rl,
		AuthCacheTTL: authCacheTTL,
	}, nil
}

func validateAPIAddr(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%s must be a host:port address", EnvAPIAddr)
	}
	if strings.ContainsAny(host, " \t\r\n/") {
		return fmt.Errorf("%s host must not contain whitespace or slashes", EnvAPIAddr)
	}

	value, err := strconv.ParseUint(port, 10, 16)
	if err != nil || value == 0 {
		return fmt.Errorf("%s must use a port between 1 and 65535", EnvAPIAddr)
	}
	return nil
}
