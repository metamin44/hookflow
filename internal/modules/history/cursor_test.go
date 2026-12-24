package history

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"
)

func testCodec(t *testing.T, token string) *Codec {
	t.Helper()
	codec, err := NewCodec(KeyFromToken(token))
	if err != nil {
		t.Fatalf("NewCodec() = %v", err)
	}
	return codec
}

func TestCursorRoundTrip(t *testing.T) {
	codec := testCodec(t, "whf_test_token")
	position := time.Date(2026, 1, 2, 3, 4, 5, 123456000, time.UTC)
	value, err := codec.Encode(Cursor{
		Kind:           CursorEvents,
		OrganizationID: "0190f5b0-0000-7000-8000-000000000001",
		Filters:        EventFilter{Type: "order.created"}.Fingerprint(),
		Time:           position,
		ID:             "0190f5b0-0000-7000-8000-000000000002",
	})
	if err != nil {
		t.Fatalf("Encode() = %v", err)
	}
	if strings.Contains(value, "|") || strings.Contains(strings.ToLower(value), "created_at") {
		t.Fatalf("cursor leaks implementation detail: %q", value)
	}
	decoded, err := codec.Decode(value)
	if err != nil {
		t.Fatalf("Decode() = %v", err)
	}
	if decoded.Version != cursorVersion || decoded.Kind != CursorEvents ||
		decoded.OrganizationID != "0190f5b0-0000-7000-8000-000000000001" ||
		decoded.ID != "0190f5b0-0000-7000-8000-000000000002" ||
		!decoded.Time.Equal(position) {
		t.Fatalf("decoded cursor = %+v", decoded)
	}
}

func TestCursorRejectsTamperingAndForeignKeys(t *testing.T) {
	codec := testCodec(t, "whf_test_token")
	value, err := codec.Encode(Cursor{
		Kind:           CursorDeliveries,
		OrganizationID: "0190f5b0-0000-7000-8000-000000000001",
		Filters:        DeliveryFilter{State: StatePending}.Fingerprint(),
		Time:           time.Now().UTC(),
		ID:             "0190f5b0-0000-7000-8000-000000000002",
	})
	if err != nil {
		t.Fatalf("Encode() = %v", err)
	}

	for _, testCase := range []struct {
		name  string
		value string
	}{
		{"empty", ""},
		{"missing signature", strings.SplitN(value, ".", 2)[0]},
		{"extra part", value + ".extra"},
		{"invalid base64", "%%%." + strings.SplitN(value, ".", 2)[1]},
		{"truncated signature", value[:len(value)-1]},
		{"flipped payload", flipByte(value, 3)},
		{"flipped signature", flipByte(value, len(value)-3)},
	} {
		if _, err := codec.Decode(testCase.value); err == nil {
			t.Fatalf("%s cursor was accepted", testCase.name)
		}
	}

	other := testCodec(t, "whf_other_token")
	if _, err := other.Decode(value); err == nil {
		t.Fatal("cursor signed for another credential was accepted")
	}
}

func TestCursorRejectsNonCanonicalBase64Encodings(t *testing.T) {
	codec := testCodec(t, "whf_test_token")
	value, err := codec.Encode(Cursor{
		Kind:           CursorOrgEvents,
		OrganizationID: "0190f5b0-0000-7000-8000-000000000001",
		Filters:        EventFilter{Type: "order.created"}.Fingerprint(),
		Time:           time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC),
		ID:             "0190f5b0-0000-7000-8000-000000000002",
	})
	if err != nil {
		t.Fatalf("Encode() = %v", err)
	}
	parts := strings.Split(value, ".")
	if len(parts) != 2 {
		t.Fatalf("unexpected cursor format: %q", value)
	}
	payloadSeg, sigSeg := parts[0], parts[1]

	// 1. Signature (32 bytes -> 43 raw base64url chars, 2 trailing pad bits):
	//    Mutating the final character to a value that decodes to the exact same
	//    32 signature bytes (non-zero trailing pad bits) must still be rejected.
	canonicalSigBytes, err := base64.RawURLEncoding.DecodeString(sigSeg)
	if err != nil {
		t.Fatalf("decode canonical signature: %v", err)
	}
	sigAlt := findSameBytesLastCharMutation(t, sigSeg, canonicalSigBytes)
	if _, err := codec.Decode(payloadSeg + "." + sigAlt); !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("non-canonical signature encoding was accepted: err=%v", err)
	}

	// 2. Payload with non-multiple-of-3 byte length (non-zero trailing pad bits):
	//    Find a valid cursor whose JSON payload length % 3 != 0, mutate the last
	//    character so permissive decoding yields identical bytes, and verify rejection.
	var nonAlignedCursor string
	for _, suffix := range []string{"", "a", "ab"} {
		candidate, encErr := codec.Encode(Cursor{
			Kind:           CursorOrgEvents,
			OrganizationID: "0190f5b0-0000-7000-8000-000000000001",
			Filters:        EventFilter{Type: "order.created" + suffix}.Fingerprint(),
			Time:           time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC),
			ID:             "0190f5b0-0000-7000-8000-000000000002",
		})
		if encErr != nil {
			t.Fatalf("Encode(%q) = %v", suffix, encErr)
		}
		p := strings.SplitN(candidate, ".", 2)[0]
		raw, decErr := base64.RawURLEncoding.DecodeString(p)
		if decErr != nil {
			t.Fatalf("decode payload: %v", decErr)
		}
		if len(raw)%3 != 0 {
			nonAlignedCursor = candidate
			break
		}
	}
	if nonAlignedCursor == "" {
		t.Fatal("failed to construct cursor with non-3-byte-aligned payload")
	}
	naParts := strings.Split(nonAlignedCursor, ".")
	canonicalPayloadBytes, err := base64.RawURLEncoding.DecodeString(naParts[0])
	if err != nil {
		t.Fatalf("decode non-aligned payload: %v", err)
	}
	payloadAlt := findSameBytesLastCharMutation(t, naParts[0], canonicalPayloadBytes)
	if _, err := codec.Decode(payloadAlt + "." + naParts[1]); !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("non-canonical payload encoding was accepted: err=%v", err)
	}

	// 3. Embedded line breaks (\r, \n) and explicit '=' padding must be rejected on both segments.
	for _, tc := range []struct {
		name   string
		cursor string
	}{
		{"newline in payload", payloadSeg[:4] + "\n" + payloadSeg[4:] + "." + sigSeg},
		{"crlf in signature", payloadSeg + "." + sigSeg[:4] + "\r\n" + sigSeg[4:]},
		{"padded payload", payloadSeg + "=." + sigSeg},
		{"padded signature", payloadSeg + "." + sigSeg + "="},
	} {
		if _, err := codec.Decode(tc.cursor); !errors.Is(err, ErrInvalidCursor) {
			t.Fatalf("%s cursor was accepted: err=%v", tc.name, err)
		}
	}
}

func findSameBytesLastCharMutation(t *testing.T, segment string, wantBytes []byte) string {
	t.Helper()
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	prefix := segment[:len(segment)-1]
	last := segment[len(segment)-1]
	for i := 0; i < len(alphabet); i++ {
		if alphabet[i] == last {
			continue
		}
		mutated := prefix + string(alphabet[i])
		decoded, err := base64.RawURLEncoding.DecodeString(mutated)
		if err == nil && bytes.Equal(decoded, wantBytes) {
			return mutated
		}
	}
	t.Fatalf("no same-bytes last-character mutation found for segment len=%d", len(segment))
	return ""
}

func TestCursorStringValueRoundTrip(t *testing.T) {
	codec := testCodec(t, "whf_test_token")
	value, err := codec.Encode(Cursor{
		Kind:           CursorEndpointSubscriptions,
		OrganizationID: "0190f5b0-0000-7000-8000-000000000001",
		ResourceID:     "0190f5b0-0000-7000-8000-000000000009",
		Value:          "order.created",
		ID:             "0190f5b0-0000-7000-8000-000000000002",
	})
	if err != nil {
		t.Fatalf("Encode() = %v", err)
	}
	decoded, err := codec.Decode(value)
	if err != nil {
		t.Fatalf("Decode() = %v", err)
	}
	if decoded.Kind != CursorEndpointSubscriptions ||
		decoded.ResourceID != "0190f5b0-0000-7000-8000-000000000009" ||
		decoded.Value != "order.created" ||
		decoded.ID != "0190f5b0-0000-7000-8000-000000000002" {
		t.Fatalf("decoded cursor = %+v", decoded)
	}
}

func TestCursorAuditLogsRoundTrip(t *testing.T) {
	codec := testCodec(t, "whf_test_token")
	occurredAt := time.Date(2026, 12, 1, 10, 0, 0, 123000, time.UTC)
	fp := Fingerprint(CursorAuditLogs, "endpoint.created", "", "", "", "", "", "")
	value, err := codec.Encode(Cursor{
		Kind:           CursorAuditLogs,
		OrganizationID: "0190f5b0-0000-7000-8000-000000000001",
		Filters:        fp,
		Time:           occurredAt,
		ID:             "0190f5b0-0000-7000-8000-000000000002",
	})
	if err != nil {
		t.Fatalf("Encode() = %v", err)
	}
	decoded, err := codec.Decode(value)
	if err != nil {
		t.Fatalf("Decode() = %v", err)
	}
	if decoded.Kind != CursorAuditLogs ||
		decoded.OrganizationID != "0190f5b0-0000-7000-8000-000000000001" ||
		decoded.Filters != fp ||
		!decoded.Time.Equal(occurredAt) ||
		decoded.ID != "0190f5b0-0000-7000-8000-000000000002" {
		t.Fatalf("decoded cursor = %+v", decoded)
	}
}

func TestNewCodecRequiresLongKey(t *testing.T) {
	if _, err := NewCodec(make([]byte, 31)); err == nil {
		t.Fatal("short cursor key was accepted")
	}
	if _, err := NewCodec(make([]byte, 32)); err != nil {
		t.Fatalf("NewCodec() = %v", err)
	}
}

func TestFingerprintIsUnambiguous(t *testing.T) {
	first := Fingerprint(CursorEvents, "ab", "c")
	second := Fingerprint(CursorEvents, "a", "bc")
	if first == second {
		t.Fatalf("fingerprints collided: %q", first)
	}
	if Fingerprint(CursorEvents, "", "") == Fingerprint(CursorEvents) {
		t.Fatal("empty filter fields collapsed into an absent filter")
	}
	if (EventFilter{}).Fingerprint() == (EventFilter{Type: "x"}).Fingerprint() {
		t.Fatal("event filter change was not reflected in the fingerprint")
	}
	if (DeliveryFilter{}).Fingerprint() == (DeliveryFilter{EventID: "0190f5b0-0000-7000-8000-000000000001"}).Fingerprint() {
		t.Fatal("delivery event_id filter change was not reflected in the fingerprint")
	}
	if (DeliveryFilter{EventID: "0190f5b0-0000-7000-8000-000000000001"}).Fingerprint() ==
		(DeliveryFilter{EventID: "0190f5b0-0000-7000-8000-000000000002"}).Fingerprint() {
		t.Fatal("distinct delivery event_id filters collided in fingerprint")
	}
}

func flipByte(value string, index int) string {
	replacement := byte('A')
	if value[index] == 'A' {
		replacement = 'B'
	}
	raw := []byte(value)
	raw[index] = replacement
	return string(raw)
}
