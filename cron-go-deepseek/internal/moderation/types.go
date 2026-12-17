package moderation

import "time"

const (
	SemanticModel          = "respan/span-01-lite"
	SemanticPricingVersion = "span-lite-jev-equivalent-v1"
	SemanticUSDPerMillion  = 0.042
	AllowThreshold         = 0.1
	DecisionPolicyVersion  = "contextual-v2"
	SemanticDeadlineMS     = 4000

	ModerationRetentionDays = 180
	ModerationVisibleDays   = 30
	ModerationRetention     = ModerationRetentionDays * 86400000

	SpamRuleID            = "builtin-spam-protection"
	SpamClassifierModel   = "openai/gpt-6-luna-decisions"
	SpamChannelPerMinute  = 30
	SpamGlobalPerMinute   = 300
	MaxIncludedSpamReview = 3
	SpamOwnContextWindow  = 24 * 3600000
	DefaultSpamThreshold  = 85.0
	SpamMinOverallScore   = 0.3

	VariationVersion    = "spelling-variants-v1"
	VariationModel      = "meta/muse-spark-1.3-contributor"
	VariationSymbolVer  = "symbol-families-v1"
	MaxVariationSource  = 16000
	MaxVariationEntries = 200

	PermitMinSeconds     = 1
	PermitMaxSeconds     = 600
	PermitDefaultSeconds = 60
)

// SpamCategory is one selectable classifier behavior.
type SpamCategory string

const (
	SpamCategorySpam          SpamCategory = "spam"
	SpamCategoryAds           SpamCategory = "ads"
	SpamCategorySelfPromotion SpamCategory = "self_promotion"
	SpamCategoryProfanity     SpamCategory = "profanity"
	SpamCategoryInsults       SpamCategory = "insults"
)

// SpamCategories is the canonical category order.
var SpamCategories = []SpamCategory{
	SpamCategorySpam,
	SpamCategoryAds,
	SpamCategorySelfPromotion,
	SpamCategoryProfanity,
	SpamCategoryInsults,
}

// DefaultSpamCategories are selected for new protection settings.
var DefaultSpamCategories = []SpamCategory{
	SpamCategorySpam,
	SpamCategoryAds,
	SpamCategorySelfPromotion,
}

// SpamTag is an exempt role tag name.
type SpamTag string

const (
	SpamTagVIP     SpamTag = "vip"
	SpamTagMod     SpamTag = "mod"
	SpamTagSub     SpamTag = "sub"
	SpamTagFounder SpamTag = "founder"
	SpamTagEditor  SpamTag = "editor"
	SpamTagAdmin   SpamTag = "admin"
)

// SpamTags is the canonical tag order.
var SpamTags = []SpamTag{
	SpamTagVIP,
	SpamTagMod,
	SpamTagSub,
	SpamTagFounder,
	SpamTagEditor,
	SpamTagAdmin,
}

// DefaultSpamExemptTags are exempt for new protection settings.
var DefaultSpamExemptTags = []SpamTag{
	SpamTagMod,
	SpamTagEditor,
	SpamTagAdmin,
}

// SpamProtection mirrors the stored settings section. Nil slices mean the
// field was absent and receive defaults; a non-nil empty slice is explicit.
type SpamProtection struct {
	Enabled           bool           `json:"enabled" bson:"enabled"`
	ReviewAllMessages bool           `json:"reviewAllMessages" bson:"reviewAllMessages"`
	Categories        []SpamCategory `json:"categories,omitempty" bson:"categories,omitempty"`
	ThresholdPercent  *float64       `json:"thresholdPercent,omitempty" bson:"thresholdPercent,omitempty"`
	ExemptTags        []SpamTag      `json:"exemptTags,omitempty" bson:"exemptTags,omitempty"`
}

// ResolvedSpamProtection has every default applied.
type ResolvedSpamProtection struct {
	Enabled           bool
	ReviewAllMessages bool
	Categories        []SpamCategory
	ThresholdPercent  float64
	ExemptTags        []SpamTag
}

// ModerationPattern is one stored user regex pattern.
type ModerationPattern struct {
	ID         string `json:"id" bson:"id"`
	Source     string `json:"source" bson:"source"`
	Boundary   string `json:"boundary" bson:"boundary"`
	IgnoreCase bool   `json:"ignoreCase" bson:"ignoreCase"`
}

// ModerationMatch records one matched matcher span. Start and End are byte
// offsets in the UTF-8 message text.
type ModerationMatch struct {
	MatcherID string `json:"matcherID" bson:"matcherID"`
	Text      string `json:"text" bson:"text"`
	Start     int    `json:"start" bson:"start"`
	End       int    `json:"end" bson:"end"`
}

// SemanticExample is one policy example sent to the model.
type SemanticExample struct {
	Message string `json:"message" bson:"message"`
	Label   string `json:"label" bson:"label"`
}

// SemanticPolicy mirrors the stored contextual review policy. A non-nil
// Categories slice (including empty) means the spam classifier branch applies.
type SemanticPolicy struct {
	Categories            *[]SpamCategory   `json:"categories,omitempty" bson:"categories,omitempty"`
	BroadcasterInvitation bool              `json:"broadcasterInvitation,omitempty" bson:"broadcasterInvitation,omitempty"`
	BroadcasterLogin      string            `json:"broadcasterLogin,omitempty" bson:"broadcasterLogin,omitempty"`
	Enabled               bool              `json:"enabled" bson:"enabled"`
	ThresholdPercent      *float64          `json:"thresholdPercent,omitempty" bson:"thresholdPercent,omitempty"`
	Policy                string            `json:"policy" bson:"policy"`
	Examples              []SemanticExample `json:"examples" bson:"examples"`
	OnUncertain           string            `json:"onUncertain" bson:"onUncertain"`
}

// EmptySemanticPolicy returns disabled defaults.
func EmptySemanticPolicy() SemanticPolicy {
	threshold := DefaultSpamThreshold
	return SemanticPolicy{
		Enabled:          false,
		ThresholdPercent: &threshold,
		Policy:           "",
		Examples:         []SemanticExample{},
		OnUncertain:      "allow_and_log",
	}
}

// VariationMode is off, common or broad.
type VariationMode string

const (
	VariationOff    VariationMode = "off"
	VariationCommon VariationMode = "common"
	VariationBroad  VariationMode = "broad"
)

// GeneratedVariation is one stored generated term pattern.
type GeneratedVariation struct {
	Term          string            `json:"term" bson:"term"`
	Spellings     []string          `json:"spellings" bson:"spellings"`
	Pattern       ModerationPattern `json:"pattern" bson:"pattern"`
	Version       string            `json:"version" bson:"version"`
	AllowSpaces   bool              `json:"allowSpaces,omitempty" bson:"allowSpaces,omitempty"`
	SymbolVersion string            `json:"symbolVersion,omitempty" bson:"symbolVersion,omitempty"`
}

// VariationOverride replaces one generated regex source.
type VariationOverride struct {
	Term   string `json:"term" bson:"term"`
	Source string `json:"source" bson:"source"`
}

// ModerationVariations mirrors stored variation settings.
type ModerationVariations struct {
	Mode        VariationMode        `json:"mode" bson:"mode"`
	Entries     []GeneratedVariation `json:"entries" bson:"entries"`
	Overrides   []VariationOverride  `json:"overrides,omitempty" bson:"overrides,omitempty"`
	AllowSpaces *bool                `json:"allowSpaces,omitempty" bson:"allowSpaces,omitempty"`
}

// AllowSpacesEnabled resolves the optional flag.
func (v *ModerationVariations) AllowSpacesEnabled() bool {
	return v != nil && v.AllowSpaces != nil && *v.AllowSpaces
}

// BoolPtr returns a pointer to value.
func BoolPtr(value bool) *bool { return &value }

// FloatPtr returns a pointer to value.
func FloatPtr(value float64) *float64 { return &value }

// SpamCategoriesPtr returns a pointer to a category list.
func SpamCategoriesPtr(values ...SpamCategory) *[]SpamCategory {
	list := append([]SpamCategory{}, values...)
	return &list
}

// OffenseStep is one offense ladder action.
type OffenseStep struct {
	Action         string `json:"action" bson:"action"`
	TimeoutSeconds int64  `json:"timeoutSeconds" bson:"timeoutSeconds"`
}

// ModerationRule mirrors the stored rule document fields used by the workers.
type ModerationRule struct {
	ID                string                `json:"id" bson:"id"`
	Type              string                `json:"type" bson:"type"`
	Enabled           bool                  `json:"enabled" bson:"enabled"`
	FirstOffense      OffenseStep           `json:"firstOffense" bson:"firstOffense"`
	SecondOffense     OffenseStep           `json:"secondOffense" bson:"secondOffense"`
	ThirdOffense      OffenseStep           `json:"thirdOffense" bson:"thirdOffense"`
	Reason            string                `json:"reason" bson:"reason"`
	ExemptUserLevel   int64                 `json:"exemptUserLevel" bson:"exemptUserLevel"`
	ExemptExpression  any                   `json:"exemptExpression,omitempty" bson:"exemptExpression,omitempty"`
	CapsThresholdMode string                `json:"capsThresholdMode" bson:"capsThresholdMode"`
	MinCapsCount      int64                 `json:"minCapsCount" bson:"minCapsCount"`
	MaxCapsPercentage int64                 `json:"maxCapsPercentage" bson:"maxCapsPercentage"`
	MinMessageLength  int64                 `json:"minMessageLength" bson:"minMessageLength"`
	AllowlistDomains  []string              `json:"allowlistDomains" bson:"allowlistDomains"`
	MaxEmoteCount     int64                 `json:"maxEmoteCount" bson:"maxEmoteCount"`
	Terms             []string              `json:"terms" bson:"terms"`
	Patterns          []ModerationPattern   `json:"patterns,omitempty" bson:"patterns,omitempty"`
	Semantic          *SemanticPolicy       `json:"semantic,omitempty" bson:"semantic,omitempty"`
	Variations        *ModerationVariations `json:"variations,omitempty" bson:"variations,omitempty"`
}

// ChannelModerationSettings is the stored settings view.
type ChannelModerationSettings struct {
	ChannelID            string           `json:"channelID" bson:"channelID"`
	Channel              string           `json:"channel" bson:"channel"`
	Enabled              bool             `json:"enabled" bson:"enabled"`
	SpamProtection       *SpamProtection  `json:"spamProtection,omitempty" bson:"spamProtection,omitempty"`
	OffenseWindowSeconds int64            `json:"offenseWindowSeconds" bson:"offenseWindowSeconds"`
	Rules                []ModerationRule `json:"rules" bson:"rules"`
	SettingsVersion      int64            `json:"settingsVersion" bson:"settingsVersion"`
	CreatedAt            time.Time        `json:"createdAt" bson:"createdAt"`
	UpdatedAt            time.Time        `json:"updatedAt" bson:"updatedAt"`
}

// ModerationContextMessage is one preceding chat message.
type ModerationContextMessage struct {
	MessageID     string `json:"messageID" bson:"messageID"`
	Username      string `json:"username" bson:"username"`
	Message       string `json:"message" bson:"message"`
	Timestamp     int64  `json:"timestamp" bson:"timestamp"`
	IsBroadcaster *bool  `json:"isBroadcaster,omitempty" bson:"isBroadcaster,omitempty"`
}

// IsBroadcasterMessage reports an explicit broadcaster context flag.
func (m ModerationContextMessage) IsBroadcasterMessage() bool {
	return m.IsBroadcaster != nil && *m.IsBroadcaster
}

// Charge is the decision billing snapshot.
type Charge struct {
	Status             string   `json:"status" bson:"status"`
	Credits            int64    `json:"credits" bson:"credits"`
	BillableCostUSD    *float64 `json:"billableCostUSD,omitempty" bson:"billableCostUSD,omitempty"`
	PricingVersion     string   `json:"pricingVersion,omitempty" bson:"pricingVersion,omitempty"`
	USDPerMillionInput *float64 `json:"usdPerMillionInputTokens,omitempty" bson:"usdPerMillionInputTokens,omitempty"`
	ExternalID         string   `json:"externalID" bson:"externalID"`
	CustomerID         string   `json:"customerID" bson:"customerID"`
}

// Consequence is the downstream moderation outcome snapshot.
type Consequence struct {
	Status        string  `json:"status" bson:"status"`
	Action        string  `json:"action,omitempty" bson:"action,omitempty"`
	OffenseNumber *int64  `json:"offenseNumber,omitempty" bson:"offenseNumber,omitempty"`
	Success       *bool   `json:"success,omitempty" bson:"success,omitempty"`
	ErrorMessage  *string `json:"errorMessage,omitempty" bson:"errorMessage,omitempty"`
}

// ModerationDecision is the stored decision document used by the worker.
type ModerationDecision struct {
	ID                    string                     `json:"_id" bson:"_id"`
	ChannelID             string                     `json:"channelID" bson:"channelID"`
	UserID                string                     `json:"userID" bson:"userID"`
	Username              string                     `json:"username" bson:"username"`
	UserLogin             string                     `json:"userLogin,omitempty" bson:"userLogin,omitempty"`
	UserLoginPresent      bool                       `json:"-" bson:"-"`
	MessageID             string                     `json:"messageID" bson:"messageID"`
	MessageText           string                     `json:"messageText" bson:"messageText"`
	RuleID                string                     `json:"ruleID" bson:"ruleID"`
	Rule                  ModerationRule             `json:"rule" bson:"rule"`
	SettingsVersion       int64                      `json:"settingsVersion" bson:"settingsVersion"`
	Matches               []ModerationMatch          `json:"matches" bson:"matches"`
	Context               []ModerationContextMessage `json:"context" bson:"context"`
	MessageOrdinal        *int64                     `json:"messageOrdinal,omitempty" bson:"messageOrdinal,omitempty"`
	Mode                  string                     `json:"mode" bson:"mode"`
	ReviewSource          string                     `json:"reviewSource" bson:"reviewSource"`
	State                 string                     `json:"state" bson:"state"`
	Verdict               string                     `json:"verdict" bson:"verdict"`
	Status                string                     `json:"status" bson:"status"`
	Model                 string                     `json:"model" bson:"model"`
	Provider              string                     `json:"provider" bson:"provider"`
	DecisionPolicyVersion string                     `json:"decisionPolicyVersion" bson:"decisionPolicyVersion"`
	Scores                map[string]any             `json:"scores" bson:"scores"`
	ProviderRequestID     string                     `json:"providerRequestID" bson:"providerRequestID"`
	InputTokens           int64                      `json:"inputTokens" bson:"inputTokens"`
	Cost                  float64                    `json:"cost" bson:"cost"`
	LatencyMS             int64                      `json:"latencyMs" bson:"latencyMs"`
	Charge                Charge                     `json:"charge" bson:"charge"`
	Consequence           Consequence                `json:"consequence" bson:"consequence"`
	Deadline              time.Time                  `json:"deadline" bson:"deadline"`
	CreatedAt             time.Time                  `json:"createdAt" bson:"createdAt"`
	ExpiresAt             time.Time                  `json:"expiresAt" bson:"expiresAt"`
}

// OwnerAccount is one embedded user account projection.
type OwnerAccount struct {
	Type string
	ID   string
	Name string
}

// Owner is the owner projection loaded for a channel.
type Owner struct {
	PlanTier          string
	PolarSHCustomerID string
	Accounts          []OwnerAccount
}

// BroadcasterName mirrors owner?.accounts?.find(... )?.name || ”.
func (o *Owner) BroadcasterName(channelID string) string {
	if o == nil {
		return ""
	}
	for _, account := range o.Accounts {
		if account.Type == "twitch" && account.ID == channelID {
			return account.Name
		}
	}
	return ""
}

// VariationJob is the stored asynchronous variation generation job.
type VariationJob struct {
	ID             string               `json:"_id" bson:"_id"`
	ChannelID      string               `json:"channelID" bson:"channelID"`
	Terms          []string             `json:"terms" bson:"terms"`
	State          string               `json:"state" bson:"state"`
	Entries        []GeneratedVariation `json:"entries" bson:"entries"`
	Error          string               `json:"error" bson:"error"`
	Attempts       int64                `json:"attempts" bson:"attempts"`
	CreatedAt      time.Time            `json:"createdAt" bson:"createdAt"`
	Deadline       time.Time            `json:"deadline" bson:"deadline"`
	ExpiresAt      time.Time            `json:"expiresAt" bson:"expiresAt"`
	Model          string               `json:"model" bson:"model"`
	Version        string               `json:"version" bson:"version"`
	ProviderUsage  []any                `json:"providerUsage" bson:"providerUsage"`
	CreditsCharged int64                `json:"creditsCharged" bson:"creditsCharged"`
}

// VariationJobView is the public variation job representation.
type VariationJobView struct {
	ID      string               `json:"id"`
	State   string               `json:"state"`
	Entries []GeneratedVariation `json:"entries"`
	Error   string               `json:"error"`
}

// ViewVariationJob applies the reserved-to-pending and completed-entry rules.
func ViewVariationJob(job *VariationJob) VariationJobView {
	if job == nil {
		return VariationJobView{Entries: []GeneratedVariation{}}
	}
	state := job.State
	if state == "reserved" {
		state = "pending"
	}
	entries := []GeneratedVariation{}
	if job.State == "completed" && job.Entries != nil {
		entries = append(entries, job.Entries...)
	}
	return VariationJobView{ID: job.ID, State: state, Entries: entries, Error: job.Error}
}

// VariationError carries an HTTP status for variation helpers.
type VariationError struct {
	Status  int
	Message string
}

func (e *VariationError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

// SemanticResult is the parsed provider decision or fail-open fallback.
type SemanticResult struct {
	Verdict           string         `json:"verdict"`
	Status            string         `json:"status"`
	Scores            map[string]any `json:"scores"`
	Model             string         `json:"model"`
	Provider          string         `json:"provider"`
	ProviderRequestID string         `json:"providerRequestID"`
	InputTokens       int64          `json:"inputTokens"`
	Cost              float64        `json:"cost"`
}

// SemanticPriceResult is the per-token price and credit calculation.
type SemanticPriceResult struct {
	BillableCostUSD          float64
	Credits                  int64
	PricingVersion           string
	USDPerMillionInputTokens float64
}

// GeneratedVariationsResult is the provider response used for one chunk.
type GeneratedVariationsResult struct {
	Entries []GeneratedVariation
	Model   string
	Usage   map[string]any
}

// AICredits is the cached AI credit snapshot for a channel.
type AICredits struct {
	Version       int     `json:"version"`
	Used          float64 `json:"used"`
	HasCreditPack bool    `json:"hasCreditPack,omitempty"`
	Limit         float64 `json:"limit"`
	Balance       float64 `json:"balance"`
	MeterID       string  `json:"meterId"`
	UpdatedAt     string  `json:"updatedAt"`
	Available     bool    `json:"available"`
	Status        string  `json:"status"`
}

// PlanRecord is the user plan projection read behind a plan fence.
type PlanRecord struct {
	PlanTier          string
	PolarSHCustomerID string
	PolarPlanEventAt  time.Time
	PolarPlanEventKey string
}
