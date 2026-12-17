package usage

import (
	"context"
	"time"
)

type fakeCache struct {
	values     map[string]string
	hashes     map[string]map[string]string
	lists      map[string][]string
	failSetNX  bool
	contend    bool
	evalResult any
	evalErr    error
	evalCalls  []fakeEvalCall
}

type fakeEvalCall struct {
	script string
	keys   []string
	args   []any
}

func newFakeCache() *fakeCache {
	return &fakeCache{values: map[string]string{}, hashes: map[string]map[string]string{}, lists: map[string][]string{}}
}

func (c *fakeCache) Eval(ctx context.Context, script string, keys []string, args ...any) (any, error) {
	c.evalCalls = append(c.evalCalls, fakeEvalCall{script: script, keys: keys, args: args})
	if c.evalErr != nil {
		return nil, c.evalErr
	}
	if c.evalResult != nil {
		return c.evalResult, nil
	}
	return int64(1), nil
}

func (c *fakeCache) Get(ctx context.Context, key string) (string, bool, error) {
	value, ok := c.values[key]
	return value, ok, nil
}

func (c *fakeCache) SetNX(ctx context.Context, key, value string, ttl time.Duration) (bool, error) {
	if c.failSetNX {
		return false, nil
	}
	if c.contend {
		if _, exists := c.values[key]; exists {
			return false, nil
		}
	}
	if c.values == nil {
		c.values = map[string]string{}
	}
	c.values[key] = value
	return true, nil
}

func (c *fakeCache) SetEX(ctx context.Context, key, value string, ttl time.Duration) error {
	if c.values == nil {
		c.values = map[string]string{}
	}
	c.values[key] = value
	return nil
}

func (c *fakeCache) Del(ctx context.Context, keys ...string) error {
	for _, key := range keys {
		delete(c.values, key)
	}
	return nil
}

func (c *fakeCache) Incr(ctx context.Context, key string) (int64, error) {
	if c.values == nil {
		c.values = map[string]string{}
	}
	value := int64(1)
	if existing, ok := c.values[key]; ok {
		parsed, _ := parseInt64(existing)
		value = parsed + 1
	}
	c.values[key] = itoa64(value)
	return value, nil
}

func parseInt64(s string) (int64, error) {
	var n int64
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, nil
		}
		n = n*10 + int64(s[i]-'0')
	}
	return n, nil
}

func (c *fakeCache) HGetAll(ctx context.Context, key string) (map[string]string, error) {
	result := map[string]string{}
	for k, v := range c.hashes[key] {
		result[k] = v
	}
	return result, nil
}

func (c *fakeCache) HSet(ctx context.Context, key string, values map[string]any) error {
	if c.hashes[key] == nil {
		c.hashes[key] = map[string]string{}
	}
	for k, v := range values {
		c.hashes[key][k] = evalString(v)
	}
	return nil
}

func (c *fakeCache) LLen(ctx context.Context, key string) (int64, error) {
	return int64(len(c.lists[key])), nil
}

func (c *fakeCache) LIndex(ctx context.Context, key string, index int64) (string, bool, error) {
	list := c.lists[key]
	if index < 0 || int(index) >= len(list) {
		return "", false, nil
	}
	return list[index], true, nil
}

func (c *fakeCache) RPush(ctx context.Context, key string, values ...any) error {
	for _, value := range values {
		c.lists[key] = append(c.lists[key], evalString(value))
	}
	return nil
}

type fakeLedgerStore struct {
	markDirty    func(ctx context.Context, channelID, customerID string) error
	upsert       func(ctx context.Context, key ReceiptKey, doc ReceiptDocument) (bool, error)
	fill         func(ctx context.Context, key ReceiptKey, doc ReceiptDocument, receiptSource *string) error
	rebuild      func(ctx context.Context, channelID, customerID string, tier Tier, from, to, now time.Time) error
	bulk         func(ctx context.Context, writes []BackfillWrite) error
	upsertState  func(ctx context.Context, channelID, customerID string, coverageStart, backfilledAt time.Time, reportVersion int) error
	findState    func(ctx context.Context, channelID, customerID string) (*LedgerState, error)
	loadTotal    func(ctx context.Context, channelID, customerID, fromDate, toDate string, now time.Time) (float64, error)
	findReceipts func(ctx context.Context, query ReceiptQuery) ([]ReceiptDocument, error)
	adjust       func(ctx context.Context, channelIDs []string, tier Tier, days int, now time.Time) error
}

func (s *fakeLedgerStore) MarkDashboardsDirty(ctx context.Context, channelID, customerID string) error {
	if s.markDirty != nil {
		return s.markDirty(ctx, channelID, customerID)
	}
	return nil
}

func (s *fakeLedgerStore) UpsertReceipt(ctx context.Context, key ReceiptKey, doc ReceiptDocument) (bool, error) {
	if s.upsert != nil {
		return s.upsert(ctx, key, doc)
	}
	return true, nil
}

func (s *fakeLedgerStore) FillReceiptEnrichment(ctx context.Context, key ReceiptKey, doc ReceiptDocument, receiptSource *string) error {
	if s.fill != nil {
		return s.fill(ctx, key, doc, receiptSource)
	}
	return nil
}

func (s *fakeLedgerStore) RebuildDaily(ctx context.Context, channelID, customerID string, tier Tier, from, to, now time.Time) error {
	if s.rebuild != nil {
		return s.rebuild(ctx, channelID, customerID, tier, from, to, now)
	}
	return nil
}

func (s *fakeLedgerStore) BulkWriteBackfill(ctx context.Context, writes []BackfillWrite) error {
	if s.bulk != nil {
		return s.bulk(ctx, writes)
	}
	return nil
}

func (s *fakeLedgerStore) UpsertLedgerState(ctx context.Context, channelID, customerID string, coverageStart, backfilledAt time.Time, reportVersion int) error {
	if s.upsertState != nil {
		return s.upsertState(ctx, channelID, customerID, coverageStart, backfilledAt, reportVersion)
	}
	return nil
}

func (s *fakeLedgerStore) FindLedgerState(ctx context.Context, channelID, customerID string) (*LedgerState, error) {
	if s.findState != nil {
		return s.findState(ctx, channelID, customerID)
	}
	return nil, nil
}

func (s *fakeLedgerStore) LoadDailyTotalSpent(ctx context.Context, channelID, customerID, fromDate, toDate string, now time.Time) (float64, error) {
	if s.loadTotal != nil {
		return s.loadTotal(ctx, channelID, customerID, fromDate, toDate, now)
	}
	return 0, nil
}

func (s *fakeLedgerStore) FindReceipts(ctx context.Context, query ReceiptQuery) ([]ReceiptDocument, error) {
	if s.findReceipts != nil {
		return s.findReceipts(ctx, query)
	}
	return nil, nil
}

func (s *fakeLedgerStore) AdjustRetention(ctx context.Context, channelIDs []string, tier Tier, days int, now time.Time) error {
	if s.adjust != nil {
		return s.adjust(ctx, channelIDs, tier, days, now)
	}
	return nil
}

type fakeDashboardStore struct {
	aggregate func(ctx context.Context, filter DashboardAggregateFilter) ([]DailyAggregateRow, error)
	findByKey func(ctx context.Context, key string) (*DashboardDocument, error)
	save      func(ctx context.Context, document DashboardDocument) error
	findOpen  func(ctx context.Context, now time.Time, limit int) ([]DashboardDocument, error)
	update    func(ctx context.Context, id any, data DashboardData, refreshedAt time.Time) error
	states    *fakeLedgerStore
}

func (s *fakeDashboardStore) AggregateDashboard(ctx context.Context, filter DashboardAggregateFilter) ([]DailyAggregateRow, error) {
	if s.aggregate != nil {
		return s.aggregate(ctx, filter)
	}
	return nil, nil
}

func (s *fakeDashboardStore) FindDashboardByKey(ctx context.Context, key string) (*DashboardDocument, error) {
	if s.findByKey != nil {
		return s.findByKey(ctx, key)
	}
	return nil, nil
}

func (s *fakeDashboardStore) SaveDashboard(ctx context.Context, document DashboardDocument) error {
	if s.save != nil {
		return s.save(ctx, document)
	}
	return nil
}

func (s *fakeDashboardStore) FindOpenDashboards(ctx context.Context, now time.Time, limit int) ([]DashboardDocument, error) {
	if s.findOpen != nil {
		return s.findOpen(ctx, now, limit)
	}
	return nil, nil
}

func (s *fakeDashboardStore) UpdateDashboardData(ctx context.Context, id any, data DashboardData, refreshedAt time.Time) error {
	if s.update != nil {
		return s.update(ctx, id, data, refreshedAt)
	}
	return nil
}

type fakeDashboardStates struct {
	fakeLedgerStore
}

func (s *fakeDashboardStates) FindLedgerState(ctx context.Context, channelID, customerID string) (*LedgerState, error) {
	if s.findState != nil {
		return s.findState(ctx, channelID, customerID)
	}
	return nil, nil
}
