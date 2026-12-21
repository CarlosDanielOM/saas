package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// profile is fixed per instance: readiness stays on loopback at the one path the release helper probes,
// and each instance names the one variable that holds its Mongo URI.
type profile struct {
	listen   string // "" = no listener
	path     string
	mongoEnv string
	optional bool // dimadb: the console may have no dimabot connection (DIMA_LAUNCHER_DIMADB_MONGO)
}

var profiles = map[string]profile{
	"api":       {listen: "127.0.0.1:3000", path: "/config/site/analytics", mongoEnv: "MONGO_URI"},
	"bot":       {mongoEnv: "MONGO_URI"},
	"cron":      {mongoEnv: "MONGO_URI"},
	"analytics": {listen: "127.0.0.1:3210", path: "/health", mongoEnv: "MONGO_METRICS_URI"},
	"dimadb":    {listen: "127.0.0.1:80", path: "/api/health", mongoEnv: "DIMADB_MONGO_DIMABOT", optional: true},
}

var instanceRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)

type config struct {
	instance      string
	prof          profile
	known         bool
	pauseFile     string
	ackDir        string
	authorityFile string
	expect        string
	private       bool // DIMA_MONGO_PRIVATE_NETWORK=1: the remote authority is the unencrypted rs0 endpoint
	privateRaw    string
	dimadbMode    string
	argv          []string
	err           error // any configuration error keeps the instance closed
}

func loadConfig(getenv func(string) string, argv []string) config {
	c := config{
		instance:      getenv("DIMA_LAUNCHER_INSTANCE"),
		pauseFile:     getenv("DIMA_WRITER_PAUSE_FILE"),
		ackDir:        getenv("DIMA_WRITER_PAUSE_ACK_DIR"),
		authorityFile: getenv("DIMA_LAUNCHER_AUTHORITY_FILE"),
		expect:        getenv("DIMA_LAUNCHER_EXPECT_AUTHORITY"),
		privateRaw:    getenv("DIMA_MONGO_PRIVATE_NETWORK"),
		dimadbMode:    getenv("DIMA_LAUNCHER_DIMADB_MONGO"),
		argv:          argv,
	}
	c.private = c.privateRaw == "1"
	c.prof, c.known = profiles[c.instance]
	fail := func(msg string) config { c.err = errors.New(msg); return c }
	switch {
	case !c.known:
		return fail("DIMA_LAUNCHER_INSTANCE must be api, bot, cron, analytics or dimadb")
	case !filepath.IsAbs(c.pauseFile) || filepath.Clean(c.pauseFile) != c.pauseFile:
		return fail("DIMA_WRITER_PAUSE_FILE must be a clean absolute path")
	case !filepath.IsAbs(c.ackDir) || filepath.Clean(c.ackDir) != c.ackDir:
		return fail("DIMA_WRITER_PAUSE_ACK_DIR must be a clean absolute path")
	case !filepath.IsAbs(c.authorityFile) || filepath.Clean(c.authorityFile) != c.authorityFile:
		return fail("DIMA_LAUNCHER_AUTHORITY_FILE must be a clean absolute path")
	case c.ackDir == filepath.Dir(c.pauseFile) || c.ackDir == filepath.Dir(c.authorityFile):
		return fail("the acknowledgement directory must differ from the read-only control directory")
	case c.expect != "local" && c.expect != "remote":
		return fail("DIMA_LAUNCHER_EXPECT_AUTHORITY must be local or remote")
	case c.privateRaw != "" && c.privateRaw != "1":
		return fail("DIMA_MONGO_PRIVATE_NETWORK must be 1 or unset")
	case c.private && c.expect != "remote":
		return fail("DIMA_MONGO_PRIVATE_NETWORK=1 applies only with DIMA_LAUNCHER_EXPECT_AUTHORITY=remote")
	case c.prof.optional && c.dimadbMode != "configured" && c.dimadbMode != "unconfigured":
		return fail("DIMA_LAUNCHER_DIMADB_MONGO must be configured or unconfigured")
	case !c.prof.optional && c.dimadbMode != "":
		return fail("DIMA_LAUNCHER_DIMADB_MONGO applies only to dimadb")
	case len(argv) == 0:
		return fail("no command after --")
	}
	return c
}

// evaluation is one fresh read of both control files against this container's configuration.
type evaluation struct {
	Instance       string `json:"instance"`
	ConfigOK       bool   `json:"configOk"`
	State          string `json:"state"` // pause state as read, or "unknown"
	Epoch          int64  `json:"epoch"`
	Authority      string `json:"authority,omitempty"`
	AuthorityEpoch int64  `json:"authorityEpoch,omitempty"`
	Mongo          string `json:"mongo"` // match | unconfigured | why it does not match
	AuthorityOK    bool   `json:"authorityOk"`
	Open           bool   `json:"wouldStart"`
	Blocker        string `json:"blocker,omitempty"`
	ackState       string
	path           string
}

type launcher struct {
	cfg       config
	getenv    func(string) string
	environ   func() []string
	now       func() time.Time
	highPause int64
	highAuth  int64
	snap      atomic.Pointer[evaluation]
}

func (l *launcher) mongoCheck() (string, func(Authority) (string, bool)) {
	if l.cfg.prof.optional {
		dir := l.getenv("DATA_DIR")
		if dir == "" {
			dir = "/data"
		}
		if !filepath.IsAbs(dir) {
			return "invalid console data directory", nil
		}
		// No saved connections existed at inventory. Even a new empty registry
		// requires a fresh operator check before releasing the console.
		if _, err := os.Lstat(filepath.Join(dir, "connections.json")); !errors.Is(err, os.ErrNotExist) {
			return "console connection registry requires inspection", nil
		}
		for _, kv := range l.environ() {
			k, v, _ := strings.Cut(kv, "=")
			if strings.HasPrefix(k, "DIMADB_MONGO_") && k != l.cfg.prof.mongoEnv && v != "" {
				return "unexpected " + k + " connection", nil
			}
		}
	}
	uri := l.getenv(l.cfg.prof.mongoEnv)
	if l.cfg.prof.optional && l.cfg.dimadbMode == "unconfigured" {
		if uri != "" {
			return l.cfg.prof.mongoEnv + " is set but DIMA_LAUNCHER_DIMADB_MONGO says unconfigured", nil
		}
		return "", func(Authority) (string, bool) { return "unconfigured", true }
	}
	if uri == "" {
		return l.cfg.prof.mongoEnv + " is not set", nil
	}
	ep, err := ParseMongoURI(uri)
	if err != nil {
		return l.cfg.prof.mongoEnv + ": " + err.Error(), nil
	}
	if l.cfg.private && ep.tlsOptions {
		return l.cfg.prof.mongoEnv + ": transport mismatch: a private-network URI must carry no TLS options", nil
	}
	if l.cfg.private && ep.authSource != "admin" {
		return l.cfg.prof.mongoEnv + ": a private-network URI needs exactly one authSource=admin", nil
	}
	return "", func(a Authority) (string, bool) {
		for _, t := range a.Targets {
			if t.Equal(ep) {
				return "match", true
			}
		}
		return fmt.Sprintf("%s connects to %s/%s (replicaSet %q, tls %t), not to the %s authority",
			l.cfg.prof.mongoEnv, strings.Join(ep.Hosts, ","), ep.Database, ep.ReplicaSet, ep.TLS, a.Authority), false
	}
}

func (l *launcher) evaluate() evaluation {
	e := evaluation{Instance: l.cfg.instance, State: "unknown", Mongo: "unknown", ackState: "unknown"}
	if l.cfg.err != nil {
		e.Blocker = "configuration: " + l.cfg.err.Error()
		return e
	}
	e.ConfigOK = true

	authBlock := ""
	var auth Authority
	if data, err := readControlFile(l.cfg.authorityFile); err != nil {
		authBlock = "authority file " + err.Error()
	} else if auth, err = decodeAuthority(data, l.cfg.private); err != nil {
		authBlock = "authority file " + err.Error()
	} else if auth.Epoch < l.highAuth {
		authBlock = "authority epoch went backwards"
	} else {
		l.highAuth = auth.Epoch
		e.Authority, e.AuthorityEpoch = auth.Authority, auth.Epoch
		why, match := l.mongoCheck()
		if match == nil {
			e.Mongo = why
		} else {
			var ok bool
			e.Mongo, ok = match(auth)
			e.AuthorityOK = ok
		}
		switch {
		case auth.Authority != l.cfg.expect:
			e.AuthorityOK = false
			authBlock = "authority is " + auth.Authority + ", this container expects " + l.cfg.expect
		case !e.AuthorityOK:
			authBlock = "mongo: " + e.Mongo
		}
	}

	data, err := readControlFile(l.cfg.pauseFile)
	var p pauseState
	if err == nil {
		p, err = decodePause(data)
	}
	if err != nil {
		e.Blocker = "pause file " + err.Error()
		return e
	}
	e.Epoch = p.Epoch
	if p.Epoch < l.highPause {
		e.Blocker = "pause epoch went backwards"
		return e
	}
	l.highPause = p.Epoch
	e.State = p.State
	if p.State != "open" {
		e.ackState = p.State // truthful: this process runs no writes
		e.Blocker = "writes are " + p.State
		return e
	}
	// Open but not started: acknowledge "unknown", never "open", so nothing reads it as a running app.
	if authBlock != "" {
		e.Blocker = authBlock
		return e
	}
	if p.Epoch <= auth.Epoch {
		e.Blocker = "the open state predates the current authority decision; close and release again"
		return e
	}
	path, err := exec.LookPath(l.cfg.argv[0])
	if err != nil {
		e.Blocker = "command not found"
		return e
	}
	e.path = path
	e.Open = true
	return e
}

func (l *launcher) ackFile() string { return filepath.Join(l.cfg.ackDir, l.cfg.instance+".json") }

func (l *launcher) ack(e evaluation) error {
	if !l.cfg.known || !filepath.IsAbs(l.cfg.ackDir) || filepath.Clean(l.cfg.ackDir) != l.cfg.ackDir {
		return nil // no trustworthy place to acknowledge: the controller sees no acknowledgement (closed)
	}
	return writeFileAtomic(l.ackFile(), ackJSON(l.cfg.instance, e.Epoch, e.ackState, l.now()))
}

func (l *launcher) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	e := l.snap.Load()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	code := http.StatusServiceUnavailable
	if e != nil && e.ConfigOK && r.URL.Path == l.cfg.prof.path && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		code = http.StatusOK
	}
	body := map[string]any{"service": "dima-launcher", "maintenance": true}
	if e != nil {
		body["instance"], body["state"], body["epoch"], body["configOk"], body["blocker"] = e.Instance, e.State, e.Epoch, e.ConfigOK, e.Blocker
	}
	out, _ := json.Marshal(body)
	w.WriteHeader(code)
	if r.Method != http.MethodHead {
		w.Write(out)
	}
}

func logf(instance, format string, args ...any) {
	fmt.Fprintf(os.Stderr, "dima-launcher[%s]: %s\n", instance, fmt.Sprintf(format, args...))
}

// run holds the container closed until a fresh read allows it, then replaces itself with the command
// (same PID, same argv and environment). It never forks, so it never acknowledges for a child.
func run(argv []string, pollEvery time.Duration, execFn func(string, []string, []string) error) int {
	l := &launcher{cfg: loadConfig(os.Getenv, argv), getenv: os.Getenv, environ: os.Environ, now: time.Now}
	name := l.cfg.instance
	if !instanceRE.MatchString(name) {
		name = "?"
	}
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT, syscall.SIGQUIT)
	l.snap.Store(&evaluation{Instance: name, State: "unknown"})

	var srv *http.Server
	served := make(chan struct{})
	if l.cfg.known && l.cfg.prof.listen != "" {
		ln, err := net.Listen("tcp4", l.cfg.prof.listen)
		if err != nil {
			logf(name, "readiness listener failed: %v", err)
			close(served)
		} else {
			srv = &http.Server{Handler: l, ReadHeaderTimeout: 2 * time.Second, ReadTimeout: 5 * time.Second,
				WriteTimeout: 5 * time.Second, IdleTimeout: 5 * time.Second, MaxHeaderBytes: 8 << 10}
			go func() { srv.Serve(ln); close(served) }()
		}
	} else {
		close(served)
	}

	lastLog, lastAckErr := "", ""
	tick := time.NewTicker(pollEvery)
	defer tick.Stop()
	for {
		e := l.evaluate()
		l.snap.Store(&e)
		if msg := fmt.Sprintf("closed: %s (state %s, epoch %d)", e.Blocker, e.State, e.Epoch); !e.Open && msg != lastLog {
			logf(name, "%s", msg)
			lastLog = msg
		}
		if e.Open {
			// Remove our acknowledgement first: after exec nothing may claim this instance has no writes.
			if err := os.Remove(l.ackFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
				blocked := e
				blocked.Open, blocked.Blocker = false, "cannot remove the acknowledgement"
				l.snap.Store(&blocked)
				logf(name, "closed: cannot remove %s: %v", l.ackFile(), err)
			} else {
				syncDir(l.cfg.ackDir)
				if srv != nil {
					srv.Close()
				}
				<-served
				signal.Reset()
				logf(name, "open at epoch %d, %s authority, mongo %s: starting %s", e.Epoch, e.Authority, e.Mongo, e.path)
				err := execFn(e.path, l.cfg.argv, l.environ())
				logf(name, "exec failed: %v", err)
				return 127
			}
		} else if err := l.ack(e); err != nil && err.Error() != lastAckErr {
			logf(name, "acknowledgement not written: %v", err)
			lastAckErr = err.Error()
		} else if err == nil {
			lastAckErr = ""
		}
		select {
		case sig := <-signals:
			logf(name, "stopping on %v while closed", sig)
			if srv != nil {
				srv.Close()
			}
			return 0
		case <-tick.C:
		}
	}
}

// A fresh acknowledgement is meaningful only while the launcher is still PID 1.
func (l *launcher) freshPause(e evaluation) bool {
	if !e.ConfigOK || e.State != "paused" || e.Open || e.Authority == "" {
		return false
	}
	why, match := l.mongoCheck()
	if why != "" || match == nil {
		return false
	}
	// Validate the replacement against the intended endpoint, even while
	// the recorded decision still says local.
	intended := intendedEndpoint(l.cfg.expect, l.cfg.private)
	if _, ok := match(Authority{Authority: l.cfg.expect, Targets: []Endpoint{intended}}); !ok {
		return false
	}
	b, err := os.ReadFile(l.ackFile())
	var ack struct{ At time.Time }
	if err != nil || json.Unmarshal(b, &ack) != nil {
		return false
	}
	age := l.now().Sub(ack.At)
	return age >= -time.Second && age <= 5*time.Second && string(b) == string(ackJSON(l.cfg.instance, e.Epoch, e.State, ack.At))
}

// status is a read-only probe for checks (docker exec): one evaluation with this container's environment.
// Exit 0 when the expectation holds, 3 when it does not, 2 on usage errors. It writes nothing.
func status(args []string) int {
	expect := ""
	if len(args) == 2 && args[0] == "--expect" {
		expect = args[1]
	} else if len(args) != 0 {
		fmt.Fprintln(os.Stderr, "usage: launcher status [--expect closed|paused|match|start]")
		return 2
	}
	argv := []string{"/bin/true"} // the command is not known to a probe; any resolvable path satisfies config
	l := &launcher{cfg: loadConfig(os.Getenv, argv), getenv: os.Getenv, environ: os.Environ, now: time.Now}
	e := l.evaluate()
	out, _ := json.MarshalIndent(e, "", "  ")
	fmt.Println(string(out))
	ok := false
	switch expect {
	case "":
		ok = e.Open
	case "closed":
		ok = e.ConfigOK && !e.Open
	case "paused":
		ok = l.freshPause(e)
	case "match":
		ok = l.freshPause(e) && e.AuthorityOK
	case "start":
		ok = e.ConfigOK && e.Open
	default:
		fmt.Fprintln(os.Stderr, "--expect must be closed, match or start")
		return 2
	}
	cmdline, err := os.ReadFile("/proc/1/cmdline")
	if ok && err == nil && strings.HasPrefix(string(cmdline), "/opt/dima-launcher/launcher\x00") {
		return 0
	}
	return 3
}

var syscallExec = syscall.Exec
