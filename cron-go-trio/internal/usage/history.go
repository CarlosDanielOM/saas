package usage

import (
	"context"
	"math"
	"slices"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/core"
	"dimacron/internal/doc"
)

// Adaptive Polar history reading defaults.
//
// Polar caps practical pagination at polarMaxPages (100 pages = 10,000 events)
// per range and enforces ~300 req/min per organization. When a stream exceeds
// polarMaxPages, FetchTransactions splits that stream's time span into
// millisecond-aligned contiguous subranges sequentially (no concurrency),
// keeping full-range credit overlap and classification intact.
const (
	polarMaxSplitFanout        = 8
	polarMaxSplitDepth         = 34
	polarMinSubrangeSpan       = time.Millisecond
	polarMaxSubrangesPerStream = 256
	polarMaxRequestsPerStream  = 2500
	polarMaxOversizedPerStream = 1200
	polarMaxTotalRequests      = 3000
	polarPagePacing            = 250 * time.Millisecond
)

// HistoryLimits bounds adaptive subrange splitting and total request work.
// Zero values fall back to the package defaults.
type HistoryLimits struct {
	MaxPagesPerSubrange       int           // maximum pages read per subrange (default: polarMaxPages = 100)
	TargetPagesPerSubrange    int           // desired pages per child when maxPage is known (default: MaxPagesPerSubrange/2)
	MaxSplitFanout            int           // maximum child subranges per split (default: 8)
	MaxSplitDepth             int           // maximum split depth from the initial stream window (default: 34)
	MinSubrangeSpan           time.Duration // minimum width of any split child, at least 1 ms (default: 1 ms)
	MaxSubrangesPerStream     int           // maximum total subranges processed in one stream (default: 256)
	MaxRequestsPerStream      int           // maximum event-list page requests in one stream (default: 2500)
	MaxOversizedReqsPerStream int           // maximum requests spent on oversized ranges before splitting fails (default: 1200)
	MaxTotalRequests          int           // maximum event-list page requests across all streams (default: 3000)
}

func (l HistoryLimits) resolve() HistoryLimits {
	if l.MaxPagesPerSubrange <= 0 {
		l.MaxPagesPerSubrange = polarMaxPages
	}
	if l.TargetPagesPerSubrange <= 0 {
		l.TargetPagesPerSubrange = max(1, l.MaxPagesPerSubrange/2)
	}
	if l.TargetPagesPerSubrange > l.MaxPagesPerSubrange {
		l.TargetPagesPerSubrange = l.MaxPagesPerSubrange
	}
	if l.MaxSplitFanout < 2 {
		l.MaxSplitFanout = polarMaxSplitFanout
	}
	if l.MaxSplitDepth <= 0 {
		l.MaxSplitDepth = polarMaxSplitDepth
	}
	if l.MinSubrangeSpan < time.Millisecond {
		l.MinSubrangeSpan = polarMinSubrangeSpan
	}
	if l.MaxSubrangesPerStream <= 0 {
		l.MaxSubrangesPerStream = polarMaxSubrangesPerStream
	}
	if l.MaxRequestsPerStream <= 0 {
		l.MaxRequestsPerStream = polarMaxRequestsPerStream
	}
	if l.MaxOversizedReqsPerStream <= 0 {
		l.MaxOversizedReqsPerStream = polarMaxOversizedPerStream
	}
	if l.MaxTotalRequests <= 0 {
		l.MaxTotalRequests = polarMaxTotalRequests
	}
	return l
}

// History fetches and classifies Polar usage history.
type History struct {
	List    EventLister
	Sources CreditSourceReadsFactory
	Clock   core.Clock
	Pacing  time.Duration // minimum interval between consecutive event list requests; 0 disables pacing
	Limits  HistoryLimits
}

// NewHistory reads Polar through the shared billing client with provider pacing.
func NewHistory(env *core.Env) *History {
	client := billing.New(env)
	clock := env.Clock
	if clock == nil {
		clock = core.RealClock{}
	}
	return &History{
		List:    polarEventLister(client, clock),
		Sources: func(customerID string) CreditSourceReads { return NewPolarCreditSourceReads(client, customerID) },
		Clock:   clock,
		Pacing:  polarPagePacing,
	}
}

type historyStream struct {
	name, source string
	normalize    func(map[string]any) (Transaction, bool)
}

type timeRange struct {
	start, end    time.Time
	depth         int
	parentMaxPage float64
}

type historyPacer struct {
	clock    core.Clock
	interval time.Duration
	started  bool
	lastAt   time.Time
}

func (p *historyPacer) wait(ctx context.Context) error {
	if p.interval <= 0 {
		return nil
	}
	clock := p.clock
	if clock == nil {
		clock = core.RealClock{}
	}
	now := clock.Now()
	if p.started {
		elapsed := now.Sub(p.lastAt)
		if elapsed < 0 {
			elapsed = 0
		}
		if wait := p.interval - elapsed; wait > 0 {
			if err := clock.Sleep(ctx, wait); err != nil {
				return err
			}
			now = clock.Now()
		}
	}
	p.started = true
	p.lastAt = now
	return nil
}

type fetchBudget struct {
	limits        HistoryLimits
	totalRequests int
	pacer         historyPacer
}

// FetchTransactions is fetchAiUsageTransactions: every ai_usage event in the
// window and the AI meter credits (with their verified purpose), newest first.
// Oversized streams (>100 pages) adaptively split into bounded sequential
// subranges while preserving the full-range credit matching overlap and
// classification. Any failure aborts the whole fetch so callers write nothing
// partially and the job retries cleanly.
func (h *History) FetchTransactions(ctx context.Context, customerID string, window Window) ([]Transaction, error) {
	transactions := map[string]Transaction{}
	var sourceEvents orderedEvents
	streams := []historyStream{
		{"ai_usage", "user", NormalizeUsageEvent},
		{"meter.credited", "system", NormalizeCreditEvent},
		{"benefit.granted", "system", nil},
		{"benefit.cycled", "system", nil},
	}
	start, end := doc.JSTime(window.Start), doc.JSTime(window.End)
	budget := &fetchBudget{
		limits: h.Limits.resolve(),
		pacer:  historyPacer{clock: h.Clock, interval: h.Pacing},
	}
	for _, stream := range streams {
		streamStart, streamEnd := start, end
		if stream.source == "system" {
			streamStart = start.Add(-CreditSourceMatchMS * time.Millisecond)
			streamEnd = end.Add(CreditSourceMatchMS * time.Millisecond)
		}
		if err := h.fetchStream(ctx, customerID, stream, start, end, streamStart, streamEnd, budget, transactions, &sourceEvents); err != nil {
			return nil, err
		}
	}
	reads := h.Sources(customerID)
	sources, err := ClassifyCreditSources(ctx, customerID, sourceEvents.values(), reads)
	if err != nil {
		return nil, err
	}
	for _, s := range sources {
		if t, ok := transactions[creditSourceIDPrefix+s.EventID]; ok {
			kind := s.Type
			t.AdjustmentType = &kind
			transactions[t.ID] = t
		}
	}
	out := make([]Transaction, 0, len(transactions))
	for _, t := range transactions {
		out = append(out, t)
	}
	slices.SortStableFunc(out, TransactionOrder)
	return out, nil
}

func (h *History) fetchStream(
	ctx context.Context,
	customerID string,
	stream historyStream,
	windowStart, windowEnd time.Time,
	streamStart, streamEnd time.Time,
	budget *fetchBudget,
	transactions map[string]Transaction,
	sourceEvents *orderedEvents,
) error {
	stack := []timeRange{{start: streamStart, end: streamEnd}}
	streamRequests := 0
	streamOversizedReqs := 0
	subrangesCreated := 1

	for len(stack) > 0 {
		r := stack[len(stack)-1]
		stack = stack[:len(stack)-1]

		events, overflow, maxPage, subReqs, err := h.fetchSubrange(ctx, customerID, stream, r, budget, &streamRequests)
		if err != nil {
			return err
		}
		if !overflow {
			for _, event := range events {
				if id, ok := event["id"].(string); ok && stream.source == "system" {
					sourceEvents.set(id, event)
				}
				if stream.normalize == nil {
					continue
				}
				if t, ok := stream.normalize(event); ok {
					at, _ := ParseDate(t.OccurredAt)
					if !at.Before(windowStart) && at.Before(windowEnd) {
						transactions[t.ID] = t
					}
				}
			}
			continue
		}

		streamOversizedReqs += subReqs
		if streamOversizedReqs >= budget.limits.MaxOversizedReqsPerStream {
			return ErrHistoryTooLarge
		}
		if r.depth >= budget.limits.MaxSplitDepth {
			return ErrHistoryTooLarge
		}
		remainingSubranges := budget.limits.MaxSubrangesPerStream - subrangesCreated
		if remainingSubranges < 2 {
			return ErrHistoryTooLarge
		}
		children, ok := splitTimeRange(r, maxPage, budget.limits, remainingSubranges)
		if !ok {
			return ErrHistoryTooLarge
		}
		subrangesCreated += len(children)
		// Push oldest-to-newest so LIFO pop visits newest-to-oldest, matching
		// Polar's sorting=-timestamp order across split subranges.
		stack = append(stack, children...)
	}
	return nil
}

func (h *History) fetchSubrange(
	ctx context.Context,
	customerID string,
	stream historyStream,
	r timeRange,
	budget *fetchBudget,
	streamRequests *int,
) ([]map[string]any, bool, float64, int, error) {
	var events []map[string]any
	subReqs := 0
	maxPages := budget.limits.MaxPagesPerSubrange
	for page := 1; page <= maxPages; page++ {
		if err := ctx.Err(); err != nil {
			return nil, false, 0, subReqs, err
		}
		if *streamRequests >= budget.limits.MaxRequestsPerStream || budget.totalRequests >= budget.limits.MaxTotalRequests {
			return nil, false, 0, subReqs, ErrHistoryTooLarge
		}
		if err := budget.pacer.wait(ctx); err != nil {
			return nil, false, 0, subReqs, err
		}
		*streamRequests++
		budget.totalRequests++
		subReqs++

		request := EventsRequest{
			CustomerID: customerID,
			Name:       stream.name,
			Source:     stream.source,
			Start:      r.start,
			End:        r.end,
			Page:       page,
			Limit:      polarPageSize,
		}
		result, err := h.List(ctx, request)
		if err != nil {
			return nil, false, 0, subReqs, err
		}
		for _, item := range result.Items {
			if item == nil {
				return nil, false, 0, subReqs, errTypeError
			}
			if event, isObject := item.(map[string]any); isObject {
				events = append(events, event)
			}
		}
		if result.MaxPage != nil {
			if *result.MaxPage > float64(maxPages) {
				// Avoid fetching pages 2..maxPages when Polar already reports
				// this range exceeds the per-subrange page limit.
				return nil, true, *result.MaxPage, subReqs, nil
			}
			if float64(page) >= *result.MaxPage || math.IsNaN(*result.MaxPage) {
				return events, false, 0, subReqs, nil
			}
			continue
		}
		another := result.HasNextPage || len(result.Items) == polarPageSize
		if !another {
			return events, false, 0, subReqs, nil
		}
	}
	return nil, true, 0, subReqs, nil
}

// splitTimeRange partitions [r.start, r.end] into contiguous millisecond-aligned
// subranges sharing exact millisecond boundaries so neither inclusive nor
// half-open servers drop sub-millisecond timestamps.
func splitTimeRange(r timeRange, maxPage float64, limits HistoryLimits, maxParts int) ([]timeRange, bool) {
	startMS := r.start.UnixMilli()
	endMS := r.end.UnixMilli()
	spanMS := endMS - startMS
	minMS := max(int64(1), limits.MinSubrangeSpan.Milliseconds())
	if spanMS < 2*minMS || maxParts < 2 {
		return nil, false
	}

	parts := 2
	if maxPage > float64(limits.MaxPagesPerSubrange) && doc.IsFinite(maxPage) {
		// Fan out proportionally when maxPage is known and not stuck in a narrow
		// spike; fall back to binary search when density did not drop.
		if r.parentMaxPage == 0 || maxPage < r.parentMaxPage*0.75 {
			estimatedFloat := math.Ceil(maxPage / float64(limits.TargetPagesPerSubrange))
			if estimatedFloat >= float64(limits.MaxSplitFanout) {
				parts = limits.MaxSplitFanout
			} else if estimated := int(estimatedFloat); estimated > parts {
				parts = estimated
			}
		}
	}
	if parts > maxParts {
		parts = maxParts
	}
	if maxBySpan := spanMS / minMS; int64(parts) > maxBySpan {
		parts = int(maxBySpan)
	}
	if parts < 2 {
		return nil, false
	}

	base := spanMS / int64(parts)
	rem := spanMS % int64(parts)
	children := make([]timeRange, parts)
	cursor := startMS
	nextParentMax := 0.0
	if doc.IsFinite(maxPage) && maxPage > 0 {
		nextParentMax = maxPage
	}
	for i := 0; i < parts; i++ {
		width := base
		if int64(i) < rem {
			width++
		}
		next := cursor + width
		children[i] = timeRange{
			start:         msTime(cursor),
			end:           msTime(next),
			depth:         r.depth + 1,
			parentMaxPage: nextParentMax,
		}
		cursor = next
	}
	return children, true
}
