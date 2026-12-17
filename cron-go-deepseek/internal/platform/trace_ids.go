package platform

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"sync/atomic"
	"time"
)

const traceSampleThreshold = uint64(42949673) // ~1% of 2^32, matching TS sampling

var traceFallbackCounter atomic.Uint64

// NewTraceID returns a random 32-char lowercase hex trace ID, matching
// randomBytes(16).toString('hex') in telemetry.ts.
func NewTraceID() string { return randomHex(16) }

// NewSpanID returns a random 16-char lowercase hex span ID, matching
// randomBytes(8).toString('hex') in telemetry.ts.
func NewSpanID() string { return randomHex(8) }

// SampleTrace implements the TS Math.random() < 0.01 trace sampling rule.
func SampleTrace() bool {
	var raw [4]byte
	if _, err := rand.Read(raw[:]); err != nil {
		seed := make([]byte, 24)
		binary.BigEndian.PutUint64(seed[:8], uint64(time.Now().UnixNano()))
		binary.BigEndian.PutUint64(seed[8:16], traceFallbackCounter.Add(1))
		sum := sha256.Sum256(seed)
		copy(raw[:], sum[:4])
	}
	return uint64(binary.BigEndian.Uint32(raw[:])) < traceSampleThreshold
}

func randomHex(nBytes int) string {
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		seed := make([]byte, 24)
		binary.BigEndian.PutUint64(seed[:8], uint64(time.Now().UnixNano()))
		binary.BigEndian.PutUint64(seed[8:16], traceFallbackCounter.Add(1))
		sum := sha256.Sum256(seed)
		copy(buf, sum[:])
	}
	return hex.EncodeToString(buf)
}
