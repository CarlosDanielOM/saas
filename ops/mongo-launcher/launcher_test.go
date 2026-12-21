package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

var repo = filepath.Join("..", "..")

func TestMain(m *testing.M) {
	controlReadOnly = func(string) (bool, error) { return os.Getenv("TEST_WRITABLE_CONTROL") == "", nil }
	if os.Getenv("TEST_LAUNCHER_HELPER") == "1" {
		os.Exit(run(strings.Split(os.Getenv("TEST_ARGV"), " "), 50*time.Millisecond, syscallExec))
	}
	os.Exit(m.Run())
}

func node(t *testing.T, script string, args ...string) string {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	cmd := exec.Command("node", append([]string{"--input-type=module", "-e", script}, args...)...)
	cmd.Dir = repo
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	return string(out)
}

const encodeJS = `import {encodeState} from './ops/mongo-maintenance/src/writer-pause.mjs';
for (const [state, reason] of [['open','install'],['paused','quote " back \\ nl \n tab \t ctl \u0001 \u2028 é ✓ 🙂'],['draining','']])
  process.stdout.write(JSON.stringify(encodeState({state, epoch: 1766318400123, reason})) + '\n');`

func TestPauseMatchesNode(t *testing.T) {
	lines := strings.Split(strings.TrimSpace(node(t, encodeJS)), "\n")
	for i, want := range []string{"open", "paused", "draining"} {
		var text string
		json.Unmarshal([]byte(lines[i]), &text)
		p, err := decodePause([]byte(text))
		if err != nil || p.State != want || p.Epoch != 1766318400123 {
			t.Fatalf("vector %d: %+v %v", i, p, err)
		}
		if _, err := decodePause([]byte(strings.Replace(text, `"`+want+`"`, `"open "`, 1))); err == nil {
			t.Fatal("tampered state accepted")
		}
	}
	for _, bad := range []string{"", "null", "[]", `{"format":"dima-writer-pause/1"}`, "{bad"} {
		if _, err := decodePause([]byte(bad)); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestAckAcceptedByDrainStatus(t *testing.T) {
	dir := t.TempDir()
	file, acks := filepath.Join(dir, "pause.json"), filepath.Join(dir, "acks")
	os.Mkdir(acks, 0o755)
	out := node(t, `import * as p from './ops/mongo-maintenance/src/writer-pause.mjs';
const [file] = process.argv.slice(1); await p.install(file, 'i'); const r = await p.close(file, 'c');
process.stdout.write(String(r.epoch));`, file)
	epoch, _ := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	if err := writeFileAtomic(filepath.Join(acks, "api.json"), ackJSON("api", epoch, "paused", time.Now())); err != nil {
		t.Fatal(err)
	}
	res := node(t, `import * as p from './ops/mongo-maintenance/src/writer-pause.mjs';
const [file, ackDir] = process.argv.slice(1);
process.stdout.write(JSON.stringify(await p.drainStatus({file, ackDir, expected: ['api']})));`, file, acks)
	if !strings.Contains(res, `"drained":true`) {
		t.Fatalf("drainStatus refused the launcher ack: %s", res)
	}
}

func TestParseMongoURI(t *testing.T) {
	ok := map[string]Endpoint{
		"mongodb://u:p%40ss@MongoDB/domdimabot":                                              {Hosts: []string{"mongodb:27017"}, Database: "domdimabot"},
		"mongodb://u:p@10.10.0.21:27017/domdimabot?authSource=admin&replicaSet=rs0&tls=true": {Hosts: []string{"10.10.0.21:27017"}, Database: "domdimabot", ReplicaSet: "rs0", TLS: true},
		"mongodb://b:1,a:2/?ssl=true":                                                        {Hosts: []string{"a:2", "b:1"}, Database: "test", TLS: true},
	}
	for uri, want := range ok {
		got, err := ParseMongoURI(uri)
		if err != nil || !got.Equal(want) {
			t.Fatalf("%s: %+v %v", uri, got, err)
		}
	}
	for _, uri := range []string{"mongodb+srv://h/db", "http://h/db", "mongodb:///db", "mongodb://a,a/db", "mongodb://h/db?tls=true&tlsInsecure=true",
		"mongodb://h/db?directConnection=true", "mongodb://h/db?tls=true&TLS=true", "mongodb://h/db?tls=true&ssl=false", "mongodb://%2Ftmp%2Fm.sock/db", "mongodb://h:0/db", "mongodb://h/d.b"} {
		if _, err := ParseMongoURI(uri); err == nil {
			t.Fatalf("accepted %s", uri)
		}
	}
	if _, err := ParseTarget("u:p@h/db"); err == nil {
		t.Fatal("target with credentials accepted")
	}
}

type fixture struct{ dir, control, acks, pause, auth string }

func newFixture(t *testing.T) fixture {
	dir := t.TempDir()
	f := fixture{dir: dir, control: filepath.Join(dir, "control"), acks: filepath.Join(dir, "acks")}
	os.Mkdir(f.control, 0o755)
	os.Mkdir(f.acks, 0o755)
	f.pause, f.auth = filepath.Join(f.control, "writer-pause.json"), filepath.Join(f.control, "mongo-authority.json")
	return f
}

func (f fixture) setPause(t *testing.T, state string) {
	out := node(t, `import * as p from './ops/mongo-maintenance/src/writer-pause.mjs';
const [file, state] = process.argv.slice(1); const cur = await p.readState(file);
if (!cur.valid) await p.close(file, 'c'); if (state === 'open') await p.release(file, 'r'); else if (state === 'paused') await p.close(file, 'c');`,
		f.pause, state)
	_ = out
}

func (f fixture) setAuthority(t *testing.T, authority, target string) {
	f.setAuthorityTransport(t, authority, target, false)
}

func (f fixture) setAuthorityTransport(t *testing.T, authority, target string, private bool) {
	tg, err := ParseTarget(target)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writeAuthority(f.auth, authority, "test", []Endpoint{tg}, private, time.Now()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
}

func (f fixture) env(instance, expect, uri string) map[string]string {
	return map[string]string{"DIMA_LAUNCHER_INSTANCE": instance, "DIMA_WRITER_PAUSE_FILE": f.pause, "DIMA_WRITER_PAUSE_ACK_DIR": f.acks,
		"DIMA_LAUNCHER_AUTHORITY_FILE": f.auth, "DIMA_LAUNCHER_EXPECT_AUTHORITY": expect, "MONGO_URI": uri}
}

func launcherWith(env map[string]string) *launcher {
	get := func(k string) string { return env[k] }
	var list []string
	for k, v := range env {
		list = append(list, k+"="+v)
	}
	return &launcher{cfg: loadConfig(get, []string{"/bin/sh"}), getenv: get, environ: func() []string { return list }, now: time.Now}
}

func evalWith(env map[string]string) evaluation { return launcherWith(env).evaluate() }

const remoteTarget = "10.10.0.21:27017/domdimabot?replicaSet=rs0&tls=true"
const remoteURI = "mongodb://app:x@10.10.0.21:27017/domdimabot?authSource=admin&replicaSet=rs0&tls=true"

func TestEvaluate(t *testing.T) {
	f := newFixture(t)
	env := f.env("bot", "remote", remoteURI)
	if e := evalWith(env); e.Open || !strings.Contains(e.Blocker, "missing") {
		t.Fatalf("missing pause file: %+v", e)
	}
	f.setAuthority(t, "remote", remoteTarget)
	f.setPause(t, "paused")
	if e := evalWith(env); e.Open || e.ackState != "paused" || !e.AuthorityOK {
		t.Fatalf("paused: %+v", e)
	}
	f.setPause(t, "open")
	if e := evalWith(env); !e.Open {
		t.Fatalf("open: %+v", e)
	}
	stale := f.env("bot", "remote", "mongodb://mongodb:27017/domdimabot")
	if e := evalWith(stale); e.Open || e.ackState != "unknown" || !strings.Contains(e.Blocker, "not to the remote authority") {
		t.Fatalf("wrong database: %+v", e)
	}
	if e := evalWith(f.env("bot", "local", remoteURI)); e.Open || !strings.Contains(e.Blocker, "expects local") {
		t.Fatalf("wrong authority: %+v", e)
	}
	f.setAuthority(t, "remote", remoteTarget) // newer decision than the open state
	if e := evalWith(env); e.Open || !strings.Contains(e.Blocker, "predates") {
		t.Fatalf("stale open: %+v", e)
	}
	f.setPause(t, "paused")
	f.setPause(t, "open")
	dimadb := f.env("dimadb", "remote", "")
	dimadb["DIMA_LAUNCHER_DIMADB_MONGO"] = "unconfigured"
	dimadb["DATA_DIR"] = t.TempDir()
	if e := evalWith(dimadb); !e.Open || e.Mongo != "unconfigured" {
		t.Fatalf("dimadb unconfigured: %+v", e)
	}
	registry := filepath.Join(dimadb["DATA_DIR"], "connections.json")
	if err := os.WriteFile(registry, []byte("[]"), 0600); err != nil {
		t.Fatal(err)
	}
	if e := evalWith(dimadb); e.Open {
		t.Fatal("unreviewed console registry")
	}
	if err := os.Remove(registry); err != nil {
		t.Fatal(err)
	}
	dimadb["DIMADB_MONGO_DIMABOT"] = "mongodb://mongodb:27017/domdimabot"
	if e := evalWith(dimadb); e.Open {
		t.Fatalf("dimadb configured while declared unconfigured: %+v", e)
	}
	os.WriteFile(f.pause+".bad", []byte("{"), 0o644)
	os.Rename(f.pause+".bad", f.pause)
	if e := evalWith(env); e.Open || !strings.Contains(e.Blocker, "unparseable") {
		t.Fatalf("corrupt: %+v", e)
	}
	os.Chmod(f.auth, 0o666)
	f.setPause(t, "open")
	if e := evalWith(env); e.Open || !strings.Contains(e.Blocker, "writable by group") {
		t.Fatalf("writable authority: %+v", e)
	}
	os.Chmod(f.auth, 0o644)
	t.Setenv("TEST_WRITABLE_CONTROL", "1")
	if e := evalWith(env); e.Open || !strings.Contains(e.Blocker, "read-only") {
		t.Fatalf("writable control mount: %+v", e)
	}
	delete(env, "DIMA_LAUNCHER_EXPECT_AUTHORITY")
	if e := evalWith(env); e.ConfigOK || e.Open {
		t.Fatalf("missing setting: %+v", e)
	}
}

// The helper process runs run(); the shell it execs prints its own PID, which must be the helper's PID.
func TestExecKeepsPIDAndRemovesAck(t *testing.T) {
	f := newFixture(t)
	f.setAuthority(t, "remote", remoteTarget)
	f.setPause(t, "paused")
	bin, _ := os.Executable()
	cmd := exec.Command(bin)
	env := []string{"TEST_LAUNCHER_HELPER=1", "PATH=" + os.Getenv("PATH"), "TEST_ARGV=/bin/sh -c echo${IFS}pid=$$${IFS}argv0=$0"}
	for k, v := range f.env("cron", "remote", remoteURI) {
		env = append(env, k+"="+v)
	}
	cmd.Env = env
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ack := filepath.Join(f.acks, "cron.json")
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, _ := os.ReadFile(ack)
		if strings.Contains(string(data), `"state":"paused","inflight":0`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no paused ack: %s", out.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	f.setPause(t, "open")
	if err := cmd.Wait(); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "pid="+strconv.Itoa(cmd.Process.Pid)+" ") {
		t.Fatalf("exec did not keep the PID: %s", out.String())
	}
	if _, err := os.Stat(ack); !os.IsNotExist(err) {
		t.Fatal("acknowledgement left behind for a running command")
	}
}

func TestRejectWrongTarget(t *testing.T) {
	for _, target := range []string{"mongodb:27017/domdimabot", "10.10.0.21:27017/domdimabot?replicaSet=rs0", "10.10.0.21:27017/domdimabot?tls=true", "10.10.0.21:27017/other?replicaSet=rs0&tls=true"} {
		ep, err := ParseTarget(target)
		if err != nil {
			t.Fatal(err)
		}
		targets := []Endpoint{ep}
		if _, err := writeAuthority(filepath.Join(t.TempDir(), "state"), "remote", "test", targets, false, time.Now()); err == nil {
			t.Fatal("wrong endpoint accepted")
		}
		if _, err := decodeAuthority(encodeAuthority(Authority{Epoch: 1, Authority: "remote", Targets: targets}), false); err == nil {
			t.Fatal("wrong endpoint accepted at startup")
		}
	}
}

const privateTarget = "10.10.0.21:27017/domdimabot?replicaSet=rs0&tls=false"
const privateURI = "mongodb://app:x@10.10.0.21:27017/domdimabot?authSource=admin&replicaSet=rs0"

// The unencrypted rs0 transport exists only when selected on both sides, and never replaces TLS implicitly.
func TestPrivateNetworkAuthority(t *testing.T) {
	ep, err := ParseMongoURI(privateURI)
	if err != nil || ep.TLS || ep.tlsOptions {
		t.Fatalf("private URI: %+v %v", ep, err)
	}
	if ep.authSource != "admin" {
		t.Fatalf("authSource not read: %+v", ep)
	}
	for _, uri := range []string{privateURI + "&authSource=admin", privateURI + "&authsource=admin", strings.Replace(privateURI, "authSource=admin", "authSource=", 1)} {
		if _, err := ParseMongoURI(uri); err == nil {
			t.Fatalf("duplicate or empty authSource accepted: %s", uri)
		}
	}
	if _, err := ParseTarget("10.10.0.21:27017/domdimabot?replicaSet=rs0&authSource=admin"); err == nil {
		t.Fatal("target with authSource accepted")
	}
	for _, uri := range []string{privateURI + "&tls=false", privateURI + "&ssl=false", privateURI + "&tlsCAFile=/ca.pem", privateURI + "&tlsInsecure=false"} {
		if ep, err := ParseMongoURI(uri); err != nil || !ep.tlsOptions {
			t.Fatalf("%s: TLS options not detected: %+v %v", uri, ep, err)
		}
	}
	priv, _ := ParseTarget(privateTarget)
	bare, _ := ParseTarget("10.10.0.21:27017/domdimabot?replicaSet=rs0")
	tls, _ := ParseTarget(remoteTarget)
	local, _ := ParseTarget("mongodb:27017/domdimabot")
	file := filepath.Join(t.TempDir(), "authority.json")
	if _, err := writeAuthority(file, "remote", "test", []Endpoint{priv}, false, time.Now()); err == nil || !strings.Contains(err.Error(), "not selected") {
		t.Fatalf("private target without --private-network: %v", err)
	}
	if _, err := writeAuthority(file, "remote", "test", []Endpoint{tls}, true, time.Now()); err == nil || !strings.Contains(err.Error(), "uses TLS") {
		t.Fatalf("TLS target with --private-network: %v", err)
	}
	if _, err := writeAuthority(file, "local", "test", []Endpoint{local}, true, time.Now()); err == nil {
		t.Fatal("--private-network accepted for local")
	}
	for _, other := range []string{"10.10.0.22:27017/domdimabot?replicaSet=rs0", "10.10.0.21:27017/other?replicaSet=rs0", "10.10.0.21:27017/domdimabot", "10.10.0.21:27017/domdimabot?replicaSet=rs1"} {
		tg, _ := ParseTarget(other)
		if _, err := writeAuthority(file, "remote", "test", []Endpoint{tg}, true, time.Now()); err == nil {
			t.Fatalf("private network accepted %s", other)
		}
	}
	a, err := writeAuthority(file, "remote", "test", []Endpoint{bare}, true, time.Now())
	if err != nil || a.Targets[0].TLS {
		t.Fatalf("private remote write: %+v %v", a, err)
	}
	data, _ := os.ReadFile(file)
	if _, err := decodeAuthority(data, false); err == nil || !strings.Contains(err.Error(), "transport mismatch") {
		t.Fatalf("private record read without selection: %v", err)
	}
	if _, err := decodeAuthority(data, true); err != nil {
		t.Fatal(err)
	}
	// A pre-decision abort writes local over the private record without the flag; the epoch still increases.
	back, err := writeAuthority(file, "local", "test", []Endpoint{local}, false, time.Now().Add(-time.Hour))
	if err != nil || back.Epoch <= a.Epoch {
		t.Fatalf("local after private: %+v %v", back, err)
	}
	tlsRecord := encodeAuthority(Authority{Epoch: 1, Authority: "remote", Targets: []Endpoint{tls}})
	if _, err := decodeAuthority(tlsRecord, true); err == nil || !strings.Contains(err.Error(), "transport mismatch") {
		t.Fatalf("TLS record read with private selection: %v", err)
	}
}

func TestPrivateNetworkEvaluate(t *testing.T) {
	f := newFixture(t)
	env := f.env("bot", "remote", privateURI)
	env["DIMA_MONGO_PRIVATE_NETWORK"] = "1"
	f.setAuthorityTransport(t, "remote", privateTarget, true)
	f.setPause(t, "paused")
	l := launcherWith(env)
	e := l.evaluate()
	if e.Open || !e.AuthorityOK || e.ackState != "paused" {
		t.Fatalf("private paused: %+v", e)
	}
	if err := l.ack(e); err != nil || !l.freshPause(e) {
		t.Fatalf("private paused acknowledgement not fresh: %v", err)
	}
	f.setPause(t, "open")
	if e := evalWith(env); !e.Open || e.Mongo != "match" {
		t.Fatalf("private open: %+v", e)
	}
	// Transport mismatches stay closed in every direction.
	cases := map[string]func(map[string]string){
		"TLS URI with private selection": func(m map[string]string) { m["MONGO_URI"] = remoteURI },
		"explicit tls=false":             func(m map[string]string) { m["MONGO_URI"] = privateURI + "&tls=false" },
		"tlsCAFile":                      func(m map[string]string) { m["MONGO_URI"] = privateURI + "&tlsCAFile=/ca.pem" },
		"private record, no selection":   func(m map[string]string) { delete(m, "DIMA_MONGO_PRIVATE_NETWORK") },
		"stale local URI":                func(m map[string]string) { m["MONGO_URI"] = "mongodb://mongodb:27017/domdimabot" },
		"other database":                 func(m map[string]string) { m["MONGO_URI"] = strings.Replace(privateURI, "/domdimabot", "/openclaw", 1) },
		"missing authSource":             func(m map[string]string) { m["MONGO_URI"] = strings.Replace(privateURI, "authSource=admin&", "", 1) },
		"other authSource": func(m map[string]string) {
			m["MONGO_URI"] = strings.Replace(privateURI, "authSource=admin", "authSource=domdimabot", 1)
		},
		"duplicate authSource": func(m map[string]string) { m["MONGO_URI"] = privateURI + "&authSource=admin" },
	}
	for name, change := range cases {
		m := map[string]string{}
		for k, v := range env {
			m[k] = v
		}
		change(m)
		if e := evalWith(m); e.Open || e.AuthorityOK {
			t.Fatalf("%s: %+v", name, e)
		}
	}
	noAuthSource := map[string]string{}
	for k, v := range env {
		noAuthSource[k] = v
	}
	noAuthSource["MONGO_URI"] = strings.Replace(privateURI, "authSource=admin&", "", 1)
	if e := evalWith(noAuthSource); e.Open || !strings.Contains(e.Blocker, "authSource=admin") {
		t.Fatalf("missing authSource blocker: %+v", e)
	}
	for _, bad := range []map[string]string{{"DIMA_MONGO_PRIVATE_NETWORK": "true"}, {"DIMA_MONGO_PRIVATE_NETWORK": "1", "DIMA_LAUNCHER_EXPECT_AUTHORITY": "local"}} {
		m := f.env("bot", "remote", privateURI)
		for k, v := range bad {
			m[k] = v
		}
		if e := evalWith(m); e.ConfigOK || e.Open {
			t.Fatalf("config %v accepted: %+v", bad, e)
		}
	}
	// A TLS decision read by a private-network container stays closed too.
	f.setAuthority(t, "remote", remoteTarget)
	f.setPause(t, "paused")
	f.setPause(t, "open")
	if e := evalWith(env); e.Open || !strings.Contains(e.Blocker, "transport mismatch") {
		t.Fatalf("TLS record, private container: %+v", e)
	}
	tlsEnv := f.env("bot", "remote", remoteURI)
	if e := evalWith(tlsEnv); !e.Open {
		t.Fatalf("TLS default still works: %+v", e)
	}
}
