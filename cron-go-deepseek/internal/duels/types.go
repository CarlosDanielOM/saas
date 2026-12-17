// Package duels holds the shared duel completion logic ported from
// dimabot/src/duel/completion.ts with the model and settings helpers it
// reaches from duel/model.ts and duel/stats.ts.
package duels

const (
	// DuelWidgetsCollection stores one duel state document per channel.
	DuelWidgetsCollection = "duel_widgets"
	// ModeratorRestoresCollection stores pending moderator restorations.
	ModeratorRestoresCollection = "duel_moderator_restores"
	// DuelResultsCollection stores one finished tracked fight per run ID.
	DuelResultsCollection = "duel_results"

	// TwitchBotAccountID is the bot account's Twitch user ID. Every moderation
	// action is performed by the bot token paired with this moderator ID.
	TwitchBotAccountID = "698614112"

	// DueBatchLimit and RestoreBatchLimit match the baseline .limit(10).
	DueBatchLimit     = 10
	RestoreBatchLimit = 10
	// ChannelLeaseMs is the 30 s compare-and-set lease on duel_widgets.
	ChannelLeaseMs = 30000
	// RestoreRetryMs is the 30 s retry delay after a restore failure.
	RestoreRetryMs = 30000
	// RestoreBeforeTimeoutMs is added to the timeout before restoration.
	RestoreBeforeTimeoutMs = 30000
	// RestoreAfterTimeoutMs is added after a successful timeout.
	RestoreAfterTimeoutMs = 10000
	// ProviderTimeoutMs bounds remove-moderator and ban provider calls.
	ProviderTimeoutMs = 10000
	// MaxReportedErrorRunes caps stored announcement/timeout errors.
	MaxReportedErrorRunes = 300
	// MaxHpDefault is the baseline MAX_HP used by remainingHp when maxHp is missing.
	MaxHpDefault = 100
	// MaxTimeoutSeconds is the maximum timeout duration accepted by settings.
	MaxTimeoutSeconds = 1209600
	// WinnerHoldMs is the overlay winner hold duration.
	WinnerHoldMs = 6000
)

// DuelRules mirrors DuelRules in duel/model.ts. Values are stored as numbers.
type DuelRules struct {
	Hp               int64
	Damage           int64
	ExtraTurnChance  int64
	HeavyChance      int64
	SpecialChance    int64
	CritChance       int64
	DefenseChance    int64
	HealChance       int64
	HealCharges      int64
	HealMin          int64
	HealMax          int64
	ComboHealChance  int64
	StreamerBoost    int64
	StreamerUltimate int64
	Ultimate         int64
}

// DefaultRules is the exact DEFAULT_RULES table from duel/model.ts.
func DefaultRules() DuelRules {
	return DuelRules{
		Hp:               100,
		Damage:           100,
		ExtraTurnChance:  15,
		HeavyChance:      24,
		SpecialChance:    8,
		CritChance:       10,
		DefenseChance:    15,
		HealChance:       20,
		HealCharges:      5,
		HealMin:          25,
		HealMax:          40,
		ComboHealChance:  35,
		StreamerBoost:    200,
		StreamerUltimate: 40,
		Ultimate:         2,
	}
}

// DuelSettings mirrors the stored DuelSettings document.
type DuelSettings struct {
	Enabled        bool
	TimeoutEnabled bool
	TimeoutSeconds int64
	Language       string
	Leaderboard    bool
	Rivalries      bool
	Rules          DuelRules
	Quality        string
}

// DefaultSettings mirrors defaultSettings() in duel/model.ts.
func DefaultSettings() DuelSettings {
	return DuelSettings{
		Enabled:        true,
		TimeoutEnabled: false,
		TimeoutSeconds: 60,
		Language:       "en",
		Leaderboard:    true,
		Rivalries:      true,
		Rules:          DefaultRules(),
		Quality:        "low",
	}
}

// DuelChallenge mirrors the challenge subdocument used by completion.
type DuelChallenge struct {
	ID         string
	Challenger string
	Opponent   string
	ExpiresAt  int64
	Enraged    string
	Bot        string
	Victor     string
}

// DuelSide is "left" or "right".
type DuelSide = string

// DuelMove identifies a recorded turn's move.
type DuelTurn struct {
	At        int64
	HitAt     int64
	Attacker  string
	Move      string
	Damage    int64
	Raw       int64
	Crit      bool
	Defended  bool
	Heal      int64
	ComboHeal int64
	Bonus     bool
}

// DuelPhrase is one narration line scheduled from the battle start.
type DuelPhrase struct {
	At   int64
	Text string
}

// DuelRun mirrors the run subdocument fields completion reads.
type DuelRun struct {
	ID                    string
	Challenger            string
	Opponent              string
	Winner                string
	Mode                  string
	Turns                 []DuelTurn
	Enraged               string
	Bot                   string
	Victor                string
	StartedAt             int64
	EndsAt                int64
	TimeoutEnabled        bool
	TimeoutSeconds        int64
	Language              string
	Phrases               []DuelPhrase
	PhraseIndex           int64
	AnnouncementAttempted bool
	TimeoutAttempted      bool
	// CompletedAtPresent/CompletedAtNull preserve the baseline
	// `run.completedAt !== null` test, including a missing field.
	CompletedAtPresent bool
	CompletedAtNull    bool
	CompletedAt        int64
	AnnouncementError  string
	TimeoutError       string
	Tracked            *bool
	MaxHp              *int64
	HealCharges        *int64
	Record             any
}

// IsCompleted mirrors `run.completedAt !== null`: only a present null field
// keeps the run open.
func (r *DuelRun) IsCompleted() bool {
	if r == nil {
		return true
	}
	return !(r.CompletedAtPresent && r.CompletedAtNull)
}

// TrackedResult mirrors `run.tracked ?? run.mode === 'overlay'`.
func (r *DuelRun) TrackedResult() bool {
	if r == nil {
		return false
	}
	if r.Tracked != nil {
		return *r.Tracked
	}
	return r.Mode == "overlay"
}

// DuelDocument is the duel_widgets document shape the worker reads.
type DuelDocument struct {
	ID                 string
	Revision           int64
	Settings           DuelSettings
	Challenge          *DuelChallenge
	Run                *DuelRun
	DueAt              *int64
	LeaseUntil         int64
	StatsRevision      int64
	LanguageConfigured bool
}

// Restore is one duel_moderator_restores document.
type Restore struct {
	ID         string
	Channel    string
	UserID     string
	DueAt      int64
	LeaseUntil int64
}

// User is one Twitch user record returned by the users Helix endpoint.
type User struct {
	ID          string
	Login       string
	DisplayName string
}

// UserResponse mirrors getTwitchUserByLogin/getTwitchUserById.
type UserResponse struct {
	Error   bool
	Message string
	Status  int
	User    *User
}

// Moderator is one entry of the moderation/moderators response.
type Moderator struct {
	UserID    string
	UserLogin string
	UserName  string
}

// ModeratorsResponse mirrors getChannelModerators.
type ModeratorsResponse struct {
	Error   bool
	Message string
	Status  int
	Data    []Moderator
}

// OperationResponse is the provider result shape used by ban,
// removeChannelModerator and addModerator.
type OperationResponse struct {
	Error   bool
	Message string
	Status  int
	Type    string
}

// ChatResponse mirrors the fields of sendTwitchChatMessage used by completion.
type ChatResponse struct {
	Error   bool
	Message string
	Status  int
	Type    string
	Reason  string
}
