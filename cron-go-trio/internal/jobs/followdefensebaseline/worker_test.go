package followdefensebaseline

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"dimacron/internal/core"
	wt "dimacron/internal/workertest"
	"github.com/redis/go-redis/v9"
)

const due = "follow:defense:baseline:due"

func TestEntry(t *testing.T) {
	wt.Entry(t, Run, `{"worker":"follow-defense-baseline"}`, "follow-defense-baseline", true)
}

func TestBacklogAndBurstAtEightChannels(t *testing.T) {
	r := wt.New(t)
	now := r.Now().UnixMilli()
	var polls, claims, published, rescheduled int
	stores(t, r, func(cmd redis.Cmder) error {
		args := cmd.Args()
		channel := fmt.Sprint(polls)
		switch cmd.Name() {
		case "eval":
			if args[3] != due || args[4] != now || polls != 0 {
				t.Errorf("health snapshot %v", args)
			}
			cmd.(*redis.Cmd).SetVal([]any{int64(9), fmt.Sprint(now - 2345)})
		case "zrange":
			polls++
			if fmt.Sprint(args) != "[zrange "+due+" 0 0 withscores]" || polls > 8 {
				return fmt.Errorf("unexpected poll %d: %v", polls, args)
			}
			cmd.(*redis.ZSliceCmd).SetVal([]redis.Z{{Member: fmt.Sprint(polls), Score: float64(now)}})
		case "zadd":
			if args[1] != due || args[3] != channel {
				t.Errorf("wrong due member %v", args)
			}
			switch args[2] {
			case float64(now + 60000):
				claims++
				if claims != polls || published != claims-1 {
					t.Errorf("out-of-order claim %v", args)
				}
			case float64(now + 3600000):
				rescheduled++
				if published != polls || rescheduled != polls {
					t.Errorf("early reschedule %v", args)
				}
			default:
				t.Errorf("unexpected score %v", args)
			}
		case "set":
			published++
			var baseline map[string]any
			if published != claims || args[1] != "follow:defense:baseline:"+channel || args[3] != "ex" || args[4] != int64(604800) ||
				json.Unmarshal(args[2].([]byte), &baseline) != nil || baseline["calculatedAt"] != float64(now) || baseline["attackThreshold"] != nil {
				t.Errorf("invalid baseline %v", args)
			}
		default:
			return fmt.Errorf("unexpected %s", cmd.Name())
		}
		return nil
	})
	if err := Run(r.Ctx, r.Env); err != nil {
		t.Fatal(err)
	}
	if polls != 8 || claims != 8 || published != 8 || rescheduled != 8 {
		t.Fatalf("polls %d claims %d published %d rescheduled %d", polls, claims, published, rescheduled)
	}
	r.Check(t, "worker/follow_defense_baseline.backlog_channels", wt.Sample{Value: 9})
	r.Check(t, "worker/follow_defense_baseline.oldest_due_age_ms", wt.Sample{Value: 2345})
	r.Check(t, "worker/follow_defense_baseline.batch_channels", slices.Repeat([]wt.Sample{{Value: 1, Outcome: "ok"}}, 8)...)
	r.Sleeps(t, time.Second)
	r.Watchdogs(t, 30*time.Second, 9)
}

func TestFailedPublishKeepsRetryReceiptAndOnlyCompletedPhases(t *testing.T) {
	for _, once := range []bool{false, true} {
		t.Run(fmt.Sprintf("once=%t", once), func(t *testing.T) {
			r := wt.New(t)
			if once {
				r.Env.Args = []string{"--once"}
			}
			r.StopAfter = 2
			now := r.Now().UnixMilli()
			var scores []float64
			var polls int
			stores(t, r, func(cmd redis.Cmder) error {
				switch cmd.Name() {
				case "eval":
					// A future "oldest due" is invalid. The pass should still run.
					cmd.(*redis.Cmd).SetVal([]any{int64(1), fmt.Sprint(now + 1)})
				case "zrange":
					polls++
					score := float64(now)
					if len(scores) > 0 {
						score = scores[0]
					}
					cmd.(*redis.ZSliceCmd).SetVal([]redis.Z{{Member: "7", Score: score}})
				case "zadd":
					scores = append(scores, cmd.Args()[2].(float64))
				case "set":
					return errors.New("publication failed")
				default:
					return fmt.Errorf("unexpected %s", cmd.Name())
				}
				return nil
			})
			err := Run(r.Ctx, r.Env)
			failed := wt.Sample{Outcome: "error"}
			if once {
				if !errors.Is(err, core.ErrPassFailed) || polls != 1 {
					t.Fatalf("error %v polls %d", err, polls)
				}
				r.Check(t, "worker/follow_defense_baseline.batch_channels", failed)
				r.Sleeps(t)
			} else {
				if err != nil || polls != 2 {
					t.Fatalf("error %v polls %d", err, polls)
				}
				r.Check(t, "worker/follow_defense_baseline.batch_channels", failed, wt.Sample{Outcome: "idle"})
				r.Sleeps(t, time.Second, time.Second)
			}
			if !slices.Equal(scores, []float64{float64(now + 60000)}) {
				t.Fatalf("retry receipts %v", scores)
			}
			r.Check(t, "worker/follow_defense_baseline.health_errors", wt.Sample{Value: 1, Outcome: "error"})
			r.Check(t, "worker/follow_defense_baseline.backlog_channels")
			for _, phase := range []string{"claimMs", "ledgerMs", "streamsMs", "attacksMs", "publishMs"} {
				r.Check(t, "queue_run/follow_defense_baseline.phase."+phase, failed)
			}
			r.Check(t, "queue_run/follow_defense_baseline.phase.rescheduleMs")
		})
	}
}
