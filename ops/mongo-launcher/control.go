package main

// Control files: the writer pause state (format owned by ops/mongo-maintenance/src/writer-pause.mjs) and the
// Mongo authority record (owned by this launcher). Both are read with the same fail-closed file checks.

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	pauseFormat     = "dima-writer-pause/1"
	authorityFormat = "dima-mongo-authority/1"
	maxControlBytes = 64 << 10
	maxSafeInteger  = 1<<53 - 1
	stRdonly        = 0x1 // ST_RDONLY in statfs(2) f_flags
)

// controlReadOnly reports whether dir sits on a read-only mount. Replaced in tests only.
var controlReadOnly = func(dir string) (bool, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return false, err
	}
	return st.Flags&stRdonly != 0, nil
}

// readControlFile reads an operator-written file: a regular file (never a symlink), not writable by group or
// others, at most 64 KiB, in a directory mounted read-only into this container.
func readControlFile(path string) ([]byte, error) {
	ro, err := controlReadOnly(filepath.Dir(path))
	if err != nil {
		return nil, errors.New("directory unreadable")
	}
	if !ro {
		return nil, errors.New("directory is not mounted read-only")
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("missing")
		}
		return nil, errors.New("unreadable")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	if info.Mode().Perm()&0o022 != 0 {
		return nil, errors.New("writable by group or others")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxControlBytes+1))
	if err != nil {
		return nil, errors.New("unreadable")
	}
	if len(data) > maxControlBytes {
		return nil, errors.New("too large")
	}
	return data, nil
}

/* ---------- JavaScript-compatible canonical JSON (writer-pause.mjs `canonical`) ---------- */

// jsString matches JSON.stringify for a string holding valid UTF-8 (Go's decoder replaces invalid input).
func jsString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// canonical serializes strings, booleans, int64, []any and map[string]any with sorted keys.
// Arrays (authority format only) serialize in order; the pause format has none.
func canonical(v any) string {
	switch x := v.(type) {
	case string:
		return jsString(x)
	case bool:
		return strconv.FormatBool(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case []any:
		parts := make([]string, len(x))
		for i, item := range x {
			parts[i] = canonical(item)
		}
		return "[" + strings.Join(parts, ",") + "]"
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, len(keys))
		for i, k := range keys {
			parts[i] = jsString(k) + ":" + canonical(x[k])
		}
		return "{" + strings.Join(parts, ",") + "}"
	}
	panic("canonical: unsupported type")
}

func checksumOf(fields map[string]any) string {
	sum := sha256.Sum256([]byte(canonical(fields)))
	return hex.EncodeToString(sum[:])
}

/* ---------- strict JSON field helpers ---------- */

func objectFields(data []byte) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, errors.New("unparseable")
	}
	if fields == nil {
		return nil, errors.New("not an object")
	}
	return fields, nil
}

func exactKeys(fields map[string]json.RawMessage, want ...string) bool {
	if len(fields) != len(want) {
		return false
	}
	for _, k := range want {
		if _, ok := fields[k]; !ok {
			return false
		}
	}
	return true
}

func stringField(raw json.RawMessage) (string, bool) {
	var s string
	if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

// epochField accepts what Number.isSafeInteger(n) && n >= 1 accepts for a parsed JSON number.
func epochField(raw json.RawMessage) (int64, bool) {
	var n json.Number
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&n) != nil {
		return 0, false
	}
	f, err := strconv.ParseFloat(string(n), 64)
	if err != nil || math.IsInf(f, 0) || f != math.Trunc(f) || f < 1 || f > maxSafeInteger {
		return 0, false
	}
	return int64(f), true
}

/* ---------- writer pause state (read-only here) ---------- */

type pauseState struct {
	State string
	Epoch int64
}

// decodePause mirrors decodeState in writer-pause.mjs. Anything doubtful returns an error (closed). It is
// stricter in one way: every field other than epoch must be a JSON string, as encodeState always writes.
func decodePause(data []byte) (pauseState, error) {
	fields, err := objectFields(data)
	if err != nil {
		return pauseState{}, err
	}
	if !exactKeys(fields, "changedAt", "checksum", "epoch", "format", "reason", "state") {
		return pauseState{}, errors.New("unexpected fields")
	}
	format, ok1 := stringField(fields["format"])
	state, ok2 := stringField(fields["state"])
	changedAt, ok3 := stringField(fields["changedAt"])
	reason, ok4 := stringField(fields["reason"])
	checksum, ok5 := stringField(fields["checksum"])
	if !(ok1 && ok2 && ok3 && ok4 && ok5) {
		return pauseState{}, errors.New("unexpected field types")
	}
	if format != pauseFormat {
		return pauseState{}, errors.New("unknown format")
	}
	if state != "open" && state != "draining" && state != "paused" {
		return pauseState{}, errors.New("unknown state")
	}
	epoch, ok := epochField(fields["epoch"])
	if !ok {
		return pauseState{}, errors.New("bad epoch")
	}
	want := checksumOf(map[string]any{"format": format, "state": state, "epoch": epoch, "changedAt": changedAt, "reason": reason})
	if checksum != want {
		return pauseState{}, errors.New("bad checksum")
	}
	return pauseState{State: state, Epoch: epoch}, nil
}

/* ---------- Mongo authority record ---------- */

// Authority names the one database clients may start against. It carries no credentials.
type Authority struct {
	Authority string     `json:"authority"`
	Epoch     int64      `json:"epoch"`
	ChangedAt string     `json:"changedAt"`
	Reason    string     `json:"reason"`
	Targets   []Endpoint `json:"targets"`
	Format    string     `json:"format"`
	Checksum  string     `json:"checksum"`
}

func (a Authority) fields() map[string]any {
	targets := make([]any, len(a.Targets))
	for i, t := range a.Targets {
		hosts := make([]any, len(t.Hosts))
		for j, h := range t.Hosts {
			hosts[j] = h
		}
		targets[i] = map[string]any{"hosts": hosts, "database": t.Database, "replicaSet": t.ReplicaSet, "tls": t.TLS}
	}
	return map[string]any{"format": authorityFormat, "authority": a.Authority, "epoch": a.Epoch,
		"changedAt": a.ChangedAt, "reason": a.Reason, "targets": targets}
}

func validReason(s string) bool {
	if len(s) > 200 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// Only the two endpoints verified for this migration can be authoritative. The remote endpoint uses TLS
// unless the private-network transport was selected explicitly (--private-network on the host,
// DIMA_MONGO_PRIVATE_NETWORK=1 in the container); there is no fallback from one to the other.
func validTargets(authority string, targets []Endpoint, private bool) error {
	if private && authority != "remote" {
		return errors.New("the private-network transport applies only to the remote authority")
	}
	if len(targets) != 1 {
		return errors.New("unexpected migration target")
	}
	if targets[0].Equal(intendedEndpoint(authority, private)) {
		return nil
	}
	if authority == "remote" && targets[0].Equal(intendedEndpoint(authority, !private)) {
		if private {
			return errors.New("transport mismatch: the remote target uses TLS but the private network was selected")
		}
		return errors.New("transport mismatch: the remote target is the private network, which was not selected")
	}
	return errors.New("unexpected migration target")
}

func intendedEndpoint(authority string, private bool) Endpoint {
	want := Endpoint{Hosts: []string{"mongodb:27017"}, Database: "domdimabot"}
	if authority == "remote" {
		want = Endpoint{Hosts: []string{"10.10.0.21:27017"}, Database: "domdimabot", ReplicaSet: "rs0", TLS: !private}
	}
	return want
}

// decodeAuthority reads a record for the selected transport. A remote record of the other transport is refused.
func decodeAuthority(data []byte, private bool) (Authority, error) {
	fields, err := objectFields(data)
	if err != nil {
		return Authority{}, err
	}
	if !exactKeys(fields, "authority", "changedAt", "checksum", "epoch", "format", "reason", "targets") {
		return Authority{}, errors.New("unexpected fields")
	}
	var a Authority
	var ok [5]bool
	a.Format, ok[0] = stringField(fields["format"])
	a.Authority, ok[1] = stringField(fields["authority"])
	a.ChangedAt, ok[2] = stringField(fields["changedAt"])
	a.Reason, ok[3] = stringField(fields["reason"])
	a.Checksum, ok[4] = stringField(fields["checksum"])
	for _, v := range ok {
		if !v {
			return Authority{}, errors.New("unexpected field types")
		}
	}
	if a.Format != authorityFormat {
		return Authority{}, errors.New("unknown format")
	}
	if a.Authority != "local" && a.Authority != "remote" {
		return Authority{}, errors.New("unknown authority")
	}
	if a.Epoch, ok[0] = epochField(fields["epoch"]); !ok[0] {
		return Authority{}, errors.New("bad epoch")
	}
	var rawTargets []map[string]json.RawMessage
	if json.Unmarshal(fields["targets"], &rawTargets) != nil || len(rawTargets) == 0 || len(rawTargets) > 8 {
		return Authority{}, errors.New("bad targets")
	}
	for _, rt := range rawTargets {
		t, err := decodeTarget(rt)
		if err != nil {
			return Authority{}, err
		}
		a.Targets = append(a.Targets, t)
	}
	// Local records carry no transport choice, so a remote-only selection still reads them.
	if err := validTargets(a.Authority, a.Targets, private && a.Authority == "remote"); err != nil {
		return Authority{}, err
	}
	if a.Checksum != checksumOf(a.fields()) {
		return Authority{}, errors.New("bad checksum")
	}
	return a, nil
}

func decodeTarget(rt map[string]json.RawMessage) (Endpoint, error) {
	bad := errors.New("bad target")
	if rt == nil || !exactKeys(rt, "database", "hosts", "replicaSet", "tls") {
		return Endpoint{}, bad
	}
	var t Endpoint
	var ok1, ok2 bool
	t.Database, ok1 = stringField(rt["database"])
	t.ReplicaSet, ok2 = stringField(rt["replicaSet"])
	if !ok1 || !ok2 || (string(rt["tls"]) != "true" && string(rt["tls"]) != "false") {
		return Endpoint{}, bad
	}
	t.TLS = string(rt["tls"]) == "true"
	if json.Unmarshal(rt["hosts"], &t.Hosts) != nil || len(t.Hosts) == 0 {
		return Endpoint{}, bad
	}
	// The stored form must already be normalized: parse it back and compare.
	spec := strings.Join(t.Hosts, ",") + "/" + t.Database + "?tls=" + strconv.FormatBool(t.TLS)
	if t.ReplicaSet != "" {
		spec += "&replicaSet=" + t.ReplicaSet
	}
	parsed, err := ParseTarget(spec)
	if err != nil || !parsed.Equal(t) {
		return Endpoint{}, bad
	}
	return t, nil
}

func encodeAuthority(a Authority) []byte {
	a.Format = authorityFormat
	a.Checksum = checksumOf(a.fields())
	out, _ := json.MarshalIndent(a, "", "  ")
	return append(out, '\n')
}

// writeAuthority is the operator command: epochs only increase (max(previous + 1, now in ms)), like the pause.
// private (--private-network) selects the unencrypted remote endpoint; it is refused for local.
func writeAuthority(file, authority, reason string, targets []Endpoint, private bool, now time.Time) (Authority, error) {
	if !filepath.IsAbs(file) {
		return Authority{}, errors.New("--file must be absolute")
	}
	if authority != "local" && authority != "remote" {
		return Authority{}, errors.New("--authority must be local or remote")
	}
	if private && authority != "remote" {
		return Authority{}, errors.New("--private-network applies only to --authority remote")
	}
	if err := validTargets(authority, targets, private); err != nil {
		return Authority{}, err
	}
	if !validReason(reason) || reason == "" {
		return Authority{}, errors.New("--reason must be 1-200 printable ASCII characters")
	}
	epoch := now.UnixMilli()
	if data, err := os.ReadFile(file); err == nil {
		// The previous record only bounds the epoch: a valid record of either transport is accepted here
		// (a pre-decision abort writes local over a remote record).
		prev, err := decodeAuthority(data, false)
		if err != nil {
			prev, err = decodeAuthority(data, true)
		}
		if err != nil {
			return Authority{}, errors.New("preserve and inspect invalid authority file")
		}
		if prev.Epoch >= epoch {
			epoch = prev.Epoch + 1
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return Authority{}, errors.New("existing authority file is unreadable")
	}
	a := Authority{Authority: authority, Epoch: epoch, ChangedAt: now.UTC().Format("2006-01-02T15:04:05.000Z"),
		Reason: reason, Targets: targets}
	if err := writeFileAtomic(file, encodeAuthority(a)); err != nil {
		return Authority{}, err
	}
	a.Format = authorityFormat
	a.Checksum = checksumOf(a.fields())
	return a, nil
}

/* ---------- durable writes ---------- */

// writeFileAtomic: temp file in the same directory, fsync, rename, fsync directory. Mode 0644 (non-secret).
func writeFileAtomic(file string, data []byte) error {
	dir := filepath.Dir(file)
	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return err
	}
	tmp := filepath.Join(dir, fmt.Sprintf(".tmp-%d-%s", os.Getpid(), hex.EncodeToString(rnd[:])))
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o644)
	if err != nil {
		return err
	}
	err = f.Chmod(0o644)
	if err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, file)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return syncDir(dir)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// ackJSON matches JSON.stringify({ instance, epoch, state, inflight, at }) in writer-pause.mjs.
func ackJSON(instance string, epoch int64, state string, at time.Time) []byte {
	return []byte(`{"instance":` + jsString(instance) + `,"epoch":` + strconv.FormatInt(epoch, 10) +
		`,"state":` + jsString(state) + `,"inflight":0,"at":` + jsString(at.UTC().Format("2006-01-02T15:04:05.000Z")) + `}`)
}
