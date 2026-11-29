// Package id provides application-generated UUIDv7 entity identifiers.
package id

import (
	"crypto/rand"
	"fmt"
	"time"
)

// NewV7 returns a cryptographically random RFC 9562 UUIDv7 string. The
// timestamp is descriptive only; callers must use database timestamp columns
// for scheduling and ordering.
func NewV7() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", fmt.Errorf("generate UUIDv7: %w", err)
	}

	milliseconds := time.Now().UnixMilli()
	if milliseconds < 0 {
		milliseconds = 0
	}
	ts := uint64(milliseconds)
	value[0] = byte(ts >> 40)
	value[1] = byte(ts >> 32)
	value[2] = byte(ts >> 24)
	value[3] = byte(ts >> 16)
	value[4] = byte(ts >> 8)
	value[5] = byte(ts)
	value[6] = (value[6] & 0x0f) | 0x70
	value[8] = (value[8] & 0x3f) | 0x80

	return fmt.Sprintf("%x-%x-%x-%x-%x",
		value[0:4], value[4:6], value[6:8], value[8:10], value[10:16]), nil
}
