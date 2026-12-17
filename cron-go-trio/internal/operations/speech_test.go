package operations

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/redis/go-redis/v9"
)

func TestSessionRotationFencesLatePayloads(t *testing.T) {
	const prefix = "twitch:99:tts:"
	var batches []int
	eval := func(ctx context.Context, script string, keys []string, args ...any) *redis.Cmd {
		result := redis.NewCmd(ctx)
		switch script {
		case resetSession:
			expected := []string{prefix + "session", prefix + "queue", prefix + "processing", prefix + "connected", prefix + "last_cleanup", prefix + "queue:data:orphan"}
			if !slices.Equal(keys, expected) || args[0] != "next" {
				t.Fatal(keys, args)
			}
			values := []any{"previous", "🎤", "🎤"}
			for i := range 128 {
				values = append(values, fmt.Sprint(i))
			}
			result.SetVal(values)
		case cleanOld:
			if len(batches) == 0 && keys[0] != prefix+"queue:data:🎤" {
				t.Fatal(keys)
			}
			if len(args) != 1 || args[0] != "previous" {
				t.Fatal("unfenced payload cleanup")
			}
			batches = append(batches, len(keys))
			result.SetVal(int64(1))
		default:
			t.Fatal("unexpected script")
		}
		return result
	}
	if err := rotateSession(t.Context(), eval, prefix, "next", []string{prefix + "queue:data:orphan"}); err != nil || !slices.Equal(batches, []int{128, 1}) {
		t.Fatal(err, batches)
	}
	calls := 0
	fail := func(ctx context.Context, _ string, _ []string, _ ...any) *redis.Cmd {
		calls++
		result := redis.NewCmd(ctx)
		result.SetErr(errors.New("redis outage"))
		return result
	}
	if err := rotateSession(t.Context(), fail, prefix, "next", nil); err == nil || calls != 1 {
		t.Fatal("cleanup after failed rotation")
	}
}
