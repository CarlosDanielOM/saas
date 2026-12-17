package widgets

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/domain"
	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

// Action is a widget control action name.
type Action string

const (
	ActionSelect    Action = "select"
	ActionConfigure Action = "configure"
	ActionStart     Action = "start"
	ActionShow      Action = "show"
	ActionHide      Action = "hide"
	ActionReset     Action = "reset"
	ActionRetryPoll Action = "retry-poll"
	ActionRole      Action = "role"
	ActionLayout    Action = "layout"
	ActionProgress  Action = "progress"
	ActionEvents    Action = "events"
)

const (
	widgetPollSegments       = 5
	widgetReceiptWindowMs    = int64(24 * 60 * 60 * 1000)
	widgetEventRetentionMs   = int64(24 * 60 * 60 * 1000)
	widgetReceiptLimit       = 200
	widgetPremiumDeferMs     = int64(60_000)
	widgetPollStartingHoldMs = int64(30_000)
	widgetPollRetryMs        = int64(5_000)
	widgetPollActiveRetryMs  = int64(3_000)
	widgetRevealHoldMs       = int64(3_500)
	widgetCharacterHoldMs    = int64(3_000)
	widgetResultHoldMs       = int64(3_000)
)

// SpecialContext is the narrow AST context used to launch one widget poll.
type SpecialContext struct {
	ChannelID        string
	ScopeType        string
	ScopeName        string
	UserPlan         string
	UserLevel        int
	LiteralArguments bool
}

// SpecialRenderer executes the shared special-command parser/renderer. The
// worker job owns the ast.Engine and adapts it here so the widgets feature
// package never imports internal/commands (avoiding a cycle with AST functions
// that publish widget signals through this package).
type SpecialRenderer interface {
	RenderSpecial(ctx context.Context, source string, spec SpecialContext) (string, error)
}

// SpecialRendererFunc adapts a function to SpecialRenderer.
type SpecialRendererFunc func(ctx context.Context, source string, spec SpecialContext) (string, error)

// RenderSpecial implements SpecialRenderer.
func (f SpecialRendererFunc) RenderSpecial(ctx context.Context, source string, spec SpecialContext) (string, error) {
	return f(ctx, source, spec)
}

// Client is the widgets feature service shared by the worker, the
// widget-actions-v1 consumer and AST signal functions. Construction performs
// no I/O.
type Client struct {
	env      *platform.Env
	store    widgetStore
	polls    pollSource
	renderer SpecialRenderer
	rng      randomSource
	clock    platform.Clock
}

var _ domain.WidgetActionsDeps = (*Client)(nil)

// New returns a Client backed by env's shared platform clients. It implements
// domain.WidgetActionsDeps and performs no I/O until a method is called.
func New(env *platform.Env) *Client {
	clock := platform.Clock(platform.RealClock{})
	if env != nil && env.Clock != nil {
		clock = env.Clock
	}
	return &Client{
		env:   env,
		store: NewMongoStore(env),
		polls: newTwitchPollSource(env),
		rng:   defaultRandom,
		clock: clock,
	}
}

// NewWithRenderer returns a Client with the special-command renderer wired.
func NewWithRenderer(env *platform.Env, renderer SpecialRenderer) *Client {
	client := New(env)
	client.renderer = renderer
	return client
}

// SetSpecialRenderer configures the AST special-command renderer used by poll
// launches. Call it during startup before concurrent passes.
func (c *Client) SetSpecialRenderer(renderer SpecialRenderer) {
	if c == nil {
		return
	}
	c.renderer = renderer
}

func newClientWithDeps(env *platform.Env, store widgetStore, polls pollSource, renderer SpecialRenderer, rng randomSource, clock platform.Clock) *Client {
	if clock == nil {
		clock = platform.RealClock{}
	}
	if rng == nil {
		rng = defaultRandom
	}
	if polls == nil {
		polls = newTwitchPollSource(env)
	}
	return &Client{env: env, store: store, polls: polls, renderer: renderer, rng: rng, clock: clock}
}

func (c *Client) now() time.Time {
	if c != nil && c.clock != nil {
		return c.clock.Now()
	}
	return time.Now()
}

func (c *Client) nowMs() int64 {
	return c.now().UnixMilli()
}

func validateChannelID(id string) error {
	if len(id) < 1 || len(id) > 30 {
		return fail("invalid", "Invalid channel ID")
	}
	for index := 0; index < len(id); index++ {
		if id[index] < '0' || id[index] > '9' {
			return fail("invalid", "Invalid channel ID")
		}
	}
	return nil
}

// HasPremium mirrors hasPremium(id).
func (c *Client) HasPremium(ctx context.Context, id string) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateChannelID(id); err != nil {
		return false, err
	}
	if c == nil || c.store == nil {
		return false, errors.New("widgets: store is not configured")
	}
	return c.store.ExistsPremium(ctx, id)
}

func (c *Client) hasPremium(ctx context.Context, id string) (bool, error) {
	return c.HasPremium(ctx, id)
}

// RequirePremium mirrors requirePremium(id).
func (c *Client) RequirePremium(ctx context.Context, id string) error {
	premium, err := c.HasPremium(ctx, id)
	if err != nil {
		return err
	}
	if !premium {
		return fail("premium_required", "Dead by Daylight widget requires Premium", 403)
	}
	return nil
}

func (c *Client) requirePremium(ctx context.Context, id string) error {
	return c.RequirePremium(ctx, id)
}

func (c *Client) load(ctx context.Context, id string) (*Stored, error) {
	if err := validateChannelID(id); err != nil {
		return nil, err
	}
	if c == nil || c.store == nil {
		return nil, errors.New("widgets: store is not configured")
	}
	stored, err := c.store.Load(ctx, id)
	if err != nil {
		return nil, err
	}
	if stored == nil {
		return nil, errors.New("widgets: channel document unavailable")
	}
	normalizeState(&stored.State)
	if stored.Receipts == nil {
		stored.Receipts = []Receipt{}
	}
	if stored.EventReceipts == nil {
		stored.EventReceipts = []EventReceipt{}
	}
	return stored, nil
}

// ExecuteResult is the idempotent action response.
type ExecuteResult struct {
	Replayed bool `json:"replayed"`
}

func actionAcceptsSettings(action Action) bool {
	switch action {
	case ActionSelect, ActionConfigure, ActionStart, ActionRole, ActionLayout, ActionProgress, ActionEvents:
		return true
	default:
		return false
	}
}

func (c *Client) executeFingerprint(action Action, data map[string]any) (string, error) {
	payload, err := encodeJSONNoEscape(map[string]any{
		"action": string(action),
		"data":   data,
	})
	if err != nil {
		return "", err
	}
	return wire.SHA256Hex(payload), nil
}

// Execute mirrors execute(id, action, body, key, revision): idempotent
// optimistic-control action handling and optional poll launch.
func (c *Client) Execute(ctx context.Context, id string, action Action, body any, key string, revision int) (ExecuteResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return ExecuteResult{}, err
	}
	if err := c.requirePremium(ctx, id); err != nil {
		return ExecuteResult{}, err
	}
	trimmedKey, err := textValue(key, "Idempotency-Key", 128)
	if err != nil {
		return ExecuteResult{}, err
	}
	checkedRevision, err := integerValue(revision, "If-Match", 0, maxSafeInteger)
	if err != nil {
		return ExecuteResult{}, err
	}
	data, err := objectValue(body)
	if err != nil {
		return ExecuteResult{}, err
	}
	fingerprint, err := c.executeFingerprint(action, data)
	if err != nil {
		return ExecuteResult{}, err
	}
	receiptKey := wire.SHA256Hex([]byte(trimmedKey))

	for attempt := 0; attempt < 20; attempt++ {
		if err := ctx.Err(); err != nil {
			return ExecuteResult{}, err
		}
		stored, err := c.load(ctx, id)
		if err != nil {
			return ExecuteResult{}, err
		}
		now := c.nowMs()
		for _, receipt := range stored.Receipts {
			if receipt.Key == receiptKey && now-receipt.At < widgetReceiptWindowMs {
				if receipt.Fingerprint != fingerprint {
					return ExecuteResult{}, fail("idempotency_conflict", "Key already used for a different action", 409)
				}
				return ExecuteResult{Replayed: true}, nil
			}
		}
		if checkedRevision != stored.Revision {
			return ExecuteResult{}, fail("revision_conflict", "Widget changed; refresh before trying again", 409)
		}
		state := &stored.State
		if !actionAcceptsSettings(action) && len(data) > 0 {
			return ExecuteResult{}, fail("invalid", "This action does not accept settings")
		}
		setEventSettings := false
		switch action {
		case ActionEvents:
			settings, err := ParseEventSettings(data, now)
			if err != nil {
				return ExecuteResult{}, err
			}
			stored.EventSettings = &settings
			setEventSettings = true
		case ActionSelect:
			if err := Idle(state); err != nil {
				return ExecuteResult{}, err
			}
			for field := range data {
				if field != "packId" {
					return ExecuteResult{}, fail("invalid", "Unknown field")
				}
			}
			packText, err := textValue(data["packId"], "packId", 120)
			if err != nil {
				return ExecuteResult{}, err
			}
			pack, err := lookupPack(packText)
			if err != nil {
				return ExecuteResult{}, err
			}
			state.PackID = pack.ID
			state.Phase = PhaseIdle
			state.Run = nil
			state.NextAt = nil
		case ActionConfigure:
			if err := Idle(state); err != nil {
				return ExecuteResult{}, err
			}
			merged := configToMap(state.Config)
			for field, value := range data {
				merged[field] = value
			}
			parsed, err := ParseConfig(merged)
			if err != nil {
				return ExecuteResult{}, err
			}
			state.Config = parsed
			for _, role := range []string{string(RoleKiller), string(RoleSurvivor)} {
				if state.Wins[role] > parsed.Targets[role] {
					state.Wins[role] = parsed.Targets[role]
				}
			}
		case ActionRole:
			if err := Idle(state); err != nil {
				return ExecuteResult{}, err
			}
			roleValue, roleOK := data["role"].(string)
			extraField := false
			for field := range data {
				if field != "role" {
					extraField = true
					break
				}
			}
			if extraField || !roleOK || (roleValue != string(RoleKiller) && roleValue != string(RoleSurvivor)) {
				return ExecuteResult{}, fail("invalid", "Choose killer or survivor")
			}
			state.PackID = "dbd-" + roleValue + "-challenge"
			state.Phase = PhaseIdle
			state.Run = nil
			state.NextAt = nil
		case ActionLayout:
			layout, err := parseLayoutValue(data)
			if err != nil {
				return ExecuteResult{}, err
			}
			state.Config.Layout = layout
		case ActionProgress:
			roleValue, roleOK := data["role"].(string)
			deltaValue, deltaOK := data["delta"]
			delta, deltaValid := safeIntegerValue(deltaValue)
			extraField := false
			for field := range data {
				if field != "role" && field != "delta" {
					extraField = true
					break
				}
			}
			if extraField || !roleOK || (roleValue != string(RoleKiller) && roleValue != string(RoleSurvivor)) ||
				!deltaOK || !deltaValid || (delta != -1 && delta != 1) {
				return ExecuteResult{}, fail("invalid", "Invalid progress change")
			}
			wins := state.Wins[roleValue] + int(delta)
			if wins < 0 {
				wins = 0
			}
			if wins > state.Config.Targets[roleValue] {
				wins = state.Config.Targets[roleValue]
			}
			state.Wins[roleValue] = wins
		case ActionStart:
			for field := range data {
				if field != "mode" {
					return ExecuteResult{}, fail("invalid", "Unknown widget operation")
				}
			}
			var operation *Operation
			if rawMode, exists := data["mode"]; exists {
				modeText, ok := rawMode.(string)
				if !ok {
					return ExecuteResult{}, fail("invalid", "Unknown widget operation")
				}
				switch Operation(modeText) {
				case OperationChallenge, OperationCharacters, OperationPerks, OperationPoll:
					op := Operation(modeText)
					operation = &op
				default:
					return ExecuteResult{}, fail("invalid", "Unknown widget operation")
				}
			}
			if err := startWithRand(state, now, operation, c.rng); err != nil {
				return ExecuteResult{}, err
			}
		case ActionShow:
			state.Visible = true
		case ActionHide:
			state.Visible = false
		case ActionReset:
			if Active(state) {
				return ExecuteResult{}, fail("busy", "Wait for the current challenge to finish", 409)
			}
			state.Phase = PhaseIdle
			state.Run = nil
			state.NextAt = nil
		case ActionRetryPoll:
			if state.Phase != PhasePollError || state.Run == nil {
				return ExecuteResult{}, fail("invalid", "No failed poll to retry")
			}
			state.Phase = PhasePollStarting
			state.NextAt = ptrInt64(now + widgetPollStartingHoldMs)
			state.Run.Error = nil
		default:
			return ExecuteResult{}, fail("invalid", "Unknown widget action")
		}
		receipts := make([]Receipt, 0, len(stored.Receipts)+1)
		for _, receipt := range stored.Receipts {
			if now-receipt.At < widgetReceiptWindowMs {
				receipts = append(receipts, receipt)
			}
		}
		receipts = append(receipts, Receipt{Key: receiptKey, Fingerprint: fingerprint, At: now})
		if len(receipts) > widgetReceiptLimit {
			receipts = receipts[len(receipts)-widgetReceiptLimit:]
		}
		saved, err := c.store.SaveExecute(ctx, id, stored.Revision, state, copyInt64Ptr(state.NextAt), receipts, stored.EventSettings, setEventSettings)
		if err != nil {
			return ExecuteResult{}, err
		}
		if saved {
			if (action == ActionStart || action == ActionRetryPoll) && state.Phase == PhasePollStarting {
				if err := c.launchPoll(ctx, id, state, true); err != nil {
					return ExecuteResult{}, err
				}
			}
			return ExecuteResult{Replayed: false}, nil
		}
	}
	return ExecuteResult{}, fail("busy", "Widget is busy; retry with the same key", 409)
}

// Snapshot advances any due transition then returns the public state.
func (c *Client) Snapshot(ctx context.Context, id string) (map[string]any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := c.advance(ctx, id); err != nil {
		return nil, err
	}
	stored, err := c.load(ctx, id)
	if err != nil {
		return nil, err
	}
	public := PublicState(&stored.State)
	public["revision"] = stored.Revision
	public["serverTime"] = c.nowMs()
	return public, nil
}

// WidgetEventSettingsResult is the revisioned event settings response.
type WidgetEventSettingsResult struct {
	Revision int              `json:"revision"`
	Settings DbdEventSettings `json:"settings"`
}

// WidgetEventSettings mirrors widgetEventSettings(id).
func (c *Client) WidgetEventSettings(ctx context.Context, id string) (WidgetEventSettingsResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	stored, err := c.load(ctx, id)
	if err != nil {
		return WidgetEventSettingsResult{}, err
	}
	settings := DefaultEventSettings()
	if stored.EventSettings != nil {
		settings = *stored.EventSettings
	}
	return WidgetEventSettingsResult{Revision: stored.Revision, Settings: settings}, nil
}

// ActiveWidgetEventTargets mirrors activeWidgetEventTargets(id) and satisfies
// the widget-actions-v1 dependency. It never creates documents.
func (c *Client) ActiveWidgetEventTargets(ctx context.Context, id string) ([]domain.WidgetEventTarget, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateChannelID(id); err != nil {
		return nil, err
	}
	if c == nil || c.store == nil {
		return nil, errors.New("widgets: store is not configured")
	}
	settings, err := c.store.ActiveEventSettings(ctx, id)
	if err != nil {
		return nil, err
	}
	if settings == nil {
		return []domain.WidgetEventTarget{}, nil
	}
	return []domain.WidgetEventTarget{{
		ID:              id,
		Enabled:         settings.Enabled,
		Active:          settings.Active,
		ActiveSince:     copyInt64Ptr(settings.ActiveSince),
		AllowTestEvents: settings.AllowTestEvents,
	}}, nil
}

// ApplyWidgetEvent mirrors service.applyWidgetEvent(id, event) and satisfies
// domain.WidgetActionsDeps. It rechecks activation, eligibility, premium and
// receipts at the atomic state write.
func (c *Client) ApplyWidgetEvent(ctx context.Context, target domain.WidgetEventTarget, event domain.Envelope) error {
	if ctx == nil {
		ctx = context.Background()
	}
	return c.applyWidgetEvent(ctx, target.ID, event)
}

func (c *Client) applyWidgetEvent(ctx context.Context, id string, event domain.Envelope) error {
	if event.ChannelID != id {
		return nil
	}
	for attempt := 0; attempt < 20; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		stored, err := c.store.LoadActiveEvent(ctx, id)
		if err != nil {
			return err
		}
		if stored == nil || stored.EventSettings == nil {
			return nil
		}
		nowTime := c.now()
		target := domain.WidgetEventTarget{
			ID:              id,
			Enabled:         stored.EventSettings.Enabled,
			Active:          stored.EventSettings.Active,
			ActiveSince:     copyInt64Ptr(stored.EventSettings.ActiveSince),
			AllowTestEvents: stored.EventSettings.AllowTestEvents,
		}
		if !domain.WidgetEventEligible(target, event, nowTime) {
			return nil
		}
		premium, err := c.hasPremium(ctx, id)
		if err != nil {
			return err
		}
		if !premium {
			return nil
		}
		for _, receipt := range stored.EventReceipts {
			if receipt.Key == event.EventKey {
				return nil
			}
		}
		matched, err := applyDbdEventRulesWithRand(&stored.State, stored.EventSettings.Rules, event, c.rng)
		if err != nil {
			return err
		}
		if !matched {
			return nil
		}
		nowMs := nowTime.UnixMilli()
		receipts := make([]EventReceipt, 0, len(stored.EventReceipts)+1)
		for _, receipt := range stored.EventReceipts {
			if nowMs-receipt.At < widgetEventRetentionMs {
				receipts = append(receipts, receipt)
			}
		}
		receipts = append(receipts, EventReceipt{Key: event.EventKey, At: nowMs})
		saved, err := c.store.SaveEvent(ctx, id, stored.Revision, &stored.State, receipts)
		if err != nil {
			return err
		}
		if saved {
			return nil
		}
	}
	return errors.New("Widget event state is busy; retry delivery")
}

// SettleResult is the outcome of one bounded due-channel pass.
type SettleResult struct {
	Events int
	More   bool
}

func findAllChoices(choices []PollChoice, choiceID string) (int, int) {
	for _, choice := range choices {
		if choice.ID == choiceID {
			return choice.Votes, choice.ChannelPointsVotes
		}
	}
	return 0, 0
}

func choicePresent(choices []PollChoice, choiceID string) bool {
	for _, choice := range choices {
		if choice.ID == choiceID {
			return true
		}
	}
	return false
}

func derefString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func (c *Client) advance(ctx context.Context, id string) error {
	for attempt := 0; attempt < 10; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		stored, err := c.load(ctx, id)
		if err != nil {
			return err
		}
		state := &stored.State
		now := c.nowMs()
		if state.NextAt == nil || *state.NextAt > now {
			return nil
		}
		premium, err := c.hasPremium(ctx, id)
		if err != nil {
			return err
		}
		if !premium {
			return c.store.UpdateDueAt(ctx, id, stored.Revision, now+widgetPremiumDeferMs)
		}
		if state.Phase == PhasePollStarting {
			return c.launchPoll(ctx, id, state, false)
		}
		launch := false
		if state.Phase == PhasePolling {
			if state.Run == nil {
				return fail("invalid", "No active widget run")
			}
			result, err := c.polls.GetPoll(ctx, id, state.Run.PollID)
			if err != nil {
				return err
			}
			if result.Error || result.Data == nil {
				state.Run.Error = ptrString("Poll results temporarily unavailable")
				state.NextAt = ptrInt64(now + widgetPollRetryMs)
			} else if result.Data.Status == "COMPLETED" || result.Data.Status == "ARCHIVED" {
				votes := make([]int, len(state.Run.ChoiceIDs))
				channelPoints := make([]int, len(state.Run.ChoiceIDs))
				unexpected := result.Data.ID != derefString(state.Run.PollID)
				for index, choiceID := range state.Run.ChoiceIDs {
					if !choicePresent(result.Data.Choices, choiceID) {
						unexpected = true
					}
					choiceVotes, choicePoints := findAllChoices(result.Data.Choices, choiceID)
					votes[index] = choiceVotes
					channelPoints[index] = choicePoints
				}
				if unexpected {
					state.Phase = PhasePollError
					state.Run.Error = ptrString("Unexpected Twitch poll result. No card was revealed.")
					state.NextAt = nil
				} else {
					state.Run.ChannelPointsVotes = channelPoints
					revealWithRand(state, votes, now, c.rng)
				}
			} else if result.Data.Status == "TERMINATED" {
				state.Phase = PhasePollError
				state.Run.Error = ptrString("The Twitch poll was canceled. No card was revealed.")
				state.NextAt = nil
			} else {
				votes := make([]int, len(state.Run.ChoiceIDs))
				channelPoints := make([]int, len(state.Run.ChoiceIDs))
				for index, choiceID := range state.Run.ChoiceIDs {
					choiceVotes, choicePoints := findAllChoices(result.Data.Choices, choiceID)
					votes[index] = choiceVotes
					channelPoints[index] = choicePoints
				}
				state.Run.Votes = votes
				state.Run.ChannelPointsVotes = channelPoints
				state.Run.Error = nil
				state.NextAt = ptrInt64(now + widgetPollActiveRetryMs)
			}
		} else {
			changed, err := settleWithRand(state, now, c.rng)
			if err != nil {
				return err
			}
			if !changed {
				return nil
			}
			launch = state.Phase == PhasePollStarting
		}
		saved, err := c.store.SaveState(ctx, id, stored.Revision, state, copyInt64Ptr(state.NextAt))
		if err != nil {
			return err
		}
		if saved {
			if launch {
				return c.launchPoll(ctx, id, state, true)
			}
			return nil
		}
	}
	return nil
}

// Advance runs one due-transition attempt for a channel (baseline advance).
func (c *Client) Advance(ctx context.Context, id string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	return c.advance(ctx, id)
}

var errLaunchSkipped = errors.New("widgets: launch skipped")

func (c *Client) launchPollAttempt(ctx context.Context, id string, state *State, create bool) error {
	run := state.Run
	if run == nil {
		return fail("invalid", "No active widget run")
	}
	premium, err := c.hasPremium(ctx, id)
	if err != nil {
		return err
	}
	if !premium {
		return errLaunchSkipped
	}
	poll, err := c.polls.GetPoll(ctx, id, nil)
	if err != nil {
		return err
	}
	if (poll.Data == nil || poll.Data.Title != run.PollTitle || poll.Data.Status == "TERMINATED") && create {
		label := "Card"
		if state.Config.Language == "es" {
			label = "Carta"
		}
		optionsList := make([]string, 0, widgetPollSegments)
		for index := 1; index <= widgetPollSegments; index++ {
			optionsList = append(optionsList, label+" "+strconv.Itoa(index))
		}
		options := strings.Join(optionsList, "/")
		points := PollPointsPerVote(state)
		composed := run.PollTitle + ";" + options + ";" + strconv.Itoa(state.Config.PollSeconds) + ";" + strconv.Itoa(points)
		encoded, err := wire.MarshalJSON(composed)
		if err != nil {
			return err
		}
		source := "$(start.poll " + string(encoded) + ")"
		if c.renderer == nil {
			return errors.New("widgets: AST renderer is not configured")
		}
		rendered, err := c.renderer.RenderSpecial(ctx, source, SpecialContext{
			ChannelID:        id,
			ScopeType:        "widgets",
			ScopeName:        state.PackID,
			UserPlan:         "pro",
			UserLevel:        10,
			LiteralArguments: true,
		})
		if err != nil {
			return err
		}
		if wire.TrimSpace(rendered) != "" {
			return errors.New(doc.LimitRunes(rendered, 300))
		}
		poll, err = c.polls.GetPoll(ctx, id, nil)
		if err != nil {
			return err
		}
	}
	if poll.Error || poll.Data == nil || poll.Data.Title != run.PollTitle ||
		poll.Data.Status == "TERMINATED" || len(poll.Data.Choices) != widgetPollSegments {
		return errors.New("Could not confirm the widget poll. Check Twitch before retrying.")
	}
	now := c.nowMs()
	choiceIDs := make([]string, 0, len(poll.Data.Choices))
	for _, choice := range poll.Data.Choices {
		choiceIDs = append(choiceIDs, choice.ID)
	}
	endsAt := now + int64(state.Config.PollSeconds)*1000
	return c.store.SavePoll(ctx, id, run.ID, map[string]any{
		"state.phase":          "polling",
		"state.run.pollId":     poll.Data.ID,
		"state.run.choiceIds":  choiceIDs,
		"state.run.pollEndsAt": endsAt,
		"state.run.error":      nil,
		"state.nextAt":         now,
		"dueAt":                now,
	})
}

func (c *Client) launchPoll(ctx context.Context, id string, state *State, create bool) error {
	run := state.Run
	if run == nil {
		return fail("invalid", "No active widget run")
	}
	err := c.launchPollAttempt(ctx, id, state, create)
	if err == nil || errors.Is(err, errLaunchSkipped) {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	message := err.Error()
	if message == "" {
		message = "Poll failed"
	}
	patch := map[string]any{
		"state.phase":     "poll-error",
		"state.run.error": message,
		"state.nextAt":    nil,
		"dueAt":           nil,
	}
	return c.store.SavePoll(ctx, id, run.ID, patch)
}

// SettleDue mirrors settleDue(): process at most ten indexed due channels in
// dueAt order and report whether more due work remains ready.
func (c *Client) SettleDue(ctx context.Context) (SettleResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return SettleResult{}, err
	}
	if c == nil || c.store == nil {
		return SettleResult{}, errors.New("widgets: store is not configured")
	}
	rows, err := c.store.ListDue(ctx, c.nowMs(), 10)
	if err != nil {
		return SettleResult{}, err
	}
	for index, id := range rows {
		if err := ctx.Err(); err != nil {
			return SettleResult{Events: index}, err
		}
		if err := c.advance(ctx, id); err != nil {
			return SettleResult{Events: index}, err
		}
	}
	result := SettleResult{Events: len(rows)}
	if len(rows) > 0 {
		exists, err := c.store.DueExists(ctx, c.nowMs())
		if err != nil {
			return result, err
		}
		result.More = exists
	}
	return result, nil
}

// PublishSignal publishes one widget signal through env's cache/pubsub.
func (c *Client) PublishSignal(ctx context.Context, channel string, signal Signal, actionKey string) string {
	var env *platform.Env
	if c != nil {
		env = c.env
	}
	return publishSignalWithEnv(ctx, env, channel, signal, actionKey)
}

// CountSkippedSignal counts one skipped widget signal for diagnostics.
func (c *Client) CountSkippedSignal(ctx context.Context, channel string) {
	var env *platform.Env
	if c != nil {
		env = c.env
	}
	countSkippedSignalWithEnv(ctx, env, channel)
}

// AdmitSignal reports whether a channel may publish another signal right now.
func (c *Client) AdmitSignal(ctx context.Context, channel string) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ops := &signalRedisOps{env: c.env}
	count, err := ops.CountWithExpiry(ctx, SIGNAL_RATE_KEY_PREFIX+channel, SIGNAL_WINDOW_SECONDS)
	if err != nil {
		return false, err
	}
	if count <= SIGNAL_PER_CHANNEL {
		return true, nil
	}
	_, _ = ops.CountWithExpiry(ctx, SIGNAL_SKIP_KEY_PREFIX+channel, SIGNAL_SKIPPED_SECONDS)
	return false, nil
}
