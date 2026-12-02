package webhook_test

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"time"

	"github.com/metamin44/hookflow/sdk/go/webhook"
)

func ExampleNewVerifier() {
	secret := webhook.SecretPrefix + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x11}, webhook.SecretRawLength))
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	body := []byte(`{"event":"order.created"}`)

	headers, err := webhook.Sign("019372a0-4c6a-7000-8000-000000000005", secret, body, now)
	if err != nil {
		panic(err)
	}
	verifier, err := webhook.NewVerifier(secret, webhook.WithClock(func() time.Time { return now }))
	if err != nil {
		panic(err)
	}
	delivery, err := verifier.Verify(headers, body)
	if err != nil {
		panic(err)
	}
	fmt.Printf("verified id=%s bytes=%d\n", delivery.ID, len(delivery.Body))
	// Output: verified id=019372a0-4c6a-7000-8000-000000000005 bytes=25
}
