package webhook

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const testDeliveryUUID = "22222222-2222-4222-8222-222222222222"

func syntheticSecret(seed byte) string {
	raw := make([]byte, SecretRawLength)
	for i := range raw {
		raw[i] = seed + byte(i)
	}
	return SecretPrefix + base64.StdEncoding.EncodeToString(raw)
}

func TestParseSecretExactFormat(t *testing.T) {
	secret := syntheticSecret(0x10)
	raw, err := ParseSecret(secret)
	if err != nil {
		t.Fatalf("ParseSecret valid: %v", err)
	}
	if len(raw) != SecretRawLength {
		t.Fatalf("len(raw) = %d, want %d", len(raw), SecretRawLength)
	}

	short31 := SecretPrefix + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x01}, 31))
	long33 := SecretPrefix + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x01}, 33))
	unpadded := strings.TrimRight(secret, "=")
	withNewline := secret[:20] + "\n" + secret[20:]

	invalid := []struct {
		name  string
		value string
	}{
		{"empty", ""},
		{"missing prefix", strings.TrimPrefix(secret, SecretPrefix)},
		{"wrong prefix", "sec_" + strings.TrimPrefix(secret, SecretPrefix)},
		{"empty payload", SecretPrefix},
		{"31 bytes", short31},
		{"33 bytes", long33},
		{"unpadded", unpadded},
		{"embedded newline", withNewline},
		{"embedded space", secret + " "},
		{"invalid base64", SecretPrefix + strings.Repeat("!", 44)},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseSecret(tc.value); !errors.Is(err, ErrInvalidSecret) {
				t.Fatalf("ParseSecret(%q) err = %v, want %v", tc.name, err, ErrInvalidSecret)
			}
		})
	}
}

func TestKnownAnswerVectorMatchesServerConstruction(t *testing.T) {
	// Known-answer vector constructed with deterministic 32-byte key (0x00..0x1f).
	rawKey := make([]byte, 32)
	for i := range rawKey {
		rawKey[i] = byte(i)
	}
	secret := SecretPrefix + base64.StdEncoding.EncodeToString(rawKey)
	body := []byte(`{"order_id":"ord_123","amount":4200}`)
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)

	headers, err := Sign(testDeliveryUUID, secret, body, now)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	// Independently compute expected HMAC-SHA256 over webhook-id.webhook-timestamp.body.
	mac := hmac.New(sha256.New, rawKey)
	mac.Write([]byte(testDeliveryUUID + ".1795521600." + string(body)))
	wantSig := "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))
	if got := headers.Get(HeaderSignature); got != wantSig {
		t.Fatalf("signature = %q, want %q", got, wantSig)
	}
	if got := headers.Get(HeaderTimestamp); got != "1795521600" {
		t.Fatalf("timestamp = %q, want 1795521600", got)
	}

	headers.Set(HeaderEventID, "11111111-1111-4111-8111-111111111111")
	headers.Set(HeaderDispatchSequence, "2")

	delivery, err := Verify(headers, body, secret, WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if delivery.ID != testDeliveryUUID {
		t.Fatalf("delivery.ID = %q, want %q", delivery.ID, testDeliveryUUID)
	}
	if !delivery.Timestamp.Equal(now) {
		t.Fatalf("delivery.Timestamp = %v, want %v", delivery.Timestamp, now)
	}
	if !bytes.Equal(delivery.Body, body) {
		t.Fatalf("delivery.Body = %q, want %q", delivery.Body, body)
	}
	if delivery.UntrustedEventID != "11111111-1111-4111-8111-111111111111" {
		t.Fatalf("UntrustedEventID = %q", delivery.UntrustedEventID)
	}
	if delivery.UntrustedDispatchSequence != "2" {
		t.Fatalf("UntrustedDispatchSequence = %q", delivery.UntrustedDispatchSequence)
	}

	// Verify the documented zero-key known-answer vector from
	// docs/guides/webhook-signature-verification.md.
	docSecret := "whsec_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	docHeaders, err := Sign(testDeliveryUUID, docSecret, body, now)
	if err != nil {
		t.Fatalf("Sign documented KAT: %v", err)
	}
	const wantDocSig = "v1,fV7sFcY12iFSp/mYOlnLDgnsq9rVaT4oRXE6iGT5+qY="
	if got := docHeaders.Get(HeaderSignature); got != wantDocSig {
		t.Fatalf("documented KAT signature = %q, want %q", got, wantDocSig)
	}
	if _, err := Verify(docHeaders, body, docSecret, WithClock(func() time.Time { return now })); err != nil {
		t.Fatalf("Verify documented KAT: %v", err)
	}
}

func TestZeroValueVerifierFailsClosed(t *testing.T) {
	var zero Verifier
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	headers, err := Sign(testDeliveryUUID, syntheticSecret(1), []byte(`{}`), now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zero.Verify(headers, []byte(`{}`)); !errors.Is(err, ErrNoSecrets) {
		t.Fatalf("zero.Verify err = %v, want %v", err, ErrNoSecrets)
	}
	req := httptest.NewRequest(http.MethodPost, "/webhooks", bytes.NewReader([]byte(`{}`)))
	req.Header = headers
	if _, err := zero.VerifyRequest(req); !errors.Is(err, ErrNoSecrets) {
		t.Fatalf("zero.VerifyRequest err = %v, want %v", err, ErrNoSecrets)
	}
	if zero.effectiveTolerance() != DefaultTolerance {
		t.Fatalf("zero effectiveTolerance = %v, want %v", zero.effectiveTolerance(), DefaultTolerance)
	}
}

func TestRotationAcceptsCurrentAndPreviousSecrets(t *testing.T) {
	oldSecret := syntheticSecret(0x20)
	newSecret := syntheticSecret(0x60)
	otherSecret := syntheticSecret(0x90)
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	body := []byte(`{"status":"paid"}`)

	verifier, err := NewVerifier(
		newSecret,
		WithPreviousSecrets(oldSecret),
		WithClock(func() time.Time { return now }),
	)
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}

	oldHeaders, err := Sign(testDeliveryUUID, oldSecret, body, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifier.Verify(oldHeaders, body); err != nil {
		t.Fatalf("previous secret rejected: %v", err)
	}

	newHeaders, err := Sign(testDeliveryUUID, newSecret, body, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifier.Verify(newHeaders, body); err != nil {
		t.Fatalf("current secret rejected: %v", err)
	}

	otherHeaders, err := Sign(testDeliveryUUID, otherSecret, body, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifier.Verify(otherHeaders, body); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("unknown secret err = %v, want %v", err, ErrInvalidSignature)
	}
}

func TestVerifyRejectsTamperingAndMultiSignature(t *testing.T) {
	secret := syntheticSecret(0x30)
	otherSecret := syntheticSecret(0x70)
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	body := []byte(`{"a":1,"b":2}`)

	validHeaders, err := Sign(testDeliveryUUID, secret, body, now)
	if err != nil {
		t.Fatal(err)
	}
	otherHeaders, err := Sign(testDeliveryUUID, otherSecret, body, now)
	if err != nil {
		t.Fatal(err)
	}

	verifier, err := NewVerifier(secret, WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}

	clone := func() http.Header {
		return validHeaders.Clone()
	}

	cases := []struct {
		name    string
		mutate  func(http.Header)
		body    []byte
		wantErr error
	}{
		{
			name:    "tampered body",
			mutate:  func(http.Header) {},
			body:    []byte(`{"a":1,"b":3}`),
			wantErr: ErrInvalidSignature,
		},
		{
			name:    "reformatted json whitespace",
			mutate:  func(http.Header) {},
			body:    []byte(`{ "a": 1, "b": 2 }`),
			wantErr: ErrInvalidSignature,
		},
		{
			name:    "wrong delivery id",
			mutate:  func(h http.Header) { h.Set(HeaderID, "33333333-3333-4333-8333-333333333333") },
			body:    body,
			wantErr: ErrInvalidSignature,
		},
		{
			name:    "wrong timestamp",
			mutate:  func(h http.Header) { h.Set(HeaderTimestamp, "1795521601") },
			body:    body,
			wantErr: ErrInvalidSignature,
		},
		{
			name: "multi signature rejected",
			mutate: func(h http.Header) {
				h.Set(HeaderSignature, h.Get(HeaderSignature)+" "+otherHeaders.Get(HeaderSignature))
			},
			body:    body,
			wantErr: ErrInvalidSignature,
		},
		{
			name:    "wrong scheme prefix",
			mutate:  func(h http.Header) { h.Set(HeaderSignature, "v2,"+strings.TrimPrefix(h.Get(HeaderSignature), "v1,")) },
			body:    body,
			wantErr: ErrInvalidSignature,
		},
		{
			name:    "missing id header",
			mutate:  func(h http.Header) { h.Del(HeaderID) },
			body:    body,
			wantErr: ErrMissingHeader,
		},
		{
			name:    "duplicate id header",
			mutate:  func(h http.Header) { h.Add(HeaderID, testDeliveryUUID) },
			body:    body,
			wantErr: ErrMissingHeader,
		},
		{
			name:    "missing timestamp header",
			mutate:  func(h http.Header) { h.Del(HeaderTimestamp) },
			body:    body,
			wantErr: ErrMissingHeader,
		},
		{
			name:    "missing signature header",
			mutate:  func(h http.Header) { h.Del(HeaderSignature) },
			body:    body,
			wantErr: ErrMissingHeader,
		},
		{
			name:    "uppercase uuid rejected",
			mutate:  func(h http.Header) { h.Set(HeaderID, "AAAAAAAA-2222-4222-8222-222222222222") },
			body:    body,
			wantErr: ErrInvalidID,
		},
		{
			name:    "leading zero timestamp",
			mutate:  func(h http.Header) { h.Set(HeaderTimestamp, "01795521600") },
			body:    body,
			wantErr: ErrInvalidTimestamp,
		},
		{
			name:    "non-digit timestamp",
			mutate:  func(h http.Header) { h.Set(HeaderTimestamp, "1795521600s") },
			body:    body,
			wantErr: ErrInvalidTimestamp,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := clone()
			tc.mutate(h)
			if _, err := verifier.Verify(h, tc.body); !errors.Is(err, tc.wantErr) {
				t.Fatalf("Verify err = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestTimestampToleranceBoundaries(t *testing.T) {
	secret := syntheticSecret(0x40)
	signedAt := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	body := []byte(`{"ok":true}`)
	headers, err := Sign(testDeliveryUUID, secret, body, signedAt)
	if err != nil {
		t.Fatal(err)
	}

	at := func(offset time.Duration) error {
		_, err := Verify(headers, body, secret, WithClock(func() time.Time { return signedAt.Add(offset) }))
		return err
	}

	if err := at(DefaultTolerance); err != nil {
		t.Fatalf("exact +5m rejected: %v", err)
	}
	if err := at(-DefaultTolerance); err != nil {
		t.Fatalf("exact -5m rejected: %v", err)
	}
	if err := at(DefaultTolerance + time.Second); !errors.Is(err, ErrTimestampOutsideTolerance) {
		t.Fatalf("+5m1s err = %v, want %v", err, ErrTimestampOutsideTolerance)
	}
	if err := at(-DefaultTolerance - time.Second); !errors.Is(err, ErrTimestampOutsideTolerance) {
		t.Fatalf("-5m1s err = %v, want %v", err, ErrTimestampOutsideTolerance)
	}
	if err := at(DefaultTolerance + time.Nanosecond); !errors.Is(err, ErrTimestampOutsideTolerance) {
		t.Fatalf("+5m1ns err = %v, want %v", err, ErrTimestampOutsideTolerance)
	}
	if err := at(-DefaultTolerance - time.Nanosecond); !errors.Is(err, ErrTimestampOutsideTolerance) {
		t.Fatalf("-5m1ns err = %v, want %v", err, ErrTimestampOutsideTolerance)
	}
}

func TestTimestampOverflowAndExtremeBoundaries(t *testing.T) {
	secret := syntheticSecret(0x41)
	rawKey, err := ParseSecret(secret)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	body := []byte(`{"ok":true}`)

	signRawTimestamp := func(ts string) http.Header {
		mac := hmac.New(sha256.New, rawKey)
		mac.Write(canonicalInput(testDeliveryUUID, ts, body))
		h := make(http.Header, 3)
		h.Set(HeaderID, testDeliveryUUID)
		h.Set(HeaderTimestamp, ts)
		h.Set(HeaderSignature, SignatureVersion+","+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
		return h
	}

	overflowBoundary := fmt.Sprintf("%d", now.Unix()+9223372037)
	cases := []struct {
		name      string
		timestamp string
		clock     time.Time
		tolerance time.Duration
	}{
		{"far future 12000000000", "12000000000", now, DefaultTolerance},
		{"max int64 timestamp", "9223372036854775807", now, DefaultTolerance},
		{"max int64 with max tolerance", "9223372036854775807", now, time.Duration(math.MaxInt64)},
		{"exact int64 duration negation boundary", overflowBoundary, now, DefaultTolerance},
		{"epoch zero at 2026 clock", "0", now, DefaultTolerance},
		{"epoch zero at zero time clock", "0", time.Time{}, DefaultTolerance},
		{"just past +292y with max tolerance", overflowBoundary, now, time.Duration(math.MaxInt64)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			headers := signRawTimestamp(tc.timestamp)
			_, err := Verify(
				headers,
				body,
				secret,
				WithClock(func() time.Time { return tc.clock }),
				WithTolerance(tc.tolerance),
			)
			if !errors.Is(err, ErrTimestampOutsideTolerance) {
				t.Fatalf("Verify(%s) err = %v, want %v", tc.timestamp, err, ErrTimestampOutsideTolerance)
			}
		})
	}

	// Valid timestamp within max int64 tolerance must still succeed.
	validHeaders := signRawTimestamp(fmt.Sprintf("%d", now.Unix()+100))
	if _, err := Verify(
		validHeaders,
		body,
		secret,
		WithClock(func() time.Time { return now }),
		WithTolerance(time.Duration(math.MaxInt64)),
	); err != nil {
		t.Fatalf("valid timestamp with MaxInt64 tolerance rejected: %v", err)
	}

	// Direct helper checks for zero/negative tolerance and sub-second precision.
	if withinTolerance(now, now.Unix(), 0) {
		t.Fatal("withinTolerance accepted zero tolerance")
	}
	if withinTolerance(now, now.Unix(), -time.Second) {
		t.Fatal("withinTolerance accepted negative tolerance")
	}
	if withinTolerance(now, now.Unix(), time.Duration(math.MinInt64)) {
		t.Fatal("withinTolerance accepted MinInt64 tolerance")
	}
	if !withinTolerance(now.Add(500*time.Millisecond), now.Unix(), 500*time.Millisecond) {
		t.Fatal("withinTolerance rejected exact sub-second +500ms")
	}
	if withinTolerance(now.Add(501*time.Millisecond), now.Unix(), 500*time.Millisecond) {
		t.Fatal("withinTolerance accepted +501ms > 500ms")
	}
	if !withinTolerance(now.Add(-500*time.Millisecond), now.Unix(), 500*time.Millisecond) {
		t.Fatal("withinTolerance rejected exact sub-second -500ms")
	}
	if withinTolerance(now.Add(-501*time.Millisecond), now.Unix(), 500*time.Millisecond) {
		t.Fatal("withinTolerance accepted -501ms > 500ms")
	}
}

func TestVerifyRequestBodyLimit(t *testing.T) {
	secret := syntheticSecret(0x50)
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	body := bytes.Repeat([]byte("a"), 128)
	headers, err := Sign(testDeliveryUUID, secret, body, now)
	if err != nil {
		t.Fatal(err)
	}

	verifier, err := NewVerifier(
		secret,
		WithMaxBodyBytes(64),
		WithClock(func() time.Time { return now }),
	)
	if err != nil {
		t.Fatal(err)
	}

	// Oversize Content-Length rejected immediately.
	req := httptest.NewRequest(http.MethodPost, "/webhooks", bytes.NewReader(body))
	req.Header = headers.Clone()
	if _, err := verifier.VerifyRequest(req); !errors.Is(err, ErrBodyTooLarge) {
		t.Fatalf("oversize Content-Length err = %v, want %v", err, ErrBodyTooLarge)
	}

	// Unknown Content-Length (-1) still capped by LimitReader.
	chunked := httptest.NewRequest(http.MethodPost, "/webhooks", bytes.NewReader(body))
	chunked.ContentLength = -1
	chunked.Header = headers.Clone()
	if _, err := verifier.VerifyRequest(chunked); !errors.Is(err, ErrBodyTooLarge) {
		t.Fatalf("oversize chunked body err = %v, want %v", err, ErrBodyTooLarge)
	}

	// Within limit succeeds.
	smallBody := []byte(`{"id":"evt_1"}`)
	smallHeaders, err := Sign(testDeliveryUUID, secret, smallBody, now)
	if err != nil {
		t.Fatal(err)
	}
	okReq := httptest.NewRequest(http.MethodPost, "/webhooks", bytes.NewReader(smallBody))
	okReq.Header = smallHeaders
	got, err := verifier.VerifyRequest(okReq)
	if err != nil {
		t.Fatalf("valid VerifyRequest failed: %v", err)
	}
	if !bytes.Equal(got.Body, smallBody) {
		t.Fatalf("body = %q, want %q", got.Body, smallBody)
	}
}

func TestOptionsValidationAndSecretRedaction(t *testing.T) {
	secret := syntheticSecret(0x77)
	if _, err := NewVerifier(secret, WithTolerance(0)); !errors.Is(err, ErrInvalidOption) {
		t.Fatalf("zero tolerance err = %v, want %v", err, ErrInvalidOption)
	}
	if _, err := NewVerifier(secret, WithTolerance(-time.Second)); !errors.Is(err, ErrInvalidOption) {
		t.Fatalf("negative tolerance err = %v, want %v", err, ErrInvalidOption)
	}
	if _, err := NewVerifier(secret, WithMaxBodyBytes(0)); !errors.Is(err, ErrInvalidOption) {
		t.Fatalf("zero max body err = %v, want %v", err, ErrInvalidOption)
	}

	verifier, err := NewVerifier(secret)
	if err != nil {
		t.Fatal(err)
	}
	rawPart := strings.TrimPrefix(secret, SecretPrefix)
	if strings.Contains(fmt.Sprint(verifier), rawPart) || strings.Contains(fmt.Sprintf("%#v", verifier), rawPart) {
		t.Fatal("verifier string formatting exposed secret material")
	}
}

func TestVerifyRequestNilRequestAndBody(t *testing.T) {
	verifier, err := NewVerifier(syntheticSecret(0x88))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifier.VerifyRequest(nil); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("VerifyRequest(nil) err = %v, want %v", err, ErrInvalidSignature)
	}
	if _, err := verifier.VerifyRequest(&http.Request{}); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("VerifyRequest(nil Body) err = %v, want %v", err, ErrInvalidSignature)
	}
}
