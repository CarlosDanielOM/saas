package lab

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"dimacron/internal/core"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// Server is only for workers supporting an explicit HTTP endpoint override.
// httptest binds loopback and chooses a free port. Require IPv4 just like the
// override validator so no hostname or DNS resolution is involved.
func (s *Suite) Server(handler http.Handler) *httptest.Server {
	if err := s.safe(); err != nil || handler == nil {
		panic("invalid fixture server")
	}
	server := httptest.NewUnstartedServer(handler)
	if !loopbackURL("http://" + server.Listener.Addr().String()) {
		server.Listener.Close()
		panic("fixture server requires IPv4 loopback")
	}
	server.Config.ReadHeaderTimeout = 5 * time.Second
	server.Config.WriteTimeout = passTimeout
	server.Start()
	s.servers = append(s.servers, server)
	return server
}

type fixtureStores struct {
	db    *mongo.Database
	cache *redis.Client
}

func (f fixtureStores) Database(ctx context.Context, _ string) (*mongo.Database, error) {
	return f.db, ctx.Err()
}

func (f fixtureStores) Client(ctx context.Context, _ string) (*redis.Client, error) {
	return f.cache, ctx.Err()
}

// Route by original host and path in the handler. Neither a DNS lookup nor a
// redirect can escape this transport, including for hardcoded HTTPS origins.
type fakeHTTP struct {
	handler    http.Handler
	unexpected atomic.Bool
}

var errUnexpectedHTTP = errors.New("unexpected HTTP call during injected check")

func (f *fakeHTTP) Do(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer req.Body.Close()
	}
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	if f.handler == nil {
		f.unexpected.Store(true)
		return nil, errUnexpectedHTTP
	}
	r := req.Clone(req.Context())
	r.RequestURI = r.URL.RequestURI()
	if r.Body == nil {
		r.Body = http.NoBody
	}
	if r.Host == "" {
		r.Host = r.URL.Host
	}
	recorder := httptest.NewRecorder()
	f.handler.ServeHTTP(recorder, r)
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	res := recorder.Result()
	res.Request = req
	return res, nil
}

// Injected exercises worker logic in this process, independently of Exec.
// A hook can supply a deterministic clock or job-specific arguments.
func (s *Suite) Injected(ctx context.Context, vars map[string]string, handler http.Handler, configure ...func(*core.Env)) (err error) {
	s.note("injected")
	if err := s.safe(); err != nil {
		return err
	}
	values, err := settings(s.Name, vars, true)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, passTimeout)
	defer cancel()
	env := core.NewEnv([]string{"--worker=" + s.Name, "--once"})
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 2*time.Second)
		defer stop()
		err = errors.Join(err, ctx.Err(), env.Close(cleanup))
	}()
	stores := fixtureStores{s.DB, s.Redis}
	fake := &fakeHTTP{handler: handler}
	env.Mongo, env.Redis, env.Vars, env.HTTP = core.IndexedMongo(env, stores), stores, values, fake
	env.Stdout = io.Discard
	if err := configurePass(env, s.Name, configure); err != nil {
		return err
	}
	s.injected.Add(1)
	err = s.worker.Run(ctx, env)
	if fake.unexpected.Load() {
		return errors.Join(err, errUnexpectedHTTP)
	}
	return err
}

// Expose no mutable aliases to the services or variables used by the pass.
func configurePass(env *core.Env, name string, hooks []func(*core.Env)) error {
	if len(hooks) == 0 {
		return nil
	}
	if len(hooks) != 1 || hooks[0] == nil {
		return errors.New("expected one non-nil configuration hook")
	}
	c := &core.Env{Clock: env.Clock, Args: slices.Clone(env.Args)}
	hooks[0](c)
	if c.Clock == nil || c.HTTP != nil || c.Vars != nil || c.Mongo != nil || c.Redis != nil ||
		c.Log != nil || c.Metrics != nil || c.Stdout != nil {
		return errors.New("only the injected clock and arguments are configurable")
	}
	worker, once := 0, 0
	for _, arg := range c.Args {
		switch {
		case arg == "--worker="+name:
			worker++
		case arg == "--once":
			once++
		case strings.HasPrefix(arg, "--worker"), strings.HasPrefix(arg, "--consumer"),
			strings.HasPrefix(arg, "--dry-run"), strings.HasPrefix(arg, "--once"), strings.ContainsRune(arg, 0):
			return errors.New("invalid injected argument")
		}
	}
	if worker != 1 || once != 1 {
		return errors.New("injected pass requires the original worker and --once")
	}
	env.Clock, env.Args = c.Clock, slices.Clone(c.Args)
	return nil
}
