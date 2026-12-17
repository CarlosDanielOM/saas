package streams

import (
	"context"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/platform"
)

type fakeClock struct {
	now       time.Time
	sleeps    []time.Duration
	sleepErr  error
	sleepHook func(time.Duration)
}

func (c *fakeClock) Now() time.Time {
	if c.now.IsZero() {
		return time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	}
	return c.now
}
func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	c.sleeps = append(c.sleeps, d)
	if c.sleepHook != nil {
		c.sleepHook(d)
	}
	return c.sleepErr
}

type logRecord struct {
	level   string
	message string
	fields  map[string]any
	opt     platform.LogOptions
}

type fakeLogger struct {
	records []logRecord
}

func (l *fakeLogger) Log(_ context.Context, level, _ string, message string, fields map[string]any, opt platform.LogOptions) error {
	l.records = append(l.records, logRecord{level: level, message: message, fields: fields, opt: opt})
	return nil
}

type fakeGrowth struct {
	ended     []string
	observed  []string
	confirmed []string
	online    []OnlineEvent
	closed    int
}

func (g *fakeGrowth) RecordStreamEnded(_ context.Context, channelID string, _ map[string]any, _ time.Time, _ string) {
	g.ended = append(g.ended, channelID)
}
func (g *fakeGrowth) RecordStreamObserved(_ context.Context, channelID string, _ any, _ time.Time, _ string, _ string) {
	g.observed = append(g.observed, channelID)
}
func (g *fakeGrowth) RecordStreamConfirmed(_ context.Context, channelID string, _ any, _ time.Time) {
	g.confirmed = append(g.confirmed, channelID)
}
func (g *fakeGrowth) RecordOnlineObserved(_ context.Context, channelID string, event OnlineEvent) {
	g.online = append(g.online, event)
}
func (g *fakeGrowth) Close(context.Context) error {
	g.closed++
	return nil
}

type fakeQueues struct {
	summaryFn     func(ctx context.Context, input SummaryEnqueueInput) (QueueResult, error)
	clipFn        func(ctx context.Context, input ClipEnqueueInput) (QueueResult, error)
	summaryInputs []SummaryEnqueueInput
	clipInputs    []ClipEnqueueInput
}

func (q *fakeQueues) EnqueueStreamMemorySummary(ctx context.Context, input SummaryEnqueueInput) (QueueResult, error) {
	q.summaryInputs = append(q.summaryInputs, input)
	if q.summaryFn != nil {
		return q.summaryFn(ctx, input)
	}
	return QueueResult{Enqueued: true, Message: "Cron job durably accepted", DedupeKey: "cron:jobs:dedupe:summary"}, nil
}
func (q *fakeQueues) EnqueueClipRecommendation(ctx context.Context, input ClipEnqueueInput) (QueueResult, error) {
	q.clipInputs = append(q.clipInputs, input)
	if q.clipFn != nil {
		return q.clipFn(ctx, input)
	}
	return QueueResult{Enqueued: true, Message: "Cron job durably accepted", DedupeKey: "cron:jobs:dedupe:clip"}, nil
}

// fakeStore implements Store with function hooks; unset methods return safe
// zero values so each test only scripts the operations it exercises.
type fakeStore struct {
	Store

	hasSessionEventKeyFn    func(ctx context.Context, channelID, eventKey string) (bool, error)
	getSessionByEventKeyFn  func(ctx context.Context, channelID, eventKey string) (*Session, error)
	hasSessionIDEventKeyFn  func(ctx context.Context, sessionID bson.ObjectID, eventKey string) (bool, error)
	findSessionChanStreamFn func(ctx context.Context, channelID, streamID string) (*Session, error)
	findLiveSessionFn       func(ctx context.Context, channelID string) (*Session, error)
	findNewerSessionFn      func(ctx context.Context, channelID, streamID string, startedAt time.Time) (*Session, error)
	addClosedOnlineFn       func(ctx context.Context, session *Session, channel, eventKey string, recoverSnapshot bool, now time.Time) (bool, error)
	touchLiveSessionFn      func(ctx context.Context, session *Session, channel, eventKey string, now time.Time) (bool, error)
	upsertHistoricalFn      func(ctx context.Context, input HistoricalSessionInput) (bool, error)
	orphanLiveSessionFn     func(ctx context.Context, session *Session, startedAt time.Time) (bool, error)
	createLiveSessionFn     func(ctx context.Context, input CreateSessionInput) (*Session, error)
	findOfflineActiveFn     func(ctx context.Context, channelID string, endedAt time.Time, repairSessionID string) (*Session, error)
	findAmbiguousNewerFn    func(ctx context.Context, channelID string, excludeID bson.ObjectID, startedFrom, startedTo time.Time) (bool, error)
	findAmbiguousClosedFn   func(ctx context.Context, channelID string, excludeID bson.ObjectID, endedAt time.Time) (bool, error)
	markSessionOfflineFn    func(ctx context.Context, active *Session, endedAt time.Time, eventKey string) (bool, error)
	setOfflineStepReceiptFn func(ctx context.Context, sessionID bson.ObjectID, eventKey, step string, at time.Time) (bool, error)

	incrementLiveDonationFn  func(ctx context.Context, channelID string, amount float64) error
	incrementLiveCommandFn   func(ctx context.Context, channelID string, quantity float64) error
	incrementLiveMessageFn   func(ctx context.Context, channelID string, quantity float64) (*MessageSession, error)
	findNewestInWindowFn     func(ctx context.Context, channelID string, occurredAt time.Time) (*bson.ObjectID, error)
	incrementMetricKeyedFn   func(ctx context.Context, sessionID bson.ObjectID, channelID, field string, quantity float64, eventKey string, occurredAt time.Time) (bool, error)
	incrementMetricUnkeyedFn func(ctx context.Context, channelID, field string, quantity float64, occurredAt time.Time) (bool, error)
	findCompletedSessionsFn  func(ctx context.Context, channelID string, since time.Time) ([]Session, error)
	findLatestSnapshotFn     func(ctx context.Context, channelID string, sessionID bson.ObjectID) (*float64, error)

	recordTimelineParticipantFn func(ctx context.Context, channelID string, sessionID bson.ObjectID, startedAt time.Time, userID string, at time.Time) error
	captureStreamActivityFn     func(ctx context.Context, input ActivityCapture) error
	recordTimelineMomentFn      func(ctx context.Context, input TimelineMoment) error

	hasLedgerEventKeyFn  func(ctx context.Context, eventKey string) (bool, error)
	findLatestLedgerFn   func(ctx context.Context, platform, streamerID, userID string) (*Ledger, error)
	findActiveLedgerFn   func(ctx context.Context, platform, streamerID, userID string) (*Ledger, error)
	updateActiveLedgerFn func(ctx context.Context, active *Ledger, eventKey string, eventAt time.Time, fields LedgerStartFields) error
	endActiveLedgerFn    func(ctx context.Context, active *Ledger, eventKey string, endedAt time.Time) error
	updateEndedLedgerFn  func(ctx context.Context, ended *Ledger, eventKey string, endedAt time.Time) error
	insertLedgerFn       func(ctx context.Context, ledger Ledger, now time.Time) error

	readCachedLiveBoardFn     func(ctx context.Context) ([]LiveChannel, error)
	findLiveSessionsChansFn   func(ctx context.Context, channelIDs []string) ([]Session, error)
	deleteSnapshotsBeforeFn   func(ctx context.Context, cutoff time.Time) error
	findActiveLiveSessionsFn  func(ctx context.Context) ([]Session, error)
	createViewerSnapshotFn    func(ctx context.Context, snapshot ViewerSnapshot) error
	updateLiveSessionSampleFn func(ctx context.Context, input SampleUpdate) (bool, error)
	incrementOfflineChecksFn  func(ctx context.Context, session *Session) (*Session, error)
	closeSnapshotSessionFn    func(ctx context.Context, updated *Session, now time.Time) (bool, error)

	publishWidgetRefreshFn   func(ctx context.Context, channelID string) error
	loadTwitchAccountsFn     func(ctx context.Context, now time.Time) error
	listTwitchStreamerIDsFn  func(ctx context.Context) ([]string, error)
	canonicalBitsCreatedAtFn func(ctx context.Context, channelID string) (time.Time, bool, bool, error)
	findClipConfigFn         func(ctx context.Context, channelID string) (*ClipRecommendationConfig, error)
	findUserPlanFn           func(ctx context.Context, channelID string) (string, bool, error)
}

func (f *fakeStore) HasSessionEventKey(ctx context.Context, channelID, eventKey string) (bool, error) {
	if f.hasSessionEventKeyFn != nil {
		return f.hasSessionEventKeyFn(ctx, channelID, eventKey)
	}
	return false, nil
}
func (f *fakeStore) GetSessionByEventKey(ctx context.Context, channelID, eventKey string) (*Session, error) {
	if f.getSessionByEventKeyFn != nil {
		return f.getSessionByEventKeyFn(ctx, channelID, eventKey)
	}
	return nil, nil
}
func (f *fakeStore) HasSessionIDEventKey(ctx context.Context, sessionID bson.ObjectID, eventKey string) (bool, error) {
	if f.hasSessionIDEventKeyFn != nil {
		return f.hasSessionIDEventKeyFn(ctx, sessionID, eventKey)
	}
	return false, nil
}
func (f *fakeStore) FindSessionByChannelStream(ctx context.Context, channelID, streamID string) (*Session, error) {
	if f.findSessionChanStreamFn != nil {
		return f.findSessionChanStreamFn(ctx, channelID, streamID)
	}
	return nil, nil
}
func (f *fakeStore) FindLiveSession(ctx context.Context, channelID string) (*Session, error) {
	if f.findLiveSessionFn != nil {
		return f.findLiveSessionFn(ctx, channelID)
	}
	return nil, nil
}
func (f *fakeStore) FindNewerSession(ctx context.Context, channelID, streamID string, startedAt time.Time) (*Session, error) {
	if f.findNewerSessionFn != nil {
		return f.findNewerSessionFn(ctx, channelID, streamID, startedAt)
	}
	return nil, nil
}
func (f *fakeStore) AddClosedOnlineReceipt(ctx context.Context, session *Session, channel, eventKey string, recoverSnapshot bool, now time.Time) (bool, error) {
	if f.addClosedOnlineFn != nil {
		return f.addClosedOnlineFn(ctx, session, channel, eventKey, recoverSnapshot, now)
	}
	return true, nil
}
func (f *fakeStore) TouchLiveSession(ctx context.Context, session *Session, channel, eventKey string, now time.Time) (bool, error) {
	if f.touchLiveSessionFn != nil {
		return f.touchLiveSessionFn(ctx, session, channel, eventKey, now)
	}
	return true, nil
}
func (f *fakeStore) UpsertHistoricalSession(ctx context.Context, input HistoricalSessionInput) (bool, error) {
	if f.upsertHistoricalFn != nil {
		return f.upsertHistoricalFn(ctx, input)
	}
	return true, nil
}
func (f *fakeStore) OrphanLiveSession(ctx context.Context, session *Session, startedAt time.Time) (bool, error) {
	if f.orphanLiveSessionFn != nil {
		return f.orphanLiveSessionFn(ctx, session, startedAt)
	}
	return true, nil
}
func (f *fakeStore) CreateLiveSession(ctx context.Context, input CreateSessionInput) (*Session, error) {
	if f.createLiveSessionFn != nil {
		return f.createLiveSessionFn(ctx, input)
	}
	return &Session{ID: bson.NewObjectID(), ChannelID: input.ChannelID, StreamID: input.StreamID, StartedAt: input.StartedAt, Status: "live"}, nil
}
func (f *fakeStore) FindOfflineActiveSession(ctx context.Context, channelID string, endedAt time.Time, repairSessionID string) (*Session, error) {
	if f.findOfflineActiveFn != nil {
		return f.findOfflineActiveFn(ctx, channelID, endedAt, repairSessionID)
	}
	return nil, nil
}
func (f *fakeStore) FindAmbiguousNewerSession(ctx context.Context, channelID string, excludeID bson.ObjectID, startedFrom, startedTo time.Time) (bool, error) {
	if f.findAmbiguousNewerFn != nil {
		return f.findAmbiguousNewerFn(ctx, channelID, excludeID, startedFrom, startedTo)
	}
	return false, nil
}
func (f *fakeStore) FindAmbiguousOtherClosedSession(ctx context.Context, channelID string, excludeID bson.ObjectID, endedAt time.Time) (bool, error) {
	if f.findAmbiguousClosedFn != nil {
		return f.findAmbiguousClosedFn(ctx, channelID, excludeID, endedAt)
	}
	return false, nil
}
func (f *fakeStore) MarkSessionOffline(ctx context.Context, active *Session, endedAt time.Time, eventKey string) (bool, error) {
	if f.markSessionOfflineFn != nil {
		return f.markSessionOfflineFn(ctx, active, endedAt, eventKey)
	}
	return true, nil
}
func (f *fakeStore) SetOfflineStepReceipt(ctx context.Context, sessionID bson.ObjectID, eventKey, step string, at time.Time) (bool, error) {
	if f.setOfflineStepReceiptFn != nil {
		return f.setOfflineStepReceiptFn(ctx, sessionID, eventKey, step, at)
	}
	return true, nil
}
func (f *fakeStore) IncrementLiveDonation(ctx context.Context, channelID string, amount float64) error {
	if f.incrementLiveDonationFn != nil {
		return f.incrementLiveDonationFn(ctx, channelID, amount)
	}
	return nil
}
func (f *fakeStore) IncrementLiveCommand(ctx context.Context, channelID string, quantity float64) error {
	if f.incrementLiveCommandFn != nil {
		return f.incrementLiveCommandFn(ctx, channelID, quantity)
	}
	return nil
}
func (f *fakeStore) IncrementLiveMessage(ctx context.Context, channelID string, quantity float64) (*MessageSession, error) {
	if f.incrementLiveMessageFn != nil {
		return f.incrementLiveMessageFn(ctx, channelID, quantity)
	}
	return nil, nil
}
func (f *fakeStore) FindNewestSessionInWindow(ctx context.Context, channelID string, occurredAt time.Time) (*bson.ObjectID, error) {
	if f.findNewestInWindowFn != nil {
		return f.findNewestInWindowFn(ctx, channelID, occurredAt)
	}
	return nil, nil
}
func (f *fakeStore) IncrementSessionMetricKeyed(ctx context.Context, sessionID bson.ObjectID, channelID, field string, quantity float64, eventKey string, occurredAt time.Time) (bool, error) {
	if f.incrementMetricKeyedFn != nil {
		return f.incrementMetricKeyedFn(ctx, sessionID, channelID, field, quantity, eventKey, occurredAt)
	}
	return true, nil
}
func (f *fakeStore) IncrementSessionMetricUnkeyed(ctx context.Context, channelID, field string, quantity float64, occurredAt time.Time) (bool, error) {
	if f.incrementMetricUnkeyedFn != nil {
		return f.incrementMetricUnkeyedFn(ctx, channelID, field, quantity, occurredAt)
	}
	return false, nil
}
func (f *fakeStore) FindCompletedSessions(ctx context.Context, channelID string, since time.Time) ([]Session, error) {
	if f.findCompletedSessionsFn != nil {
		return f.findCompletedSessionsFn(ctx, channelID, since)
	}
	return []Session{}, nil
}
func (f *fakeStore) FindLatestSnapshotViewers(ctx context.Context, channelID string, sessionID bson.ObjectID) (*float64, error) {
	if f.findLatestSnapshotFn != nil {
		return f.findLatestSnapshotFn(ctx, channelID, sessionID)
	}
	return nil, nil
}
func (f *fakeStore) RecordTimelineParticipant(ctx context.Context, channelID string, sessionID bson.ObjectID, startedAt time.Time, userID string, at time.Time) error {
	if f.recordTimelineParticipantFn != nil {
		return f.recordTimelineParticipantFn(ctx, channelID, sessionID, startedAt, userID, at)
	}
	return nil
}
func (f *fakeStore) CaptureStreamActivity(ctx context.Context, input ActivityCapture) error {
	if f.captureStreamActivityFn != nil {
		return f.captureStreamActivityFn(ctx, input)
	}
	return nil
}
func (f *fakeStore) RecordTimelineMoment(ctx context.Context, input TimelineMoment) error {
	if f.recordTimelineMomentFn != nil {
		return f.recordTimelineMomentFn(ctx, input)
	}
	return nil
}
func (f *fakeStore) HasLedgerEventKey(ctx context.Context, eventKey string) (bool, error) {
	if f.hasLedgerEventKeyFn != nil {
		return f.hasLedgerEventKeyFn(ctx, eventKey)
	}
	return false, nil
}
func (f *fakeStore) FindLatestLedger(ctx context.Context, platform, streamerID, userID string) (*Ledger, error) {
	if f.findLatestLedgerFn != nil {
		return f.findLatestLedgerFn(ctx, platform, streamerID, userID)
	}
	return nil, nil
}
func (f *fakeStore) FindActiveLedger(ctx context.Context, platform, streamerID, userID string) (*Ledger, error) {
	if f.findActiveLedgerFn != nil {
		return f.findActiveLedgerFn(ctx, platform, streamerID, userID)
	}
	return nil, nil
}
func (f *fakeStore) UpdateActiveLedgerStart(ctx context.Context, active *Ledger, eventKey string, eventAt time.Time, fields LedgerStartFields) error {
	if f.updateActiveLedgerFn != nil {
		return f.updateActiveLedgerFn(ctx, active, eventKey, eventAt, fields)
	}
	return nil
}
func (f *fakeStore) EndActiveLedger(ctx context.Context, active *Ledger, eventKey string, endedAt time.Time) error {
	if f.endActiveLedgerFn != nil {
		return f.endActiveLedgerFn(ctx, active, eventKey, endedAt)
	}
	return nil
}
func (f *fakeStore) UpdateEndedLedgerEnd(ctx context.Context, ended *Ledger, eventKey string, endedAt time.Time) error {
	if f.updateEndedLedgerFn != nil {
		return f.updateEndedLedgerFn(ctx, ended, eventKey, endedAt)
	}
	return nil
}
func (f *fakeStore) InsertLedger(ctx context.Context, ledger Ledger, now time.Time) error {
	if f.insertLedgerFn != nil {
		return f.insertLedgerFn(ctx, ledger, now)
	}
	return nil
}
func (f *fakeStore) ReadCachedLiveBoard(ctx context.Context) ([]LiveChannel, error) {
	if f.readCachedLiveBoardFn != nil {
		return f.readCachedLiveBoardFn(ctx)
	}
	return []LiveChannel{}, nil
}
func (f *fakeStore) FindLiveSessionsForChannels(ctx context.Context, channelIDs []string) ([]Session, error) {
	if f.findLiveSessionsChansFn != nil {
		return f.findLiveSessionsChansFn(ctx, channelIDs)
	}
	return []Session{}, nil
}
func (f *fakeStore) DeleteSnapshotsBefore(ctx context.Context, cutoff time.Time) error {
	if f.deleteSnapshotsBeforeFn != nil {
		return f.deleteSnapshotsBeforeFn(ctx, cutoff)
	}
	return nil
}
func (f *fakeStore) FindActiveLiveSessions(ctx context.Context) ([]Session, error) {
	if f.findActiveLiveSessionsFn != nil {
		return f.findActiveLiveSessionsFn(ctx)
	}
	return []Session{}, nil
}
func (f *fakeStore) CreateViewerSnapshot(ctx context.Context, snapshot ViewerSnapshot) error {
	if f.createViewerSnapshotFn != nil {
		return f.createViewerSnapshotFn(ctx, snapshot)
	}
	return nil
}
func (f *fakeStore) UpdateLiveSessionSample(ctx context.Context, input SampleUpdate) (bool, error) {
	if f.updateLiveSessionSampleFn != nil {
		return f.updateLiveSessionSampleFn(ctx, input)
	}
	return true, nil
}
func (f *fakeStore) IncrementOfflineChecks(ctx context.Context, session *Session) (*Session, error) {
	if f.incrementOfflineChecksFn != nil {
		return f.incrementOfflineChecksFn(ctx, session)
	}
	return nil, nil
}
func (f *fakeStore) CloseSnapshotSession(ctx context.Context, updated *Session, now time.Time) (bool, error) {
	if f.closeSnapshotSessionFn != nil {
		return f.closeSnapshotSessionFn(ctx, updated, now)
	}
	return true, nil
}
func (f *fakeStore) PublishWidgetSessionRefresh(ctx context.Context, channelID string) error {
	if f.publishWidgetRefreshFn != nil {
		return f.publishWidgetRefreshFn(ctx, channelID)
	}
	return nil
}
func (f *fakeStore) LoadTwitchAccountsIntoCache(ctx context.Context, now time.Time) error {
	if f.loadTwitchAccountsFn != nil {
		return f.loadTwitchAccountsFn(ctx, now)
	}
	return nil
}
func (f *fakeStore) ListTwitchStreamerIDs(ctx context.Context) ([]string, error) {
	if f.listTwitchStreamerIDsFn != nil {
		return f.listTwitchStreamerIDsFn(ctx)
	}
	return []string{}, nil
}
func (f *fakeStore) CanonicalBitsCreatedAt(ctx context.Context, channelID string) (time.Time, bool, bool, error) {
	if f.canonicalBitsCreatedAtFn != nil {
		return f.canonicalBitsCreatedAtFn(ctx, channelID)
	}
	return time.Time{}, false, false, nil
}
func (f *fakeStore) FindClipRecommendationConfig(ctx context.Context, channelID string) (*ClipRecommendationConfig, error) {
	if f.findClipConfigFn != nil {
		return f.findClipConfigFn(ctx, channelID)
	}
	return nil, nil
}
func (f *fakeStore) FindUsersPlanTierByTwitchID(ctx context.Context, channelID string) (string, bool, error) {
	if f.findUserPlanFn != nil {
		return f.findUserPlanFn(ctx, channelID)
	}
	return "", false, nil
}
