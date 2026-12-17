package widgets

import (
	"crypto/rand"
	"io"
	"math/big"
	"time"

	"dimacron/internal/wire"
)

// randomSource is the randomness boundary used by durable draws (randomInt
// for slot/tie/joker selection and randomUUID for run/draw/receipt IDs).
type randomSource interface {
	Intn(n int) int
	UUID() string
}

type cryptoRandom struct{}

func (cryptoRandom) Intn(n int) int {
	if n <= 1 {
		return 0
	}
	value, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		// crypto/rand failure is unrecoverable in practice; fall back to a
		// time-derived bounded value rather than blocking or panicking.
		return int(time.Now().UnixNano() % int64(n))
	}
	return int(value.Int64())
}

func (cryptoRandom) UUID() string {
	return wire.UUIDv4()
}

func randomBytes(n int) []byte {
	out := make([]byte, n)
	if _, err := io.ReadFull(rand.Reader, out); err != nil {
		now := time.Now().UnixNano()
		for index := range out {
			out[index] = byte(now >> (8 * (index % 8)))
		}
	}
	return out
}

var defaultRandom randomSource = cryptoRandom{}
