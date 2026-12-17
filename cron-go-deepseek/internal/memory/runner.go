package memory

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

// RunConfig mirrors IRunConfig.
type RunConfig struct {
	Enabled                   bool
	StreamSummariesEnabled    bool
	PostStreamSummaryEnabled  bool
	WeeklyMaintenanceEnabled  bool
	MonthlyMaintenanceEnabled bool
	SummaryMinDurationMinutes float64
	SummaryMinChatMessages    float64
}

// RunConfigFromPersonality extracts learningConfig/streamSummariesEnabled
// defaults exactly as getRunConfig in stream_memory_runner.ts.
func RunConfigFromPersonality(personality map[string]any) RunConfig {
	config := doc.Map(personality, "learningConfig")
	getBool := func(value any, fallback bool) bool {
		if value == nil {
			return fallback
		}
		return JSTruthy(value)
	}
	getNumber := func(value any, fallback float64) float64 {
		if value == nil {
			return fallback
		}
		return JSNumberFromAny(value)
	}
	var streamSummaries any
	if personality != nil {
		streamSummaries = doc.Get(personality, "streamSummariesEnabled")
	}
	return RunConfig{
		Enabled:                   getBool(doc.Get(config, "enabled"), true),
		StreamSummariesEnabled:    getBool(streamSummaries, true),
		PostStreamSummaryEnabled:  getBool(doc.Get(config, "postStreamSummaryEnabled"), true),
		WeeklyMaintenanceEnabled:  getBool(doc.Get(config, "weeklyMaintenanceEnabled"), true),
		MonthlyMaintenanceEnabled: getBool(doc.Get(config, "monthlyMaintenanceEnabled"), true),
		SummaryMinDurationMinutes: getNumber(doc.Get(config, "summaryMinDurationMinutes"), 20),
		SummaryMinChatMessages:    getNumber(doc.Get(config, "summaryMinChatMessages"), 30),
	}
}

// ShouldRunForSource mirrors shouldRunForSource.
func ShouldRunForSource(source string, config RunConfig) bool {
	if source == "stream_offline" {
		return config.StreamSummariesEnabled && config.PostStreamSummaryEnabled
	}
	if !config.Enabled {
		return false
	}
	if source == "weekly_maintenance" {
		return config.WeeklyMaintenanceEnabled
	}
	return config.MonthlyMaintenanceEnabled
}

// SaveSummaryRecordParams mirrors ISaveSummaryRecordParams.
type SaveSummaryRecordParams struct {
	ChannelID       string
	ChannelName     string
	Source          string
	Context         StreamSummaryContext
	Status          string
	Summary         SummaryText
	ProposedActions []MemoryAction
	AppliedActions  []ActionResult
	Totals          ActionTotals
	ErrorMessage    string
}

// WorkflowStore supplies the non-memory-service dependencies of the runner.
type WorkflowStore interface {
	GetRunConfig(ctx context.Context, channelID string) (RunConfig, error)
	GetStreamerAccount(ctx context.Context, channelID string) (*StreamerAccount, error)
	GetLanguage(ctx context.Context, channelID string) (string, error)
	UpsertSummary(ctx context.Context, channelID, sessionID, source string, setFields map[string]any, setOnInsert map[string]any) (string, error)
	FindUserByTwitchAccount(ctx context.Context, channelID string) (map[string]any, error)
}

// WorkflowService executes runStreamMemoryWorkflow over local interfaces.
type WorkflowService struct {
	env                *platform.Env
	store              WorkflowStore
	context            *ContextBuilder
	decider            *Decider
	apply              *ApplyService
	memories           *MemoryService
	maxActions         int
	Stdout             io.Writer
	RecordActionMetric func(ctx context.Context, input StreamMemoryActionMetricInput)
}

// NewWorkflowService wires the runner dependencies.
func NewWorkflowService(env *platform.Env, store WorkflowStore, contextBuilder *ContextBuilder, decider *Decider, apply *ApplyService, memories *MemoryService) *WorkflowService {
	vars := platform.Vars(platform.OSVars{})
	if env != nil && env.Vars != nil {
		vars = env.Vars
	}
	return &WorkflowService{
		env:        env,
		store:      store,
		context:    contextBuilder,
		decider:    decider,
		apply:      apply,
		memories:   memories,
		maxActions: MaxSummaryActions(vars),
		Stdout:     os.Stdout,
	}
}

func (w *WorkflowService) now() time.Time {
	if w != nil && w.env != nil && w.env.Clock != nil {
		return w.env.Clock.Now()
	}
	return time.Now()
}

func (w *WorkflowService) log(ctx context.Context, level, channelID, message string, fields map[string]any, destination string) {
	if w == nil || w.env == nil || w.env.Log == nil {
		return
	}
	optDestination := destination
	if optDestination == "" {
		optDestination = platform.LogDestinationBoth
	}
	if fields == nil {
		fields = map[string]any{}
	}
	fields["worker"] = "stream_memory"
	_ = w.env.Log.Log(ctx, level, "stream_memory", message, fields, platform.LogOptions{
		Destination: optDestination,
		ChannelID:   channelID,
	})
}

func (w *WorkflowService) logChannel(ctx context.Context, level, channelID, message string, fields map[string]any, destination string) {
	if fields == nil {
		fields = map[string]any{}
	}
	if channelID != "" {
		fields["channelID"] = channelID
	}
	w.log(ctx, level, channelID, message, fields, destination)
}

func objectIDOrString(value string) any {
	trimmed := strings.TrimSpace(value)
	if oid, err := bson.ObjectIDFromHex(trimmed); err == nil {
		return oid
	}
	return trimmed
}

func actionProposalDocument(action MemoryAction) map[string]any {
	evidence := action.Evidence
	if evidence == nil {
		evidence = []string{}
	}
	return map[string]any{
		"action":         action.Action,
		"type":           action.Type,
		"targetMemoryId": action.TargetMemoryID,
		"summary":        action.Summary,
		"content":        action.Content,
		"confidence":     action.Confidence,
		"risk":           action.Risk,
		"reason":         action.Reason,
		"evidence":       evidence,
	}
}

func actionResultDocument(result ActionResult) map[string]any {
	return map[string]any{
		"action":         result.Action,
		"targetMemoryId": result.TargetMemoryID,
		"status":         result.Status,
		"reason":         result.Reason,
		"error":          result.Error,
	}
}

func (w *WorkflowService) saveSummaryRecord(ctx context.Context, params SaveSummaryRecordParams) (string, error) {
	now := w.now()
	session := params.Context.Session
	startedAt, _ := parseISOTime(session.StartedAt)
	endedAt, _ := parseISOTime(session.EndedAt)
	highlights := params.Summary.Highlights
	if highlights == nil {
		highlights = []string{}
	}
	proposed := make([]any, 0, len(params.ProposedActions))
	for _, action := range params.ProposedActions {
		proposed = append(proposed, actionProposalDocument(action))
	}
	applied := make([]any, 0, len(params.AppliedActions))
	for _, action := range params.AppliedActions {
		applied = append(applied, actionResultDocument(action))
	}
	sessionObjectID := objectIDOrString(session.ID)
	setFields := map[string]any{
		"channelID":             params.ChannelID,
		"channel":               params.ChannelName,
		"stream_session_id":     sessionObjectID,
		"stream_id":             session.StreamID,
		"started_at":            startedAt,
		"ended_at":              endedAt,
		"duration_minutes":      session.DurationMinutes,
		"average_viewers":       session.AverageViewers,
		"peak_viewers":          session.PeakViewers,
		"follows":               session.Follows,
		"subs":                  session.Subs,
		"bits":                  session.Bits,
		"donations":             session.Donations,
		"headline":              params.Summary.Headline,
		"recap":                 params.Summary.Recap,
		"highlights":            highlights,
		"chat_messages_sampled": int64(len(params.Context.ChatMessages)),
		"snapshot_count":        int64(len(params.Context.Snapshots)),
		"proposed_actions":      proposed,
		"applied_actions":       applied,
		"totals": map[string]any{
			"proposed": params.Totals.Proposed,
			"applied":  params.Totals.Applied,
			"skipped":  params.Totals.Skipped,
			"failed":   params.Totals.Failed,
		},
		"status":        params.Status,
		"source":        params.Source,
		"error_message": NormalizeText(params.ErrorMessage),
		"updated_at":    now,
	}
	setOnInsert := map[string]any{"created_at": now}
	summaryID, err := w.store.UpsertSummary(ctx, params.ChannelID, session.ID, params.Source, setFields, setOnInsert)
	if err != nil {
		return "", err
	}
	return summaryID, nil
}

func (w *WorkflowService) dashboardURL() string {
	url := ""
	if w != nil && w.env != nil && w.env.Vars != nil {
		url = w.env.Vars.Get("DASHBOARD_URL")
	}
	if url == "" {
		return DefaultDashboardURL
	}
	return url
}

func (w *WorkflowService) sendStreamSummaryEmail(ctx context.Context, channelID, channelName string, context *StreamSummaryContext, summary SummaryText, appliedActions []ActionResult, assertActive func() error) error {
	w.logChannel(ctx, platform.LogLevelInfo, channelID, "[STREAM SUMMARY EMAIL] ==========================================", map[string]any{
		"step":        "EMAIL_START",
		"channelName": channelName,
		"timestamp":   ISOString(w.now()),
	}, platform.LogDestinationBoth)
	w.logChannel(ctx, platform.LogLevelInfo, channelID, "[STREAM SUMMARY EMAIL] Step 1: Looking up user in MongoDB", map[string]any{
		"step":  "FIND_USER",
		"query": map[string]any{"accounts.id": channelID, "accounts.type": "twitch"},
	}, platform.LogDestinationBoth)
	user, err := w.store.FindUserByTwitchAccount(ctx, channelID)
	if err != nil {
		return err
	}
	if user != nil {
		w.logChannel(ctx, platform.LogLevelInfo, channelID, "[STREAM SUMMARY EMAIL] User lookup result", map[string]any{
			"step":          "USER_FOUND",
			"found":         true,
			"hasEmail":      JSTruthy(doc.Get(user, "email")),
			"emailValue":    doc.Get(user, "email"),
			"accountsCount": len(doc.Array(user, "accounts")),
		}, platform.LogDestinationBoth)
	} else {
		w.logChannel(ctx, platform.LogLevelWarn, channelID, "[STREAM SUMMARY EMAIL] User lookup result", map[string]any{
			"step":  "USER_FOUND",
			"found": false,
		}, platform.LogDestinationBoth)
	}
	if user == nil {
		w.logChannel(ctx, platform.LogLevelWarn, channelID, "[STREAM SUMMARY EMAIL] User not found in database - cannot send email", map[string]any{
			"step":  "USER_NOT_FOUND",
			"query": map[string]any{"accounts.id": channelID, "accounts.type": "twitch"},
		}, platform.LogDestinationBoth)
		return nil
	}
	var twitchAccount map[string]any
	for _, item := range doc.Array(user, "accounts") {
		account := doc.Map(item)
		if account == nil {
			continue
		}
		if doc.String(account, "type") == "twitch" && doc.String(account, "id") == channelID {
			twitchAccount = account
			break
		}
	}
	w.logChannel(ctx, platform.LogLevelInfo, channelID, "[STREAM SUMMARY EMAIL] Checking Twitch account status", map[string]any{
		"step":               "CHECK_ACCOUNT",
		"twitchAccountFound": twitchAccount != nil,
		"isActive":           doc.Get(twitchAccount, "actived"),
		"hasEmail":           doc.Get(twitchAccount, "email"),
	}, platform.LogDestinationBoth)
	if twitchAccount == nil || !JSTruthy(doc.Get(twitchAccount, "actived")) {
		var details any
		if twitchAccount != nil {
			details = map[string]any{
				"id":       doc.Get(twitchAccount, "id"),
				"type":     doc.Get(twitchAccount, "type"),
				"actived":  doc.Get(twitchAccount, "actived"),
				"hasEmail": JSTruthy(doc.Get(twitchAccount, "email")),
			}
		}
		w.logChannel(ctx, platform.LogLevelWarn, channelID, "[STREAM SUMMARY EMAIL] Twitch account not active - cannot send email", map[string]any{
			"step":               "ACCOUNT_NOT_ACTIVE",
			"twitchAccountFound": twitchAccount != nil,
			"isActive":           doc.Get(twitchAccount, "actived"),
			"accountDetails":     details,
		}, platform.LogDestinationBoth)
		return nil
	}
	emailValue := ""
	emailSource := "twitchAccount.email"
	if userEmail := doc.Get(user, "email"); JSTruthy(userEmail) {
		emailValue = jsStringValue(userEmail)
		emailSource = "user.email"
	} else if accountEmail := doc.Get(twitchAccount, "email"); JSTruthy(accountEmail) {
		emailValue = jsStringValue(accountEmail)
	}
	w.logChannel(ctx, platform.LogLevelInfo, channelID, "[STREAM SUMMARY EMAIL] Email address resolved", map[string]any{
		"step":        "GOT_EMAIL",
		"email":       emailValue,
		"emailSource": emailSource,
	}, platform.LogDestinationBoth)
	if emailValue == "" {
		w.logChannel(ctx, platform.LogLevelWarn, channelID, "[STREAM SUMMARY EMAIL] No email address found - cannot send email", map[string]any{
			"step":               "NO_EMAIL",
			"userEmail":          doc.Get(user, "email"),
			"twitchAccountEmail": doc.Get(twitchAccount, "email"),
		}, platform.LogDestinationBoth)
		return nil
	}
	language := "en"
	if doc.String(user, "language") == "es" {
		language = "es"
	}
	w.logChannel(ctx, platform.LogLevelInfo, channelID, "[STREAM SUMMARY EMAIL] User language preference", map[string]any{
		"step":             "GOT_LANGUAGE",
		"userLanguage":     doc.Get(user, "language"),
		"resolvedLanguage": language,
	}, platform.LogDestinationBoth)
	locale := "en-US"
	if language == "es" {
		locale = "es-ES"
	}
	streamDate := FormatStreamSummaryDate(context.Session.StartedAt, language)
	w.logChannel(ctx, platform.LogLevelInfo, channelID, "[STREAM SUMMARY EMAIL] Stream date formatted", map[string]any{
		"step":       "FORMATTED_DATE",
		"streamDate": streamDate,
		"startedAt":  context.Session.StartedAt,
		"locale":     locale,
	}, platform.LogDestinationBoth)
	recapSnippet := summary.Recap
	if runeLen(recapSnippet) > 300 {
		recapSnippet = TrimJSWhitespace(trimRuneLimit(recapSnippet, 300)) + "..."
	}
	memoryCount := 0
	for _, action := range appliedActions {
		if action.Status == ActionResultApplied && (action.Action == MemoryActionCreate || action.Action == MemoryActionEdit) {
			memoryCount++
		}
	}
	w.logChannel(ctx, platform.LogLevelInfo, channelID, "[STREAM SUMMARY EMAIL] Email content prepared", map[string]any{
		"step":            "CONTENT_READY",
		"headline":        summary.Headline,
		"recapLength":     runeLen(summary.Recap),
		"truncatedRecap":  runeLen(recapSnippet),
		"highlightsCount": len(summary.Highlights),
		"memoryCount":     memoryCount,
	}, platform.LogDestinationBoth)
	dashboardURL := w.dashboardURL()
	fullSummaryLink := dashboardURL + "/" + EncodeURIComponent(channelName) + "/modules/stream-summaries"
	subject := GetStreamSummaryEmailSubject(streamDate, language)
	w.logChannel(ctx, platform.LogLevelInfo, channelID, "[STREAM SUMMARY EMAIL] Step 2: Sending email via Resend", map[string]any{
		"step":         "SEND_EMAIL",
		"to":           emailValue,
		"subject":      subject,
		"dashboardUrl": dashboardURL,
		"summaryLink":  fullSummaryLink,
	}, platform.LogDestinationBoth)
	emailParams := StreamSummaryEmailParams{
		StreamerName:    channelName,
		StreamDate:      streamDate,
		StreamDuration:  context.Session.DurationMinutes,
		Headline:        summary.Headline,
		RecapSnippet:    recapSnippet,
		Highlights:      summary.Highlights,
		AverageViewers:  context.Session.AverageViewers,
		PeakViewers:     context.Session.PeakViewers,
		Follows:         context.Session.Follows,
		Subs:            context.Session.Subs,
		Bits:            context.Session.Bits,
		Donations:       context.Session.Donations,
		MemoryCount:     memoryCount,
		FullSummaryLink: fullSummaryLink,
		DashboardLink:   dashboardURL,
		Language:        language,
	}
	html := RenderStreamSummaryEmail(emailParams)
	text := RenderStreamSummaryEmailText(emailParams)
	if assertActive != nil {
		if err := assertActive(); err != nil {
			w.logChannel(ctx, platform.LogLevelError, channelID, "[STREAM SUMMARY EMAIL] Failed to send email", map[string]any{
				"step":      "EMAIL_ERROR",
				"recipient": emailValue,
				"error":     err.Error(),
			}, platform.LogDestinationBoth)
			return err
		}
	}
	if err := sendStreamSummaryEmail(ctx, w.env, emailValue, subject, html, text); err != nil {
		w.logChannel(ctx, platform.LogLevelError, channelID, "[STREAM SUMMARY EMAIL] Failed to send email", map[string]any{
			"step":      "EMAIL_ERROR",
			"recipient": emailValue,
			"error":     err.Error(),
		}, platform.LogDestinationBoth)
		return err
	}
	w.logChannel(ctx, platform.LogLevelInfo, channelID, "[STREAM SUMMARY EMAIL] ========================================== EMAIL SENT SUCCESSFULLY", map[string]any{
		"step":       "EMAIL_COMPLETE",
		"recipient":  emailValue,
		"streamDate": streamDate,
		"timestamp":  ISOString(w.now()),
	}, platform.LogDestinationBoth)
	return nil
}

// RunStreamMemoryWorkflow mirrors runStreamMemoryWorkflow. When AssertActive
// is provided (worker path), any error is returned to the caller so the claim
// becomes uncertain; without it, errors resolve to the failed result shape.
func (w *WorkflowService) RunStreamMemoryWorkflow(ctx context.Context, input RunStreamMemoryWorkflowInput) (RunStreamMemoryWorkflowResult, error) {
	startTime := w.now()
	tryStep := func() (RunStreamMemoryWorkflowResult, error) {
		channelID := NormalizeText(input.ChannelID)
		w.logChannel(ctx, platform.LogLevelInfo, channelID, "[STREAM SUMMARY WORKFLOW] ==========================================", map[string]any{
			"step":      "START",
			"sessionID": input.SessionID,
			"streamID":  input.StreamID,
			"source":    input.Source,
			"timestamp": ISOString(w.now()),
		}, platform.LogDestinationBoth)
		if channelID == "" {
			w.logChannel(ctx, platform.LogLevelError, channelID, "[STREAM SUMMARY WORKFLOW] Invalid channel ID - stopping", map[string]any{
				"step":  "VALIDATION",
				"input": input,
			}, platform.LogDestinationBoth)
			return RunStreamMemoryWorkflowResult{Error: true, Message: "Invalid channel ID", Status: "failed"}, nil
		}
		w.logChannel(ctx, platform.LogLevelInfo, channelID, "[STREAM SUMMARY WORKFLOW] Step 1: Getting run configuration", map[string]any{
			"step":   "GET_CONFIG",
			"source": input.Source,
		}, platform.LogDestinationBoth)
		config, err := w.store.GetRunConfig(ctx, channelID)
		if err != nil {
			return RunStreamMemoryWorkflowResult{}, err
		}
		shouldRun := ShouldRunForSource(input.Source, config)
		w.logChannel(ctx, platform.LogLevelInfo, channelID, "[STREAM SUMMARY WORKFLOW] Got run config", map[string]any{
			"step": "GOT_CONFIG",
			"config": map[string]any{
				"enabled":                   config.Enabled,
				"streamSummariesEnabled":    config.StreamSummariesEnabled,
				"postStreamSummaryEnabled":  config.PostStreamSummaryEnabled,
				"weeklyMaintenanceEnabled":  config.WeeklyMaintenanceEnabled,
				"monthlyMaintenanceEnabled": config.MonthlyMaintenanceEnabled,
				"summaryMinDurationMinutes": config.SummaryMinDurationMinutes,
				"summaryMinChatMessages":    config.SummaryMinChatMessages,
			},
			"shouldRun": shouldRun,
		}, platform.LogDestinationBoth)
		if !shouldRun {
			w.logChannel(ctx, platform.LogLevelWarn, channelID, "[STREAM SUMMARY WORKFLOW] Workflow disabled for this source - skipping", map[string]any{
				"step":   "DISABLED",
				"source": input.Source,
				"config": map[string]any{
					"enabled":                   config.Enabled,
					"streamSummariesEnabled":    config.StreamSummariesEnabled,
					"postStreamSummaryEnabled":  config.PostStreamSummaryEnabled,
					"weeklyMaintenanceEnabled":  config.WeeklyMaintenanceEnabled,
					"monthlyMaintenanceEnabled": config.MonthlyMaintenanceEnabled,
					"summaryMinDurationMinutes": config.SummaryMinDurationMinutes,
					"summaryMinChatMessages":    config.SummaryMinChatMessages,
				},
			}, platform.LogDestinationBoth)
			return RunStreamMemoryWorkflowResult{
				Error:   false,
				Message: "Stream memory workflow disabled for source " + input.Source,
				Status:  "skipped",
			}, nil
		}
		w.logChannel(ctx, platform.LogLevelInfo, channelID, "[STREAM SUMMARY WORKFLOW] Step 2: Fetching streamer info from Twitch", map[string]any{
			"step": "GET_STREAMER",
		}, platform.LogDestinationBoth)
		streamer, _ := w.store.GetStreamerAccount(ctx, channelID)
		channelName := "Unknown"
		planTier := ""
		hasPolarCustomerID := false
		if streamer != nil {
			channelName = NormalizeText(streamer.Name)
			if channelName == "" {
				channelName = "Unknown"
			}
			planTier = streamer.PlanTier
			hasPolarCustomerID = streamer.PolarSHCustomerID != ""
		}
		w.logChannel(ctx, platform.LogLevelInfo, channelID, "[STREAM SUMMARY WORKFLOW] Got streamer info", map[string]any{
			"step":               "GOT_STREAMER",
			"channelName":        channelName,
			"planTier":           planTier,
			"hasPolarCustomerId": hasPolarCustomerID,
		}, platform.LogDestinationBoth)
		language, languageErr := w.store.GetLanguage(ctx, channelID)
		if languageErr != nil {
			return RunStreamMemoryWorkflowResult{}, languageErr
		}
		w.logChannel(ctx, platform.LogLevelInfo, channelID, "[STREAM SUMMARY WORKFLOW] Step 3: Building stream summary context from Qdrant and MongoDB", map[string]any{
			"step":      "BUILD_CONTEXT",
			"sessionID": input.SessionID,
			"streamID":  input.StreamID,
			"planTier":  planTier,
			"language":  language,
		}, platform.LogDestinationBoth)
		contextResult := w.context.Build(ctx, BuildStreamSummaryContextParams{
			ChannelID: channelID,
			SessionID: input.SessionID,
			StreamID:  input.StreamID,
			PlanTier:  planTier,
			Language:  language,
		})
		if contextResult.Error || contextResult.Context == nil {
			w.logChannel(ctx, platform.LogLevelError, channelID, "[STREAM SUMMARY WORKFLOW] Failed to build context - stopping workflow", map[string]any{
				"step":         "BUILD_CONTEXT_FAILED",
				"error":        contextResult.Message,
				"errorDetails": contextResult,
			}, platform.LogDestinationBoth)
			message := contextResult.Message
			if message == "" {
				message = "Failed to build stream summary context"
			}
			return RunStreamMemoryWorkflowResult{Error: true, Message: message, Status: "failed"}, nil
		}
		summaryContext := *contextResult.Context
		w.logChannel(ctx, platform.LogLevelInfo, channelID, "[STREAM SUMMARY WORKFLOW] Context built successfully", map[string]any{
			"step":                  "CONTEXT_BUILT",
			"sessionDuration":       summaryContext.Session.DurationMinutes,
			"chatMessagesCount":     len(summaryContext.ChatMessages),
			"snapshotsCount":        len(summaryContext.Snapshots),
			"existingMemoriesCount": len(summaryContext.ExistingMemories),
		}, platform.LogDestinationBoth)
		isBelowThreshold := input.Source == "stream_offline" &&
			(summaryContext.Session.DurationMinutes < config.SummaryMinDurationMinutes ||
				float64(len(summaryContext.ChatMessages)) < config.SummaryMinChatMessages)
		w.logChannel(ctx, platform.LogLevelInfo, channelID, "[STREAM SUMMARY WORKFLOW] Checking if stream meets summary thresholds", map[string]any{
			"step":                    "CHECK_THRESHOLD",
			"source":                  input.Source,
			"durationMinutes":         summaryContext.Session.DurationMinutes,
			"minDurationRequired":     config.SummaryMinDurationMinutes,
			"chatMessagesCount":       len(summaryContext.ChatMessages),
			"minChatMessagesRequired": config.SummaryMinChatMessages,
			"isBelowThreshold":        isBelowThreshold,
		}, platform.LogDestinationBoth)
		if isBelowThreshold {
			w.logChannel(ctx, platform.LogLevelWarn, channelID, "[STREAM SUMMARY WORKFLOW] Stream below threshold - marking as noop", map[string]any{
				"step":              "BELOW_THRESHOLD",
				"durationMinutes":   summaryContext.Session.DurationMinutes,
				"chatMessages":      len(summaryContext.ChatMessages),
				"thresholdDuration": config.SummaryMinDurationMinutes,
				"thresholdMessages": config.SummaryMinChatMessages,
			}, platform.LogDestinationBoth)
			if input.AssertActive != nil {
				if err := input.AssertActive(); err != nil {
					return RunStreamMemoryWorkflowResult{}, err
				}
			}
			summaryID, saveErr := w.saveSummaryRecord(ctx, SaveSummaryRecordParams{
				ChannelID:   channelID,
				ChannelName: channelName,
				Source:      input.Source,
				Context:     summaryContext,
				Status:      "noop",
				Summary: SummaryText{
					Headline: "Stream summary for " + channelName,
					Recap:    "Stream did not meet summary thresholds, so no memory actions were applied.",
					Highlights: []string{
						"Duration: " + FormatJSNumber(summaryContext.Session.DurationMinutes) + " minutes",
						"Sampled chat messages: " + fmt.Sprintf("%d", len(summaryContext.ChatMessages)),
					},
				},
				ProposedActions: []MemoryAction{},
				AppliedActions:  []ActionResult{},
				Totals:          ActionTotals{Proposed: 0, Applied: 0, Skipped: 0, Failed: 0},
			})
			if saveErr != nil {
				return RunStreamMemoryWorkflowResult{}, saveErr
			}
			w.logChannel(ctx, platform.LogLevelInfo, channelID, "[STREAM SUMMARY WORKFLOW] Noop summary saved - workflow complete", map[string]any{
				"step":       "NOOP_COMPLETE",
				"summaryID":  summaryID,
				"durationMs": w.now().Sub(startTime).Milliseconds(),
			}, platform.LogDestinationBoth)
			return RunStreamMemoryWorkflowResult{
				Error:     false,
				Message:   "Summary thresholds not met; workflow marked as noop",
				Status:    "noop",
				SummaryID: summaryID,
			}, nil
		}
		w.logChannel(ctx, platform.LogLevelInfo, channelID, "[STREAM SUMMARY WORKFLOW] Step 4: Generating AI summary decision via OpenRouter", map[string]any{
			"step":           "GENERATE_DECISION",
			"source":         input.Source,
			"modelSelection": BackgroundSummaryModel(planTier),
		}, platform.LogDestinationBoth)
		if input.AssertActive != nil {
			if err := input.AssertActive(); err != nil {
				return RunStreamMemoryWorkflowResult{}, err
			}
		}
		decisionResult := w.decider.GenerateStreamSummaryDecision(ctx, &summaryContext, input.Source)
		var decisionOutput *SummaryOutput = decisionResult.Output
		actionsCount := 0
		if decisionOutput != nil {
			actionsCount = len(decisionOutput.Actions)
		}
		var outputSummary any
		if decisionOutput != nil {
			highlightsCount := 0
			if decisionOutput.Summary.Highlights != nil {
				highlightsCount = len(decisionOutput.Summary.Highlights)
			}
			outputSummary = map[string]any{
				"headline":        decisionOutput.Summary.Headline,
				"highlightsCount": highlightsCount,
				"actionsCount":    actionsCount,
			}
		}
		w.logChannel(ctx, platform.LogLevelInfo, channelID, "[STREAM SUMMARY WORKFLOW] AI decision received", map[string]any{
			"step":            "GOT_DECISION",
			"decisionError":   decisionResult.Error,
			"decisionMessage": decisionResult.Message,
			"hasOutput":       decisionOutput != nil,
			"model":           decisionResult.Model,
			"usedFallback":    decisionResult.UsedFallback,
			"outputSummary":   outputSummary,
		}, platform.LogDestinationBoth)
		modelText := decisionResult.Model
		if modelText == "" {
			modelText = "unknown"
		}
		fallbackText := "no"
		if decisionResult.UsedFallback {
			fallbackText = "yes"
		}
		line := fmt.Sprintf("[STREAM MEMORY] channelID=%s mode=%s actions=%d model=%s fallback=%s",
			channelID, input.Source, actionsCount, modelText, fallbackText)
		if w.Stdout != nil {
			_, _ = fmt.Fprintln(w.Stdout, line)
		}
		if actionsCount == 0 && decisionResult.UsedFallback {
			w.logChannel(ctx, platform.LogLevelWarn, channelID, "[STREAM SUMMARY WORKFLOW] Zero actions returned and fallback model was used — check decider logs", map[string]any{
				"step":            "ZERO_ACTIONS_WITH_FALLBACK",
				"mode":            input.Source,
				"model":           decisionResult.Model,
				"decisionMessage": decisionResult.Message,
			}, platform.LogDestinationBoth)
		}
		if decisionOutput == nil {
			w.logChannel(ctx, platform.LogLevelError, channelID, "[STREAM SUMMARY WORKFLOW] No AI decision output - marking as failed", map[string]any{
				"step":            "NO_DECISION_OUTPUT",
				"decisionError":   decisionResult.Error,
				"decisionMessage": decisionResult.Message,
			}, platform.LogDestinationBoth)
			if input.AssertActive != nil {
				if err := input.AssertActive(); err != nil {
					return RunStreamMemoryWorkflowResult{}, err
				}
			}
			errorMessage := decisionResult.Message
			if errorMessage == "" {
				errorMessage = "Missing AI decision output"
			}
			summaryID, saveErr := w.saveSummaryRecord(ctx, SaveSummaryRecordParams{
				ChannelID:   channelID,
				ChannelName: channelName,
				Source:      input.Source,
				Context:     summaryContext,
				Status:      "failed",
				Summary: SummaryText{
					Headline:   "Stream summary for " + channelName,
					Recap:      "Failed to produce AI summary output.",
					Highlights: []string{},
				},
				ProposedActions: []MemoryAction{},
				AppliedActions:  []ActionResult{},
				Totals:          ActionTotals{Proposed: 0, Applied: 0, Skipped: 0, Failed: 1},
				ErrorMessage:    errorMessage,
			})
			if saveErr != nil {
				return RunStreamMemoryWorkflowResult{}, saveErr
			}
			message := decisionResult.Message
			if message == "" {
				message = "Failed to generate stream summary decision"
			}
			return RunStreamMemoryWorkflowResult{
				Error:     true,
				Message:   message,
				Status:    "failed",
				SummaryID: summaryID,
				Uncertain: true,
			}, nil
		}
		hasApprovedMemories := len(summaryContext.ExistingMemories) > 0
		isNewChannel := !hasApprovedMemories
		applyMessage := "[STREAM SUMMARY WORKFLOW] Step 5: Applying memory actions"
		if !config.Enabled {
			applyMessage = "[STREAM SUMMARY WORKFLOW] Step 5: Learning disabled; skipping memory actions"
		}
		w.logChannel(ctx, platform.LogLevelInfo, channelID, applyMessage, map[string]any{
			"step":                  "APPLY_ACTIONS",
			"learningEnabled":       config.Enabled,
			"isNewChannel":          isNewChannel,
			"existingMemoriesCount": len(summaryContext.ExistingMemories),
			"actionsToApply":        len(decisionOutput.Actions),
		}, platform.LogDestinationBoth)
		proposedActions := decisionOutput.Actions
		if proposedActions == nil {
			proposedActions = []MemoryAction{}
		}
		if input.AssertActive != nil {
			if err := input.AssertActive(); err != nil {
				return RunStreamMemoryWorkflowResult{}, err
			}
		}
		var applyResult ApplyResult
		if config.Enabled {
			var applyErr error
			applyResult, applyErr = w.apply.ApplyStreamMemoryActions(ctx, ApplyParams{
				ChannelID:    channelID,
				ChannelName:  channelName,
				Actions:      proposedActions,
				Source:       input.Source,
				IsNewChannel: isNewChannel,
				AssertActive: input.AssertActive,
			})
			if applyErr != nil {
				return RunStreamMemoryWorkflowResult{}, applyErr
			}
		} else {
			results := make([]ActionResult, 0, len(proposedActions))
			for _, action := range proposedActions {
				target := ""
				if action.TargetMemoryID != "" {
					target = action.TargetMemoryID
				}
				results = append(results, ActionResult{
					Action:         action.Action,
					TargetMemoryID: target,
					Status:         ActionResultSkipped,
					Reason:         "learning_disabled",
				})
			}
			applyResult = ApplyResult{
				Results: results,
				Totals: ActionTotals{
					Proposed: len(proposedActions),
					Applied:  0,
					Skipped:  len(proposedActions),
					Failed:   0,
				},
			}
		}
		order, counts := ActionMetricCounts(applyResult.Results)
		for _, key := range order {
			count := counts[key]
			if w.RecordActionMetric != nil {
				w.RecordActionMetric(ctx, StreamMemoryActionMetricInput{
					ChannelID: channelID,
					Source:    input.Source,
					Action:    key,
					Count:     float64(count),
				})
			} else if w.env != nil {
				RecordStreamMemoryActionMetric(ctx, w.env, StreamMemoryActionMetricInput{
					ChannelID: channelID,
					Source:    input.Source,
					Action:    key,
					Count:     float64(count),
				})
			}
		}
		w.logChannel(ctx, platform.LogLevelInfo, channelID, "[STREAM SUMMARY WORKFLOW] Memory actions applied", map[string]any{
			"step":         "ACTIONS_APPLIED",
			"actionCounts": counts,
			"totals": map[string]any{
				"proposed": applyResult.Totals.Proposed,
				"applied":  applyResult.Totals.Applied,
				"skipped":  applyResult.Totals.Skipped,
				"failed":   applyResult.Totals.Failed,
			},
		}, platform.LogDestinationBoth)
		status := "noop"
		if applyResult.Totals.Applied > 0 {
			status = "applied"
		}
		w.logChannel(ctx, platform.LogLevelInfo, channelID, "[STREAM SUMMARY WORKFLOW] Step 6: Saving summary record to MongoDB", map[string]any{
			"step":   "SAVE_SUMMARY",
			"status": status,
		}, platform.LogDestinationBoth)
		if input.AssertActive != nil {
			if err := input.AssertActive(); err != nil {
				return RunStreamMemoryWorkflowResult{}, err
			}
		}
		errorMessage := ""
		if decisionResult.Error {
			errorMessage = decisionResult.Message
		}
		summaryID, saveErr := w.saveSummaryRecord(ctx, SaveSummaryRecordParams{
			ChannelID:       channelID,
			ChannelName:     channelName,
			Source:          input.Source,
			Context:         summaryContext,
			Status:          status,
			Summary:         decisionOutput.Summary,
			ProposedActions: decisionOutput.Actions,
			AppliedActions:  applyResult.Results,
			Totals:          applyResult.Totals,
			ErrorMessage:    errorMessage,
		})
		if saveErr != nil {
			return RunStreamMemoryWorkflowResult{}, saveErr
		}
		w.logChannel(ctx, platform.LogLevelInfo, channelID, "[STREAM SUMMARY WORKFLOW] Summary saved to MongoDB", map[string]any{
			"step":      "SUMMARY_SAVED",
			"summaryID": summaryID,
			"status":    status,
		}, platform.LogDestinationBoth)
		shouldSendEmail := !decisionResult.Error && input.Source == "stream_offline"
		w.logChannel(ctx, platform.LogLevelInfo, channelID, "[STREAM SUMMARY WORKFLOW] Step 7: Processing email notification", map[string]any{
			"step":            "EMAIL_CHECK",
			"source":          input.Source,
			"decisionError":   decisionResult.Error,
			"shouldSendEmail": shouldSendEmail,
		}, platform.LogDestinationBoth)
		if shouldSendEmail {
			emailSubject := GetStreamSummaryEmailSubject(FormatStreamSummaryDate(summaryContext.Session.StartedAt, "en"), "en")
			w.logChannel(ctx, platform.LogLevelInfo, channelID, "[STREAM SUMMARY WORKFLOW] Sending stream summary email", map[string]any{
				"step":         "SEND_EMAIL",
				"channelName":  channelName,
				"emailSubject": emailSubject,
			}, platform.LogDestinationBoth)
			if input.AssertActive != nil {
				if err := input.AssertActive(); err != nil {
					return RunStreamMemoryWorkflowResult{}, err
				}
			}
			if err := w.sendStreamSummaryEmail(ctx, channelID, channelName, &summaryContext, decisionOutput.Summary, applyResult.Results, input.AssertActive); err != nil {
				return RunStreamMemoryWorkflowResult{}, err
			}
		} else {
			reason := "source=" + input.Source
			if decisionResult.Error {
				reason = "decisionError"
			}
			w.logChannel(ctx, platform.LogLevelInfo, channelID, "[STREAM SUMMARY WORKFLOW] Skipping email - decision had error or not stream_offline source", map[string]any{
				"step":   "EMAIL_SKIPPED",
				"reason": reason,
			}, platform.LogDestinationBoth)
			w.logChannel(ctx, platform.LogLevelDebug, channelID, "[STREAM SUMMARY WORKFLOW] Email Skipped", map[string]any{
				"step":                   "EMAIL_SKIPPED",
				"channelName":            channelName,
				"source":                 input.Source,
				"emailSendCondition":     "!decisionResult.error && input.source === 'stream_offline'",
				"decisionError":          decisionResult.Error,
				"decisionMessage":        decisionResult.Message,
				"decisionModel":          decisionResult.Model,
				"decisionHasOutput":      decisionOutput != nil,
				"sessionStreamID":        summaryContext.Session.StreamID,
				"sessionStartedAt":       summaryContext.Session.StartedAt,
				"sessionDurationMinutes": summaryContext.Session.DurationMinutes,
			}, platform.LogDestinationBoth)
		}
		w.logChannel(ctx, platform.LogLevelInfo, channelID, "[STREAM SUMMARY WORKFLOW] ========================================== WORKFLOW COMPLETE", map[string]any{
			"step":            "COMPLETE",
			"status":          status,
			"summaryID":       summaryID,
			"totalDurationMs": w.now().Sub(startTime).Milliseconds(),
		}, platform.LogDestinationBoth)
		message := "Stream memory workflow completed with no applied actions"
		if status == "applied" {
			message = "Stream memory workflow completed with applied actions"
		}
		return RunStreamMemoryWorkflowResult{
			Error:     false,
			Message:   message,
			Status:    status,
			SummaryID: summaryID,
		}, nil
	}
	result, err := tryStep()
	if err != nil {
		if input.AssertActive != nil {
			return result, err
		}
		errorText := err.Error()
		w.logChannel(context.Background(), platform.LogLevelError, input.ChannelID, "[STREAM SUMMARY WORKFLOW] ========================================== WORKFLOW FAILED", map[string]any{
			"step":       "WORKFLOW_ERROR",
			"error":      errorText,
			"input":      input,
			"durationMs": w.now().Sub(startTime).Milliseconds(),
		}, platform.LogDestinationBoth)
		return RunStreamMemoryWorkflowResult{
			Error:   true,
			Message: "Failed to run stream memory workflow",
			Status:  "failed",
		}, nil
	}
	return result, nil
}
