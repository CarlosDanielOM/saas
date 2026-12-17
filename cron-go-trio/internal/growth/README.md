# Cron producers

Import `dimacron/internal/growth`. New shares a bounded, best-effort producer per process Env. Calls queue work asynchronously. At worker shutdown call `growth.New(env).Close(ctx)` once to drain. Supply timestamps as time.Time, IDs as strings (ObjectIDs also accepted by Receipt and RecordTimerDelivered). Pass raw source IDs only where indicated. Never include chat text.

```go
func New(env *core.Env) *Client
func (c *Client) Close(ctx context.Context) error
func Receipt(parts ...any) string // empty if invalid
func (c *Client) RecordTimerDelivered(channel string, timerID any, firedAt time.Time)
func (c *Client) RecordStreamEnded(channel, streamID string, startedAt, endedAt time.Time, platform ...string)
func (c *Client) RecordStreamConfirmed(channel, streamID string, capturedAt time.Time)
func (c *Client) RecordStreamObserved(channel, streamID string, at time.Time, receipt string, platform ...string)
func (c *Client) RecordTTSCompleted(channel, speechID, provider, spoken, source string, credits int64)
func (c *Client) RecordOnlineObserved(channel string, event domain.Event)
func (c *Client) RecordModerationApplied(channel, action, reason, initiator, receipt string, occurredAt time.Time)
func (c *Client) RecordChannel(channel string, milestone bson.M, platform ...string)
func (c *Client) RecordAIRequested(channel, requestID string)
func (c *Client) RecordAIAnswered(channel, requestID string, tokens, credits int64)
type AITally struct{ Calls, Tokens, Credits int64 }
func (a *AITally) Add(usage any, charged bool)
func LLMCreditsForCost(usd float64) int64
func TriggerRunSource(event any) string
func (c *Client) RecordTriggerSent(channel, source string)
func (c *Client) RecordCommandCreated(channel string, id any)
func (c *Client) RecordCommandEnabled(channel string, id any)
func (c *Client) RecordTimerActive(channel string, id any)
func CommandKind(command any) string
func SpamProtectionReason(scores any) string
func ModerationRuleReason(rule string) string
func ModerationApplied(action string, seconds float64) string
```

RecordChannel takes TypeScript milestone keys, including type, module, receipt, optional occurredAt (time.Time), streamId, and metric/value or module-specific fields. Default platform is twitch. An omitted or zero optional timestamp means now. Only report confirmed effects. RecordOnlineObserved expects the original validated envelope after successful application.
