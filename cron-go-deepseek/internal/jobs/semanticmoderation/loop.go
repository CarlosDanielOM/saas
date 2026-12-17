package semanticmoderation

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"dimacron/internal/platform"
)

type loopTaskDone struct {
	variation bool
	at        time.Time
}

func workerLog(env *platform.Env, ctx context.Context, message string, err error) {
	if env == nil || env.Log == nil {
		return
	}
	errorText := "unknown"
	if err != nil {
		errorText = err.Error()
	}
	_ = env.Log.Log(ctx, platform.LogLevelError, workerName, message, map[string]any{"error": errorText}, platform.LogOptions{
		Destination: platform.LogDestinationConsole,
	})
}

func runLoop(ctx context.Context, env *platform.Env, svc *Service, cfg Config, once bool) platform.Outcome {
	if ctx == nil {
		ctx = context.Background()
	}
	var clock platform.Clock = platform.RealClock{}
	if env != nil && env.Clock != nil {
		clock = env.Clock
	}
	delay := cfg.LoopDelay
	if delay <= 0 {
		delay = loopDelay
	}
	maintPeriod := cfg.MaintenancePeriod
	if maintPeriod <= 0 {
		maintPeriod = maintenancePeriod
	}
	throttle := cfg.VariationThrottle
	if throttle <= 0 {
		throttle = variationThrottle
	}
	reviewLimit := cfg.MaxReviews
	if reviewLimit <= 0 {
		reviewLimit = maxReviews
	}
	taskCtx := context.WithoutCancel(ctx)
	done := make(chan loopTaskDone, 16)
	var wg sync.WaitGroup
	var processed atomic.Int64
	active := 0
	variationActive := false
	maintenanceAt := time.Time{}
	variationAt := time.Time{}

	drain := func() {
		for {
			select {
			case event := <-done:
				if event.variation {
					variationActive = false
					variationAt = event.at.Add(throttle)
				} else {
					active--
				}
			default:
				return
			}
		}
	}

	for ctx.Err() == nil {
		drain()
		now := clock.Now()
		if !now.Before(maintenanceAt) {
			if err := svc.MaintainSemanticDecisions(taskCtx); err != nil {
				workerLog(env, taskCtx, "semantic-moderation maintenance failed", err)
			}
			maintenanceAt = clock.Now().Add(maintPeriod)
			drain()
		}
		now = clock.Now()
		if !variationActive && !now.Before(variationAt) && ctx.Err() == nil {
			variationActive = true
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := svc.ProcessNextVariationJob(taskCtx); err != nil {
					workerLog(env, taskCtx, "variation-generation failed", err)
				}
				done <- loopTaskDone{variation: true, at: clock.Now()}
			}()
		}
		for active < reviewLimit && ctx.Err() == nil {
			active++
			wg.Add(1)
			go func() {
				defer wg.Done()
				processedFlag, err := svc.ProcessNextSemanticDecision(taskCtx)
				if err != nil {
					workerLog(env, taskCtx, "semantic-moderation review failed", err)
				}
				if processedFlag {
					processed.Add(1)
				}
				done <- loopTaskDone{variation: false, at: clock.Now()}
			}()
			if active >= reviewLimit {
				break
			}
		}
		if once {
			break
		}
		if err := clock.Sleep(ctx, delay); err != nil {
			break
		}
	}
	wg.Wait()
	return platform.Outcome{Events: int(processed.Load())}
}
