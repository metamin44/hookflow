package eventtype

import (
	"strings"
	"testing"
)

func TestValid(t *testing.T) {
	t.Parallel()

	valid := []string{
		"a",
		"order.created",
		"invoice_paid-v2.0",
		strings.Repeat("a", MaxLength),
	}
	for _, value := range valid {
		if !Valid(value) {
			t.Fatalf("Valid(%q) = false, want true", value)
		}
	}

	invalid := []string{
		"",
		strings.Repeat("a", MaxLength+1),
		"Order.created",
		"order.*",
		"order created",
		"order/created",
		"order:created",
		"évent.created",
	}
	for _, value := range invalid {
		if Valid(value) {
			t.Fatalf("Valid(%q) = true, want false", value)
		}
	}
}
