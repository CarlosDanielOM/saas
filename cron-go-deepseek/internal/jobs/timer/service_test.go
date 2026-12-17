package timer

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/platform"
	"dimacron/internal/timers"
)

type fakeDeps struct {
	now            time.Time
	refreshCalls   []lockCall
	refreshResults []bool
	refreshErrs    []error
	values         map[string]string
	getErrs        map[string]error
	setCalls       []setCall
	setErrs        map[string]error
	hashes         map[string]map[string]string
	hgetErrs       map[string]error
	members        []string
	membersErr     error
	streamers      map[string]*Streamer
	streamerErrs   map[string]error
	executeCalls   []timers.TimerMessageOptions
	executeResults []ast.Result
	executeErrs    []error
	executeIndex   int
	activities     []timers.TimerActivity
	growthCalls    []growthCall
	logs           []logCall
}

type lockCall struct {
	token string
	ttl   time.Duration
}

type setCall struct {
	key   string
	value string
}

type growthCall struct {
	channelID string
	timerID   string
	firedAtMs int64
}

type logCall struct {
	level   string
	message string
	fields  map[string]any
	opt     platform.LogOptions
}

func newFakeDeps() *fakeDeps {
	return &fakeDeps{
		now:          time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC),
		values:       map[string]string{},
		getErrs:      map[string]error{},
		setErrs:      map[string]error{},
		hashes:       map[string]map[string]string{},
		hgetErrs:     map[string]error{},
		streamers:    map[string]*Streamer{},
		streamerErrs: map[string]error{},
	}
}

func (d *fakeDeps) Now() time.Time { return d.now }

func (d *fakeDeps) RefreshLock(_ context.Context, token string, ttl time.Duration) (bool, error) {
	index := len(d.refreshCalls)
	d.refreshCalls = append(d.refreshCalls, lockCall{token: token, ttl: ttl})
	valid := true
	if index < len(d.refreshResults) {
		valid = d.refreshResults[index]
	}
	var err error
	if index < len(d.refreshErrs) {
		err = d.refreshErrs[index]
	}
	if err != nil {
		return false, err
	}
	return valid, nil
}

func (d *fakeDeps) Get(_ context.Context, key string) (string, error) {
	if err := d.getErrs[key]; err != nil {
		return "", err
	}
	return d.values[key], nil
}

func (d *fakeDeps) Set(_ context.Context, key, value string) error {
	d.setCalls = append(d.setCalls, setCall{key: key, value: value})
	if err := d.setErrs[key]; err != nil {
		return err
	}
	d.values[key] = value
	return nil
}

func (d *fakeDeps) HGetAll(_ context.Context, key string) (map[string]string, error) {
	if err := d.hgetErrs[key]; err != nil {
		return nil, err
	}
	source := d.hashes[key]
	copied := make(map[string]string, len(source))
	for field, value := range source {
		copied[field] = value
	}
	return copied, nil
}

func (d *fakeDeps) SMembers(_ context.Context, key string) ([]string, error) {
	if key != timers.TimerActiveKey {
		return nil, errors.New("unexpected active key " + key)
	}
	if d.membersErr != nil {
		return nil, d.membersErr
	}
	return append([]string(nil), d.members...), nil
}

func (d *fakeDeps) GetStreamer(_ context.Context, channelID string) (*Streamer, error) {
	if err := d.streamerErrs[channelID]; err != nil {
		return nil, err
	}
	return d.streamers[channelID], nil
}

func (d *fakeDeps) ExecuteTimer(_ context.Context, options timers.TimerMessageOptions) (ast.Result, error) {
	index := d.executeIndex
	d.executeIndex++
	d.executeCalls = append(d.executeCalls, options)
	if index < len(d.executeErrs) && d.executeErrs[index] != nil {
		return ast.Result{}, d.executeErrs[index]
	}
	if index < len(d.executeResults) {
		return d.executeResults[index], nil
	}
	return ast.Result{
		ParsedText: options.Message,
		Delivery: ast.DeliveryResult{
			Attempted: true,
			Message:   "AST message delivered",
			Status:    200,
			Sent:      1,
		},
	}, nil
}

func (d *fakeDeps) RecordActivity(_ context.Context, activity timers.TimerActivity) {
	d.activities = append(d.activities, activity)
}

func (d *fakeDeps) RecordTimerDelivered(_ context.Context, channelID, timerID string, firedAtMs int64) {
	d.growthCalls = append(d.growthCalls, growthCall{channelID: channelID, timerID: timerID, firedAtMs: firedAtMs})
}

func (d *fakeDeps) Log(_ context.Context, level, message string, fields map[string]any, opt platform.LogOptions) {
	copied := make(map[string]any, len(fields))
	for key, value := range fields {
		copied[key] = value
	}
	d.logs = append(d.logs, logCall{level: level, message: message, fields: copied, opt: opt})
}

func testConfig() Config {
	return Config{
		IntervalMS:     60000,
		Interval:       60 * time.Second,
		LockKey:        "worker:timer:lock",
		LockTTLSeconds: 900,
		LockTTL:        900 * time.Second,
		LockRetryMS:    10000,
		LockRetry:      10 * time.Second,
		RunOnce:        true,
	}
}

func findSetCalls(calls []setCall, key string) []string {
	var values []string
	for _, call := range calls {
		if call.key == key {
			values = append(values, call.value)
		}
	}
	return values
}

func hasLog(logs []logCall, level, message string) bool {
	for _, entry := range logs {
		if entry.level == level && entry.message == message {
			return true
		}
	}
	return false
}

func TestPassLockLostStopsBeforeReadingChannels(t *testing.T) {
	deps := newFakeDeps()
	deps.refreshResults = []bool{false}
	svc := NewService(deps, testConfig(), "owner-1")
	_, err := svc.Pass(context.Background())
	if err == nil || !strings.Contains(err.Error(), "Worker lock lost; another timer worker appears active") {
		t.Fatalf("error = %v", err)
	}
	if len(deps.refreshCalls) != 1 || deps.refreshCalls[0] != (lockCall{token: "owner-1", ttl: 900 * time.Second}) {
		t.Fatalf("refresh calls = %+v", deps.refreshCalls)
	}
	if len(deps.setCalls) != 0 || len(deps.executeCalls) != 0 {
		t.Fatalf("tick did work after lock loss: %+v %+v", deps.setCalls, deps.executeCalls)
	}
}

func TestTickEmptyActiveSetDoesNothing(t *testing.T) {
	deps := newFakeDeps()
	svc := NewService(deps, testConfig(), "owner-1")
	outcome, err := svc.Pass(context.Background())
	if err != nil || outcome.Events != 0 {
		t.Fatalf("outcome = %+v err=%v", outcome, err)
	}
	if len(deps.setCalls) != 0 || len(deps.executeCalls) != 0 {
		t.Fatal("empty active set did work")
	}
}

func TestTickFiresDueTimerAdvancesLaterAndSkipsOffAndBadTimers(t *testing.T) {
	deps := newFakeDeps()
	channel := "canal-ñ😀"
	deps.members = []string{channel}
	deps.streamers[channel] = &Streamer{Name: "Streamer Ñandú😀", PlanTier: "pro"}
	deps.hashes[timers.TimerChannelKey(channel)] = map[string]string{
		"due":   `{"_id":"due","name":"hidratación😀","frequency":1,"frequencyUnit":"minutes","message":"Recordá $(user) ñ😀","active":true}`,
		"later": `{"_id":"later","name":"socials","frequency":5,"frequencyUnit":"minutes","message":"Follow","active":true}`,
		"off":   `{"_id":"off","name":"old","frequency":1,"frequencyUnit":"minutes","message":"Switched off","active":false}`,
		"bad":   `{not json`,
	}
	svc := NewService(deps, testConfig(), "owner-1")
	outcome, err := svc.Pass(context.Background())
	if err != nil {
		t.Fatalf("Pass error = %v", err)
	}
	if outcome.Events != 1 {
		t.Fatalf("events = %d, want 1", outcome.Events)
	}
	if len(deps.executeCalls) != 1 {
		t.Fatalf("execute calls = %+v", deps.executeCalls)
	}
	call := deps.executeCalls[0]
	wantOptions := timers.TimerMessageOptions{
		ChannelID:    channel,
		StreamerName: "Streamer Ñandú😀",
		TimerName:    "hidratación😀",
		Message:      "Recordá $(user) ñ😀",
		PlanTier:     ast.PlanPro,
	}
	if call != wantOptions {
		t.Fatalf("execute options = %+v, want %+v", call, wantOptions)
	}
	if len(deps.activities) != 1 {
		t.Fatalf("activities = %+v", deps.activities)
	}
	activity := deps.activities[0]
	if activity.ChannelID != channel || activity.Name != "hidratación😀" || activity.Trigger != "timer" ||
		activity.Func != "timer" || activity.Key != "due" || activity.Outcome != "ok" || activity.Reason != "" || activity.Error != "" {
		t.Fatalf("activity = %+v", activity)
	}
	if len(deps.growthCalls) != 1 {
		t.Fatalf("growth calls = %+v", deps.growthCalls)
	}
	wantGrowth := growthCall{channelID: channel, timerID: "due", firedAtMs: deps.now.UnixMilli()}
	if deps.growthCalls[0] != wantGrowth {
		t.Fatalf("growth = %+v, want %+v", deps.growthCalls[0], wantGrowth)
	}
	heartbeat := timers.TimerHeartbeatKey(channel, "due")
	heartbeatUnit := timers.TimerHeartbeatUnitKey(channel, "due")
	if got := findSetCalls(deps.setCalls, heartbeat); len(got) != 1 || got[0] != "0" {
		t.Fatalf("due heartbeat sets = %v", got)
	}
	if got := findSetCalls(deps.setCalls, heartbeatUnit); len(got) < 1 || got[len(got)-1] != "minutes" {
		t.Fatalf("due unit sets = %v", got)
	}
	laterHeartbeat := timers.TimerHeartbeatKey(channel, "later")
	laterUnit := timers.TimerHeartbeatUnitKey(channel, "later")
	if got := findSetCalls(deps.setCalls, laterHeartbeat); len(got) != 1 || got[0] != "1" {
		t.Fatalf("later heartbeat sets = %v", got)
	}
	if got := findSetCalls(deps.setCalls, laterUnit); len(got) != 1 || got[0] != "minutes" {
		t.Fatalf("later unit sets = %v", got)
	}
	if got := findSetCalls(deps.setCalls, timers.TimerHeartbeatKey(channel, "off")); len(got) != 0 {
		t.Fatalf("off timer was written: %v", got)
	}
	if len(deps.logs) != 1 || deps.logs[0].message != "Error parsing timer from cache" {
		t.Fatalf("logs = %+v", deps.logs)
	}
	if deps.logs[0].fields["channelID"] != channel || deps.logs[0].fields["timerID"] != "bad" || deps.logs[0].fields["error"] == "" {
		t.Fatalf("parse error fields = %+v", deps.logs[0].fields)
	}
}

func TestTimerLegacyHeartbeatMigrationAndMinuteUnits(t *testing.T) {
	deps := newFakeDeps()
	channel := "chan"
	deps.members = []string{channel}
	deps.streamers[channel] = &Streamer{Name: "streamer", PlanTier: ""}
	deps.hashes[timers.TimerChannelKey(channel)] = map[string]string{
		"legacy": `{"_id":"legacy","name":"legacy","frequency":15,"message":"Legacy","active":true}`,
		"minute": `{"_id":"minute","name":"minute","frequency":3,"frequencyUnit":"minutes","message":"Minute","active":true}`,
	}
	deps.values[timers.TimerHeartbeatKey(channel, "legacy")] = "14"
	deps.values[timers.TimerHeartbeatKey(channel, "minute")] = "2"
	svc := NewService(deps, testConfig(), "owner-1")
	outcome, err := svc.Pass(context.Background())
	if err != nil {
		t.Fatalf("Pass error = %v", err)
	}
	if outcome.Events != 1 {
		t.Fatalf("events = %d, want 1", outcome.Events)
	}
	if got := findSetCalls(deps.setCalls, timers.TimerHeartbeatKey(channel, "legacy")); len(got) != 1 || got[0] != "71" {
		t.Fatalf("legacy heartbeat = %v", got)
	}
	if got := findSetCalls(deps.setCalls, timers.TimerHeartbeatUnitKey(channel, "legacy")); len(got) != 1 || got[0] != "minutes" {
		t.Fatalf("legacy unit = %v", got)
	}
	if len(deps.executeCalls) != 1 || deps.executeCalls[0].TimerName != "minute" {
		t.Fatalf("execute calls = %+v", deps.executeCalls)
	}
	if deps.executeCalls[0].PlanTier != ast.PlanFree {
		t.Fatalf("empty plan tier = %q, want free", deps.executeCalls[0].PlanTier)
	}
	if got := findSetCalls(deps.setCalls, timers.TimerHeartbeatKey(channel, "minute")); len(got) < 1 || got[len(got)-1] != "0" {
		t.Fatalf("minute heartbeat = %v", got)
	}
}

func TestTimerDeliveryErrorRecordsFailureAndResetsHeartbeat(t *testing.T) {
	deps := newFakeDeps()
	channel := "chan"
	deps.members = []string{channel}
	deps.streamers[channel] = &Streamer{Name: "streamer", PlanTier: "free"}
	deps.hashes[timers.TimerChannelKey(channel)] = map[string]string{
		"due": `{"_id":"due","name":"name","frequency":1,"frequencyUnit":"minutes","message":"Message","active":true}`,
	}
	deps.executeResults = []ast.Result{{
		ParsedText: "Message",
		Delivery: ast.DeliveryResult{
			Attempted: true,
			Error:     true,
			Message:   "Message held for moderation review by Twitch",
			Type:      "held_for_moderation",
			Status:    200,
			Sent:      0,
		},
	}}
	svc := NewService(deps, testConfig(), "owner-1")
	outcome, err := svc.Pass(context.Background())
	if err != nil || outcome.Events != 1 {
		t.Fatalf("outcome = %+v err=%v", outcome, err)
	}
	if len(deps.activities) != 1 {
		t.Fatalf("activities = %+v", deps.activities)
	}
	activity := deps.activities[0]
	if activity.Outcome != "failed" || activity.Reason != "send_failed" || activity.Error != "Message held for moderation review by Twitch" {
		t.Fatalf("activity = %+v", activity)
	}
	if len(deps.growthCalls) != 0 {
		t.Fatalf("growth recorded for failed delivery: %+v", deps.growthCalls)
	}
	if got := findSetCalls(deps.setCalls, timers.TimerHeartbeatKey(channel, "due")); len(got) == 0 || got[len(got)-1] != "0" {
		t.Fatalf("heartbeat not reset: %v", got)
	}
	if len(deps.logs) != 0 {
		t.Fatalf("delivery failure must not log processing error: %+v", deps.logs)
	}
}

func TestTimerEmptyDeliveryCountsAsOkWithoutGrowth(t *testing.T) {
	deps := newFakeDeps()
	channel := "chan"
	deps.members = []string{channel}
	deps.streamers[channel] = &Streamer{Name: "streamer", PlanTier: "premium"}
	deps.hashes[timers.TimerChannelKey(channel)] = map[string]string{
		"due": `{"_id":"due","name":"name","frequency":1,"frequencyUnit":"minutes","message":"","active":true}`,
	}
	deps.executeResults = []ast.Result{{Delivery: ast.DeliveryResult{Message: "AST message delivered", Status: 200, Sent: 0}}}
	svc := NewService(deps, testConfig(), "owner-1")
	outcome, err := svc.Pass(context.Background())
	if err != nil || outcome.Events != 1 {
		t.Fatalf("outcome = %+v err=%v", outcome, err)
	}
	if len(deps.activities) != 1 || deps.activities[0].Outcome != "ok" || deps.activities[0].Reason != "" {
		t.Fatalf("activities = %+v", deps.activities)
	}
	if len(deps.growthCalls) != 0 {
		t.Fatalf("growth recorded for sent=0: %+v", deps.growthCalls)
	}
	if got := findSetCalls(deps.setCalls, timers.TimerHeartbeatKey(channel, "due")); len(got) == 0 || got[len(got)-1] != "0" {
		t.Fatalf("heartbeat not reset: %v", got)
	}
}

func TestTimerExecuteErrorLogsActivityAndResetsHeartbeat(t *testing.T) {
	deps := newFakeDeps()
	channel := "chan"
	deps.members = []string{channel}
	deps.streamers[channel] = &Streamer{Name: "streamer", PlanTier: "free"}
	deps.hashes[timers.TimerChannelKey(channel)] = map[string]string{
		"due": `{"_id":"due","name":"fallo😀","frequency":1,"frequencyUnit":"minutes","message":"Message","active":true}`,
	}
	providerErr := errors.New("engine ñandú falló")
	deps.executeErrs = []error{providerErr}
	svc := NewService(deps, testConfig(), "owner-1")
	outcome, err := svc.Pass(context.Background())
	if err != nil || outcome.Events != 1 {
		t.Fatalf("outcome = %+v err=%v", outcome, err)
	}
	if len(deps.activities) != 1 {
		t.Fatalf("activities = %+v", deps.activities)
	}
	activity := deps.activities[0]
	if activity.Outcome != "failed" || activity.Reason != "error" || activity.Error != providerErr.Error() {
		t.Fatalf("activity = %+v", activity)
	}
	if len(deps.growthCalls) != 0 {
		t.Fatal("growth recorded after execute error")
	}
	if len(deps.logs) != 1 || deps.logs[0].message != "Error processing timer" || deps.logs[0].level != platform.LogLevelError {
		t.Fatalf("logs = %+v", deps.logs)
	}
	fields := deps.logs[0].fields
	if fields["channelID"] != channel || fields["timerName"] != "fallo😀" || fields["error"] != providerErr.Error() {
		t.Fatalf("log fields = %+v", fields)
	}
	if deps.logs[0].opt.Destination != platform.LogDestinationConsole || deps.logs[0].opt.ChannelID != channel {
		t.Fatalf("log options = %+v", deps.logs[0].opt)
	}
	if got := findSetCalls(deps.setCalls, timers.TimerHeartbeatKey(channel, "due")); len(got) == 0 || got[len(got)-1] != "0" {
		t.Fatalf("heartbeat not reset: %v", got)
	}
	if got := findSetCalls(deps.setCalls, timers.TimerHeartbeatUnitKey(channel, "due")); len(got) == 0 || got[len(got)-1] != "minutes" {
		t.Fatalf("unit not reset: %v", got)
	}
}

func TestChannelAndStreamerErrorsAreCaughtAndNextChannelRuns(t *testing.T) {
	deps := newFakeDeps()
	deps.members = []string{"bad-hash", "missing-streamer", "good"}
	deps.hashes["bad-hash"] = map[string]string{"x": `{"_id":"x","active":true}`}
	deps.hgetErrs[timers.TimerChannelKey("bad-hash")] = errors.New("hget ñ😀")
	deps.hashes["missing-streamer"] = map[string]string{"x": `{"_id":"x","active":true}`}
	deps.streamers["good"] = &Streamer{Name: "good", PlanTier: "free"}
	deps.hashes[timers.TimerChannelKey("good")] = map[string]string{
		"due": `{"_id":"due","name":"name","frequency":1,"frequencyUnit":"minutes","message":"Message","active":true}`,
	}
	svc := NewService(deps, testConfig(), "owner-1")
	outcome, err := svc.Pass(context.Background())
	if err != nil {
		t.Fatalf("Pass error = %v", err)
	}
	if outcome.Events != 1 {
		t.Fatalf("events = %d, want 1", outcome.Events)
	}
	if !hasLog(deps.logs, platform.LogLevelError, "Error processing channel timers") {
		t.Fatalf("missing channel error log: %+v", deps.logs)
	}
	foundFields := false
	for _, entry := range deps.logs {
		if entry.message == "Error processing channel timers" {
			foundFields = entry.fields["channelID"] == "bad-hash" && entry.fields["error"] == "hget ñ😀"
		}
	}
	if !foundFields {
		t.Fatalf("channel error fields = %+v", deps.logs)
	}

	deps2 := newFakeDeps()
	deps2.members = []string{"chan"}
	deps2.streamerErrs["chan"] = errors.New("lookup ñ")
	deps2.hashes[timers.TimerChannelKey("chan")] = map[string]string{
		"due": `{"_id":"due","active":true}`,
	}
	svc2 := NewService(deps2, testConfig(), "owner-1")
	if _, err := svc2.Pass(context.Background()); err != nil {
		t.Fatalf("streamer error Pass = %v", err)
	}
	if !hasLog(deps2.logs, platform.LogLevelError, "Error processing channel timers") {
		t.Fatalf("missing streamer channel error log: %+v", deps2.logs)
	}
	if len(deps2.executeCalls) != 0 {
		t.Fatal("timer executed without streamer")
	}
}

func TestSchedulerPassErrorHandlingAndRunOnStart(t *testing.T) {
	t.Run("runOnStart false skips first pass then catches tick errors while lock holds", func(t *testing.T) {
		deps := newFakeDeps()
		deps.membersErr = errors.New("redis caído ñ😀")
		cfg := testConfig()
		cfg.RunOnce = false
		cfg.RunOnStart = false
		svc := NewService(deps, cfg, "owner-1")
		outcome, err := svc.Pass(context.Background())
		if err != nil || outcome.Events != 0 {
			t.Fatalf("first pass = %+v, %v", outcome, err)
		}
		if len(deps.refreshCalls) != 0 {
			t.Fatalf("first skipped pass refreshed lock: %+v", deps.refreshCalls)
		}
		outcome, err = svc.Pass(context.Background())
		if err != nil || outcome.Events != 0 {
			t.Fatalf("second pass = %+v, %v", outcome, err)
		}
		if len(deps.refreshCalls) != 2 {
			t.Fatalf("refresh calls = %d, want tick + recheck = 2", len(deps.refreshCalls))
		}
		if !hasLog(deps.logs, platform.LogLevelError, "Error during timer tick") {
			t.Fatalf("missing tick error log: %+v", deps.logs)
		}
		for _, entry := range deps.logs {
			if entry.message == "Error during timer tick" && entry.fields["error"] != "redis caído ñ😀" {
				t.Fatalf("tick error fields = %+v", entry.fields)
			}
		}
	})

	t.Run("runOnStart true propagates first tick error", func(t *testing.T) {
		deps := newFakeDeps()
		deps.membersErr = errors.New("redis ñ")
		cfg := testConfig()
		cfg.RunOnce = false
		cfg.RunOnStart = true
		svc := NewService(deps, cfg, "owner-1")
		if _, err := svc.Pass(context.Background()); err == nil || !strings.Contains(err.Error(), "redis ñ") {
			t.Fatalf("first runOnStart error = %v", err)
		}
		if len(deps.refreshCalls) != 1 {
			t.Fatalf("refresh calls = %d", len(deps.refreshCalls))
		}
		if hasLog(deps.logs, platform.LogLevelError, "Error during timer tick") {
			t.Fatalf("run-on-start error should propagate without loop log: %+v", deps.logs)
		}
	})

	t.Run("lock lost in scheduler loop logs and exits", func(t *testing.T) {
		deps := newFakeDeps()
		cfg := testConfig()
		cfg.RunOnce = false
		cfg.RunOnStart = false
		svc := NewService(deps, cfg, "owner-1")
		if _, err := svc.Pass(context.Background()); err != nil {
			t.Fatalf("skip pass = %v", err)
		}
		deps.refreshResults = []bool{true, false}
		deps.membersErr = errors.New("tick boom")
		// refresh calls indices: skip pass did not refresh. This pass: tick index 0 true, recheck index 1 false.
		_, err := svc.Pass(context.Background())
		if err == nil || err.Error() != "Worker lock is no longer valid" {
			t.Fatalf("lock lost error = %v", err)
		}
		if !hasLog(deps.logs, platform.LogLevelWarn, "Worker lock is no longer valid. Exiting process to avoid duplicate workers.") {
			t.Fatalf("missing lock warn log: %+v", deps.logs)
		}
		for _, entry := range deps.logs {
			if entry.message == "Worker lock is no longer valid. Exiting process to avoid duplicate workers." && entry.fields["lockKey"] != "worker:timer:lock" {
				t.Fatalf("warn fields = %+v", entry.fields)
			}
		}
	})

	t.Run("refresh error after tick error propagates", func(t *testing.T) {
		deps := newFakeDeps()
		cfg := testConfig()
		cfg.RunOnce = false
		cfg.RunOnStart = false
		svc := NewService(deps, cfg, "owner-1")
		if _, err := svc.Pass(context.Background()); err != nil {
			t.Fatalf("skip pass = %v", err)
		}
		deps.membersErr = errors.New("tick boom")
		refreshErr := errors.New("refresh boom")
		deps.refreshResults = []bool{true, false}
		deps.refreshErrs = []error{nil, refreshErr}
		if _, err := svc.Pass(context.Background()); !errors.Is(err, refreshErr) {
			t.Fatalf("refresh error = %v", err)
		}
	})
}

func TestServiceLogForwardsFieldsAndHandlesNilDependencies(t *testing.T) {
	deps := newFakeDeps()
	svc := NewService(deps, testConfig(), "owner")
	fields := map[string]any{"channelID": "canal-ñ😀", "error": "falló ñ😀"}
	opt := platform.LogOptions{
		Destination: platform.LogDestinationConsole,
		ChannelID:   "canal-ñ😀",
	}
	svc.log(context.Background(), platform.LogLevelWarn, "Aviso ñ😀", fields, opt)
	if len(deps.logs) != 1 {
		t.Fatalf("logs = %+v", deps.logs)
	}
	entry := deps.logs[0]
	if entry.level != platform.LogLevelWarn || entry.message != "Aviso ñ😀" ||
		entry.fields["channelID"] != "canal-ñ😀" || entry.fields["error"] != "falló ñ😀" ||
		entry.opt != opt {
		t.Fatalf("log entry = %+v", entry)
	}

	nilDeps := NewService(nil, testConfig(), "owner")
	nilDeps.log(context.Background(), platform.LogLevelError, "sin dependencias", nil, platform.LogOptions{})
}

func TestDelayAndParseTimerJSON(t *testing.T) {
	cfg := testConfig()
	cfg.Interval = 75 * time.Second
	svc := NewService(newFakeDeps(), cfg, "owner")
	if got := svc.Delay(platform.Outcome{}, nil); got != 75*time.Second {
		t.Fatalf("Delay = %s", got)
	}

	timer, skip, err := parseTimerJSON(`{"_id":5,"active":1,"frequency":"5","message":42,"name":""}`)
	if err != nil || skip {
		t.Fatalf("parse result = %+v skip=%v err=%v", timer, skip, err)
	}
	if timer.ID != "5" || timer.Frequency != 5 || timer.Message != "42" || timer.Name != "" || timer.FiringName != "5" {
		t.Fatalf("timer = %+v", timer)
	}
	timer, skip, err = parseTimerJSON(`{"active":"false","frequency":2.5,"frequencyUnit":3,"message":null}`)
	if err != nil || skip {
		t.Fatalf("truthy string active = %+v skip=%v err=%v", timer, skip, err)
	}
	if timer.ID != "undefined" || timer.Frequency != 2.5 || timer.FrequencyUnit != "" || timer.Message != "" {
		t.Fatalf("coerced timer = %+v", timer)
	}
	for _, raw := range []string{`[]`, `123`, `"x"`, `true`, `{}`, `{"active":0}`} {
		if _, skip, err := parseTimerJSON(raw); err != nil || !skip {
			t.Fatalf("parseTimerJSON(%s) = skip=%v err=%v, want skip", raw, skip, err)
		}
	}
	if _, skip, err := parseTimerJSON(`null`); err == nil || skip {
		t.Fatalf("null parse = skip=%v err=%v, want error", skip, err)
	}
	if _, _, err := parseTimerJSON(`{bad`); err == nil {
		t.Fatal("malformed JSON did not error")
	}
	if got := timers.ParseIntPrefix(""); !math.IsNaN(got) {
		t.Fatalf("empty ParseIntPrefix = %v", got)
	}
}
