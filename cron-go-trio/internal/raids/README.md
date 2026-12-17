# Shared raid APIs

Import dimacron/internal/raids. No dependency on defense. All payloads, states and sessions are bson.M using the exact TypeScript property names. FollowedAt input accepts an RFC3339 string, time.Time or bson.DateTime under "followedAt". Marker and state times are Unix milliseconds. Sessions use BSON dates and string "_id". Absent records return nil, nil.

```go
func FindRaidSession(ctx context.Context, env *core.Env, channelID string, at int64) (bson.M, error) // at in milliseconds
func RecordRaidFollow(ctx context.Context, env *core.Env, follow bson.M) (bson.M, error)
func ApplyRaidSessionMarker(ctx context.Context, env *core.Env, marker bson.M) error
func GetRaidMarker(ctx context.Context, env *core.Env, channelID string) (bson.M, error)
func GetFollowDefenseStatus(ctx context.Context, env *core.Env, channelID string) (bson.M, error)
func ProjectFollowDefenseState(ctx context.Context, env *core.Env, channelID string, mutation bson.M) (Projection, error)
type Projection struct { Changed bool; State bson.M; Token string }
func CancelledThrough(ctx context.Context, env *core.Env, channelID string) (int64, error)
func ActionCancelled(ctx context.Context, env *core.Env, action bson.M) (bool, error)
```

Mutation follows follow_defense_queue.ts (type, state, moderationExpiresAt, token, preserveExpiry). Nil repairs. State and marker JSON numbers decode to float64. ActionCancelled checks only the raid membership/request fence for a raid ban, or occurrence-time session membership for an ordinary ban. Defense owns other checks including the channel cancellation fence.

Raid admission owns enqueueRaidSessionBan internally, including the control upsert, journaled insert, duplicate handling, and SHA-256 JSON identity [channelID, requestID + ":" + userID, "ban"]. Defense consumes follow_defense_actions normally. No callback or import back into defense needed.
