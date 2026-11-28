// Package eventtype defines the shared exact-match routing key syntax used by
// both event ingestion and endpoint subscriptions without cross-module coupling.
package eventtype

// MaxLength is the approved routing-key byte/character bound.
const MaxLength = 160

// Valid reports whether value is an exact lowercase event-type routing key
// containing only ASCII a-z, 0-9, '_', '.', and '-'. Wildcard, glob, and prefix
// syntax are not representable.
func Valid(value string) bool {
	if len(value) == 0 || len(value) > MaxLength {
		return false
	}
	for i := 0; i < len(value); i++ {
		b := value[i]
		if (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_' || b == '.' || b == '-' {
			continue
		}
		return false
	}
	return true
}
