package defense

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
)

func TestSummaryConcurrentClaimAndReplay(t *testing.T) {
	var mu sync.Mutex
	remaining := int64(2)
	owner := ""
	started, release := make(chan struct{}), make(chan struct{})
	d := summaryDelivery{
		now:         func() int64 { return 100000 },
		preferences: func(context.Context, string) (preference, error) { return preference{true, "en"}, nil },
		claim: func(ctx context.Context, channel, token string) (M, error) {
			mu.Lock()
			defer mu.Unlock()
			if owner != "" || remaining == 0 {
				return nil, nil
			}
			owner = token
			return M{"count": remaining, "id": "wave", "notBefore": 100000}, nil
		},
		ack: func(ctx context.Context, channel, token string, snapshot M, completed bool) error {
			mu.Lock()
			defer mu.Unlock()
			if owner != token {
				return errors.New("owner mismatch")
			}
			if completed {
				remaining -= integer(snapshot["count"])
			}
			owner = ""
			return nil
		},
		send: func(ctx context.Context, channel, message string) bool {
			if strings.HasPrefix(message, "2 additional follows were") {
				close(started)
				<-release
			} else if !strings.HasPrefix(message, "1 additional follow was") {
				t.Error(message)
			}
			return true
		},
	}
	done := make(chan error, 1)
	go func() {
		sent, err := d.deliver(t.Context(), "c")
		if err == nil && !sent {
			err = errors.New("first delivery failed")
		}
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("first delivery exited before sending: %v", err)
	}
	if sent, err := d.deliver(t.Context(), "c"); sent || err != nil {
		t.Error("second sender won", err)
	}
	mu.Lock()
	remaining++
	mu.Unlock()
	close(release)
	if err := <-done; err != nil || remaining != 1 {
		t.Fatal(err, remaining)
	}
	failed := d
	failed.send = func(context.Context, string, string) bool { return false }
	if sent, err := failed.deliver(t.Context(), "c"); sent || err != nil || remaining != 1 || owner != "" {
		t.Fatal(sent, err, remaining)
	}
	if sent, err := d.deliver(t.Context(), "c"); !sent || err != nil || remaining != 0 {
		t.Fatal(sent, err, remaining)
	}
	if sent, err := d.deliver(t.Context(), "c"); sent || err != nil {
		t.Fatal(sent, err)
	}
}

func TestSummaryOutcomesAndExpiry(t *testing.T) {
	now := int64(10000)
	enabled, completed := true, false
	reads, sends := 0, 0
	failure := errors.New("interrupted query")
	d := summaryDelivery{
		now:         func() int64 { return now },
		preferences: func(context.Context, string) (preference, error) { return preference{enabled, "es"}, nil },
		claim: func(context.Context, string, string) (M, error) {
			return M{"count": 12345, "notBefore": 10000, "attack": true}, nil
		},
		outcomes: func(context.Context, string, M) (*totals, error) {
			reads++
			if reads == 1 {
				return nil, failure
			}
			return &totals{125, 4775}, nil
		},
		send: func(ctx context.Context, ch, msg string) bool {
			sends++
			if msg != "Ataque: 12.345 anuncios de follow bloqueados; 125 cuentas baneadas hasta ahora. 4775 bans en cola." {
				t.Fatal(msg)
			}
			return true
		},
		ack: func(ctx context.Context, ch, token string, m M, success bool) error { completed = success; return nil },
	}
	if _, err := d.deliver(t.Context(), "c"); !errors.Is(err, failure) || completed {
		t.Fatal(err)
	}
	if ok, err := d.deliver(t.Context(), "c"); !ok || err != nil || !completed {
		t.Fatal(err)
	}
	enabled = false
	if ok, err := d.deliver(t.Context(), "c"); ok || err != nil || !completed {
		t.Fatal(err)
	}
	enabled = true
	now += 300001
	if ok, err := d.deliver(t.Context(), "c"); ok || err != nil || !completed || sends != 1 || reads != 2 {
		t.Fatal(err, reads, sends)
	}
	if text := summaryMessage(4900, "en", &totals{125, 4775}); text != "Attack: 4,900 follow announcements blocked; 125 accounts banned so far. 4,775 bans queued." {
		t.Fatal(text)
	}
	if !strings.Contains(summaryMessage(1, "es", nil), "¡Gracias") {
		t.Fatal("bad message")
	}
}
