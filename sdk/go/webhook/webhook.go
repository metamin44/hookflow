package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Protocol header names and wire constants transmitted by HookFlow.
const (
	HeaderID               = "webhook-id"
	HeaderTimestamp        = "webhook-timestamp"
	HeaderSignature        = "webhook-signature"
	HeaderDeliveryID       = "X-HookFlow-Delivery-Id"
	HeaderEventID          = "X-HookFlow-Event-Id"
	HeaderDispatchSequence = "X-HookFlow-Dispatch-Sequence"

	// SecretPrefix is the prefix of every HookFlow-issued endpoint signing secret.
	SecretPrefix = "whsec_"

	// SecretRawLength is the exact decoded key size in bytes for HookFlow-issued
	// endpoint secrets.
	SecretRawLength = 32

	// SignatureVersion is the only signature scheme emitted by HookFlow V1.
	SignatureVersion = "v1"

	// DefaultTolerance is the default maximum allowed clock skew and replay
	// window between the signed webhook-timestamp and the verifier clock.
	DefaultTolerance = 5 * time.Minute

	// DefaultMaxBodyBytes is the default request body read limit enforced by
	// VerifyRequest (1 MiB, matching HookFlow's ingestion body cap).
	DefaultMaxBodyBytes int64 = 1 << 20
)

// Static sentinel errors returned by webhook parsing and verification helpers.
var (
	ErrNoSecrets                 = errors.New("webhook: at least one signing secret is required")
	ErrInvalidSecret             = errors.New("webhook: secret must be whsec_ followed by standard base64 of 32 bytes")
	ErrMissingHeader             = errors.New("webhook: required webhook header is missing or duplicated")
	ErrInvalidID                 = errors.New("webhook: webhook-id must be a canonical lowercase UUID")
	ErrInvalidTimestamp          = errors.New("webhook: webhook-timestamp must be non-negative Unix seconds")
	ErrTimestampOutsideTolerance = errors.New("webhook: webhook-timestamp is outside allowed tolerance")
	ErrInvalidSignature          = errors.New("webhook: webhook-signature is invalid")
	ErrBodyTooLarge              = errors.New("webhook: request body exceeds configured size limit")
	ErrInvalidOption             = errors.New("webhook: invalid verifier option")
)

// Delivery holds the cryptographically verified webhook fields and exact raw
// body bytes returned after a successful verification.
type Delivery struct {
	// ID is the cryptographically verified webhook-id header (HookFlow's
	// deliveries.id UUID). Use ID for delivery-level deduplication across
	// automatic retries.
	ID string

	// Timestamp is the cryptographically verified webhook-timestamp instant in UTC.
	Timestamp time.Time

	// Body contains the exact raw HTTP request body bytes that were verified.
	Body []byte

	// UntrustedEventID is the X-HookFlow-Event-Id header, if present. It is NOT
	// included in HookFlow's HMAC canonical input and is NOT cryptographically
	// authenticated. Do not use it for security-sensitive deduplication.
	UntrustedEventID string

	// UntrustedDispatchSequence is the X-HookFlow-Dispatch-Sequence header, if
	// present. It is NOT included in the HMAC canonical input.
	UntrustedDispatchSequence string
}

// Option configures a Verifier.
type Option func(*verifierConfig) error

type verifierConfig struct {
	previousSecrets []string
	tolerance       time.Duration
	toleranceSet    bool
	maxBodyBytes    int64
	maxBodySet      bool
	clock           func() time.Time
}

// WithPreviousSecrets registers previous endpoint secrets accepted alongside
// the current secret during a zero-downtime secret rotation window.
func WithPreviousSecrets(secrets ...string) Option {
	return func(cfg *verifierConfig) error {
		cfg.previousSecrets = append(cfg.previousSecrets, secrets...)
		return nil
	}
}

// WithTolerance configures the symmetric timestamp replay tolerance. Duration
// must be strictly positive; timestamp verification cannot be disabled.
func WithTolerance(tolerance time.Duration) Option {
	return func(cfg *verifierConfig) error {
		if tolerance <= 0 {
			return fmt.Errorf("%w: tolerance must be positive", ErrInvalidOption)
		}
		cfg.tolerance = tolerance
		cfg.toleranceSet = true
		return nil
	}
}

// WithMaxBodyBytes configures the maximum HTTP request body size read by
// VerifyRequest. Limit must be strictly positive.
func WithMaxBodyBytes(limit int64) Option {
	return func(cfg *verifierConfig) error {
		if limit <= 0 {
			return fmt.Errorf("%w: max body bytes must be positive", ErrInvalidOption)
		}
		cfg.maxBodyBytes = limit
		cfg.maxBodySet = true
		return nil
	}
}

// WithClock overrides the clock used for timestamp tolerance checks. A nil
// clock falls back to time.Now.
func WithClock(clock func() time.Time) Option {
	return func(cfg *verifierConfig) error {
		cfg.clock = clock
		return nil
	}
}

// Verifier validates HookFlow Standard Webhooks v1 signatures against one or
// more configured endpoint secrets. It is safe for concurrent use.
//
// A zero-value Verifier fails closed with ErrNoSecrets and never disables
// timestamp validation.
type Verifier struct {
	keys         [][]byte
	tolerance    time.Duration
	maxBodyBytes int64
	clock        func() time.Time
}

// String implements fmt.Stringer without exposing key material.
func (v *Verifier) String() string {
	return "webhook.Verifier{<redacted>}"
}

// GoString implements fmt.GoStringer without exposing key material.
func (v *Verifier) GoString() string {
	return "webhook.Verifier{<redacted>}"
}

// NewVerifier parses and validates currentSecret (and any optional previous
// secrets) and constructs a Verifier.
func NewVerifier(currentSecret string, opts ...Option) (*Verifier, error) {
	cfg := verifierConfig{
		tolerance:    DefaultTolerance,
		maxBodyBytes: DefaultMaxBodyBytes,
		clock:        time.Now,
	}
	for _, opt := range opts {
		if opt == nil {
			continue
		}
		if err := opt(&cfg); err != nil {
			return nil, err
		}
	}
	currentKey, err := ParseSecret(currentSecret)
	if err != nil {
		return nil, err
	}
	keys := make([][]byte, 0, 1+len(cfg.previousSecrets))
	keys = append(keys, currentKey)
	for _, prev := range cfg.previousSecrets {
		key, err := ParseSecret(prev)
		if err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	clock := cfg.clock
	if clock == nil {
		clock = time.Now
	}
	return &Verifier{
		keys:         keys,
		tolerance:    cfg.tolerance,
		maxBodyBytes: cfg.maxBodyBytes,
		clock:        clock,
	}, nil
}

// ParseSecret validates a HookFlow-issued signing secret ("whsec_" followed by
// standard Base64 encoding of exactly 32 raw bytes) and returns the raw HMAC
// key bytes.
func ParseSecret(secret string) ([]byte, error) {
	if !strings.HasPrefix(secret, SecretPrefix) {
		return nil, ErrInvalidSecret
	}
	encoded := strings.TrimPrefix(secret, SecretPrefix)
	if encoded == "" || strings.ContainsAny(encoded, " \t\r\n") {
		return nil, ErrInvalidSecret
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(raw) != SecretRawLength {
		return nil, ErrInvalidSecret
	}
	if base64.StdEncoding.EncodeToString(raw) != encoded {
		return nil, ErrInvalidSecret
	}
	return raw, nil
}

// Verify checks the webhook headers and exact raw body bytes against the
// verifier's configured secrets and timestamp tolerance.
func (v *Verifier) Verify(headers http.Header, body []byte) (*Delivery, error) {
	if v == nil || len(v.keys) == 0 {
		return nil, ErrNoSecrets
	}
	id, err := singleRequiredHeader(headers, HeaderID)
	if err != nil {
		return nil, err
	}
	timestamp, err := singleRequiredHeader(headers, HeaderTimestamp)
	if err != nil {
		return nil, err
	}
	signature, err := singleRequiredHeader(headers, HeaderSignature)
	if err != nil {
		return nil, err
	}
	if err := validateID(id); err != nil {
		return nil, err
	}
	seconds, err := parseTimestamp(timestamp)
	if err != nil {
		return nil, err
	}
	decodedSig, err := decodeSingleSignature(signature)
	if err != nil {
		return nil, err
	}

	canonical := canonicalInput(id, timestamp, body)
	matched := false
	for _, key := range v.keys {
		mac := hmac.New(sha256.New, key)
		mac.Write(canonical)
		if hmac.Equal(decodedSig, mac.Sum(nil)) {
			matched = true
		}
	}
	if !matched {
		return nil, ErrInvalidSignature
	}

	tolerance := v.effectiveTolerance()
	now := v.effectiveClock()()
	if !withinTolerance(now, seconds, tolerance) {
		return nil, ErrTimestampOutsideTolerance
	}
	signedAt := time.Unix(seconds, 0).UTC()

	bodyCopy := make([]byte, len(body))
	copy(bodyCopy, body)
	return &Delivery{
		ID:                        id,
		Timestamp:                 signedAt,
		Body:                      bodyCopy,
		UntrustedEventID:          headers.Get(HeaderEventID),
		UntrustedDispatchSequence: headers.Get(HeaderDispatchSequence),
	}, nil
}

// VerifyRequest reads r.Body up to the verifier's configured MaxBodyBytes
// limit (default 1 MiB) and verifies the webhook signature over the exact raw
// bytes before returning the verified Delivery.
func (v *Verifier) VerifyRequest(r *http.Request) (*Delivery, error) {
	if v == nil || len(v.keys) == 0 {
		return nil, ErrNoSecrets
	}
	if r == nil || r.Body == nil {
		return nil, ErrInvalidSignature
	}
	limit := v.effectiveMaxBodyBytes()
	if r.ContentLength > limit {
		return nil, ErrBodyTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("webhook: read request body: %w", err)
	}
	if int64(len(data)) > limit {
		return nil, ErrBodyTooLarge
	}
	return v.Verify(r.Header, data)
}

func (v *Verifier) effectiveTolerance() time.Duration {
	if v != nil && v.tolerance > 0 {
		return v.tolerance
	}
	return DefaultTolerance
}

func (v *Verifier) effectiveMaxBodyBytes() int64 {
	if v != nil && v.maxBodyBytes > 0 {
		return v.maxBodyBytes
	}
	return DefaultMaxBodyBytes
}

func (v *Verifier) effectiveClock() func() time.Time {
	if v != nil && v.clock != nil {
		return v.clock
	}
	return time.Now
}

// Verify is a convenience helper that constructs a Verifier and verifies
// headers and exact raw body bytes in one call.
func Verify(headers http.Header, body []byte, currentSecret string, opts ...Option) (*Delivery, error) {
	verifier, err := NewVerifier(currentSecret, opts...)
	if err != nil {
		return nil, err
	}
	return verifier.Verify(headers, body)
}

// VerifyRequest is a convenience helper that constructs a Verifier, reads the
// request body within the configured size limit, and verifies the request.
func VerifyRequest(r *http.Request, currentSecret string, opts ...Option) (*Delivery, error) {
	verifier, err := NewVerifier(currentSecret, opts...)
	if err != nil {
		return nil, err
	}
	return verifier.VerifyRequest(r)
}

// Sign computes HookFlow Standard Webhooks v1 headers for deliveryID, secret,
// body, and timestamp now. It is intended for receiver unit tests and local
// offline verification without weakening HookFlow's destination security policy.
func Sign(deliveryID, secret string, body []byte, now time.Time) (http.Header, error) {
	if err := validateID(deliveryID); err != nil {
		return nil, err
	}
	key, err := ParseSecret(secret)
	if err != nil {
		return nil, err
	}
	seconds := now.Unix()
	if seconds < 0 {
		return nil, ErrInvalidTimestamp
	}
	timestamp := strconv.FormatInt(seconds, 10)
	mac := hmac.New(sha256.New, key)
	mac.Write(canonicalInput(deliveryID, timestamp, body))
	sig := SignatureVersion + "," + base64.StdEncoding.EncodeToString(mac.Sum(nil))

	headers := make(http.Header, 5)
	headers.Set("Content-Type", "application/json")
	headers.Set(HeaderID, deliveryID)
	headers.Set(HeaderTimestamp, timestamp)
	headers.Set(HeaderSignature, sig)
	headers.Set(HeaderDeliveryID, deliveryID)
	return headers, nil
}

func singleRequiredHeader(headers http.Header, name string) (string, error) {
	if headers == nil {
		return "", fmt.Errorf("%w: %s", ErrMissingHeader, name)
	}
	values := headers.Values(name)
	if len(values) != 1 || values[0] == "" {
		return "", fmt.Errorf("%w: %s", ErrMissingHeader, name)
	}
	return values[0], nil
}

func canonicalInput(deliveryID, timestamp string, body []byte) []byte {
	buf := make([]byte, 0, len(deliveryID)+len(timestamp)+len(body)+2)
	buf = append(buf, deliveryID...)
	buf = append(buf, '.')
	buf = append(buf, timestamp...)
	buf = append(buf, '.')
	buf = append(buf, body...)
	return buf
}

func validateID(deliveryID string) error {
	if len(deliveryID) != 36 {
		return ErrInvalidID
	}
	for i := 0; i < len(deliveryID); i++ {
		b := deliveryID[i]
		switch i {
		case 8, 13, 18, 23:
			if b != '-' {
				return ErrInvalidID
			}
		default:
			if (b < '0' || b > '9') && (b < 'a' || b > 'f') {
				return ErrInvalidID
			}
		}
	}
	return nil
}

func parseTimestamp(value string) (int64, error) {
	if value == "" || len(value) > 19 || (len(value) > 1 && value[0] == '0') {
		return 0, ErrInvalidTimestamp
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return 0, ErrInvalidTimestamp
		}
	}
	seconds, err := strconv.ParseInt(value, 10, 64)
	if err != nil || seconds < 0 {
		return 0, ErrInvalidTimestamp
	}
	return seconds, nil
}

// withinTolerance reports whether seconds (Unix UTC seconds) is within
// symmetric tolerance of now without signed time.Duration negation overflow
// or time.Unix internal-seconds wraparound.
func withinTolerance(now time.Time, seconds int64, tolerance time.Duration) bool {
	if tolerance <= 0 {
		return false
	}
	nowSec := now.Unix()
	nowNsec := int64(now.Nanosecond())
	tolSec := int64(tolerance / time.Second)
	tolNsec := int64(tolerance % time.Second)

	if seconds <= nowSec {
		if nowNsec > tolNsec {
			if tolSec == 0 {
				return false
			}
			tolSec--
		}
		if nowSec < math.MinInt64+tolSec {
			return true
		}
		return seconds >= nowSec-tolSec
	}
	if nowNsec+tolNsec >= int64(time.Second) {
		tolSec++
	}
	if nowSec > math.MaxInt64-tolSec {
		return true
	}
	return seconds <= nowSec+tolSec
}

func decodeSingleSignature(header string) ([]byte, error) {
	prefix := SignatureVersion + ","
	if !strings.HasPrefix(header, prefix) || strings.Count(header, ",") != 1 {
		return nil, ErrInvalidSignature
	}
	encoded := strings.TrimPrefix(header, prefix)
	if encoded == "" || strings.ContainsAny(encoded, " \t\r\n") {
		return nil, ErrInvalidSignature
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(decoded) != sha256.Size {
		return nil, ErrInvalidSignature
	}
	if base64.StdEncoding.EncodeToString(decoded) != encoded {
		return nil, ErrInvalidSignature
	}
	return decoded, nil
}
