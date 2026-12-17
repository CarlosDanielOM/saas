package lab

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"dimacron/internal/core"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type stores struct {
	client *mongo.Client
	cache  *redis.Client
}

func connect(ctx context.Context) (*stores, error) {
	if err := guard(os.Getenv); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	client, err := mongo.Connect(options.Client().ApplyURI(mongoURI).SetDirect(true))
	if err != nil {
		return nil, err
	}
	cache := redis.NewClient(&redis.Options{
		Addr: "redis:6379", DB: 0, Protocol: 2, MaxRetries: -1, ContextTimeoutEnabled: true,
	})
	st := &stores{client, cache}
	if err = client.Ping(ctx, nil); err == nil {
		err = cache.Ping(ctx).Err()
	}
	if err != nil {
		return nil, errors.Join(err, st.close())
	}
	return st, nil
}

func (st *stores) close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return errors.Join(st.cache.Close(), st.client.Disconnect(ctx))
}

type Suite struct {
	Name  string
	DB    *mongo.Database
	Redis *redis.Client

	worker   core.Worker
	st       *stores
	servers  []*httptest.Server
	ran      atomic.Bool
	injected atomic.Int32
	last     atomic.Pointer[string]
}

// Record source locations instead of interpolating arbitrary failed assertions,
// which may wrap credentials, provider payloads or command output.
func (s *Suite) note(operation string) {
	var pcs [12]uintptr
	n := runtime.Callers(2, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	for {
		frame, more := frames.Next()
		if strings.Contains(frame.File, "/checks/cases/") {
			operation += fmt.Sprintf(" at %s:%d", filepath.Base(frame.File), frame.Line)
		}
		if !more {
			break
		}
	}
	s.last.Store(&operation)
}

func failure(err error) string {
	var exit *exec.ExitError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline exceeded"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, errUnexpectedHTTP):
		return "unexpected HTTP"
	case errors.As(err, &exit):
		return fmt.Sprintf("binary exit %d", exit.ExitCode())
	case errors.Is(err, core.ErrStartup):
		return "startup failed"
	case errors.Is(err, core.ErrWatchdog):
		return "watchdog"
	case errors.Is(err, core.ErrPassFailed):
		return "pass failed"
	default:
		return "case assertion or fixture failure"
	}
}

func (s *Suite) safe() error {
	if err := guard(os.Getenv); err != nil {
		return err
	}
	if s.st == nil || !slices.Contains(workers[:], s.Name) || s.Name != s.worker.Name ||
		s.DB == nil || s.DB.Client() != s.st.client || s.DB.Name() != dbName(s.worker.Name) ||
		s.Redis == nil || s.Redis != s.st.cache || s.Redis.Options().Addr != "redis:6379" || s.Redis.Options().DB != 0 {
		return errors.New("refusing to use unbound fixture stores")
	}
	return nil
}

// Reset is only valid on the worker's own handles, after supervisor shutdown.
// Production key names require the whole disposable DB 0 to be empty.
func (s *Suite) Reset(ctx context.Context) error {
	if err := s.safe(); err != nil {
		return err
	}
	if err := s.DB.Drop(ctx); err != nil {
		return fmt.Errorf("drop fixture database: %w", err)
	}
	if err := s.Redis.FlushDB(ctx).Err(); err != nil {
		return fmt.Errorf("clear disposable Redis DB 0: %w", err)
	}
	return nil
}

func (s *Suite) run(ctx context.Context, test check) (err error) {
	s.note("initial reset")
	defer func() {
		if recover() != nil {
			err = errors.New("case panicked")
		}
		for _, server := range s.servers {
			server.Close()
		}
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err = errors.Join(err, ctx.Err(), s.Reset(cleanup))
	}()
	if err := s.Reset(ctx); err != nil {
		return err
	}
	s.note("binary dry run")
	stdout, _, err := s.invoke(ctx, nil, "--dry-run")
	if err != nil {
		return fmt.Errorf("binary dry run: %w", err)
	}
	if strings.TrimSpace(stdout) == "" {
		return errors.New("binary dry run produced no stdout")
	}
	s.note("case setup")
	if err := test(ctx, s); err != nil {
		return err
	}
	if !s.ran.Load() {
		s.note("missing binary --once")
		return errors.New("case must exercise the candidate binary with --once")
	}
	return nil
}

// Run is the entry point of the standalone fixture executable. Validate both
// the independent case registry and the runtime registry before any writes.
func Run(ctx context.Context, all []core.Worker) error {
	if err := isolate(); err != nil {
		return err
	}
	if err := cases.validate(); err != nil {
		return err
	}
	if len(all) != len(workers) {
		return fmt.Errorf("expected %d runtime workers, got %d", len(workers), len(all))
	}
	for i, w := range all {
		if w.Name != workers[i] || w.Run == nil {
			return fmt.Errorf("expected runtime worker %s at position %d", workers[i], i)
		}
	}
	if err := subreaper(); err != nil {
		return err
	}
	st, err := connect(ctx)
	if err != nil {
		return fmt.Errorf("open disposable stores: %s", failure(err))
	}
	// verify.sh shares its 285-second budget between smoke, dry runs and
	// cases. Reserve time to kill and reap workers before its hard cutoff.
	ctx, stop := context.WithTimeout(ctx, 180*time.Second)
	defer stop()
	passed := 0
	for _, w := range all {
		if ctx.Err() != nil {
			fmt.Fprintf(os.Stderr, "FAIL %s: skipped after %v\n", w.Name, ctx.Err())
			continue
		}
		s := &Suite{Name: w.Name, DB: st.client.Database(dbName(w.Name)), Redis: st.cache, worker: w, st: st}
		caseCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
		err := s.run(caseCtx, cases[w.Name][0])
		cancel()
		if n := s.injected.Load(); n > 0 {
			fmt.Fprintf(os.Stderr, "in-process fake provider %s (%d passes)\n", w.Name, n)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "FAIL %s: %s; last operation %s\n", w.Name, failure(err), *s.last.Load())
			continue
		}
		fmt.Println("ok", w.Name)
		passed++
	}
	if err := st.close(); err != nil {
		return fmt.Errorf("close fixture stores: %s", failure(err))
	}
	fmt.Printf("%d passed, %d failed\n", passed, len(workers)-passed)
	if passed != len(workers) {
		return errors.New("cron fixture checks failed")
	}
	return nil
}
