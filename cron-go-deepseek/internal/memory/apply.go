package memory

import (
	"context"
	"math"
	"time"

	"dimacron/internal/doc"
)

// ApplyParams mirrors IApplyStreamMemoryActionsParams.
type ApplyParams struct {
	ChannelID    string
	ChannelName  string
	Actions      []MemoryAction
	Source       string
	IsNewChannel bool
	AssertActive func() error
}

// ApplyResult mirrors IApplyStreamMemoryActionsResult.
type ApplyResult struct {
	Results []ActionResult
	Totals  ActionTotals
}

// ApplyService applies validated stream summary actions over MemoryService.
type ApplyService struct {
	memories *MemoryService
}

// NewApplyService creates the action apply decision service.
func NewApplyService(memories *MemoryService) *ApplyService {
	return &ApplyService{memories: memories}
}

func buildSkipped(action MemoryAction, reason string) ActionResult {
	return ActionResult{
		Action:         action.Action,
		TargetMemoryID: NormalizeText(action.TargetMemoryID),
		Status:         ActionResultSkipped,
		Reason:         reason,
	}
}

func buildFailed(action MemoryAction, errorMessage string) ActionResult {
	return ActionResult{
		Action:         action.Action,
		TargetMemoryID: NormalizeText(action.TargetMemoryID),
		Status:         ActionResultFailed,
		Error:          errorMessage,
	}
}

func buildApplied(action MemoryAction, reason, targetMemoryID string) ActionResult {
	if targetMemoryID == "" {
		targetMemoryID = NormalizeText(action.TargetMemoryID)
	}
	return ActionResult{
		Action:         action.Action,
		TargetMemoryID: targetMemoryID,
		Status:         ActionResultApplied,
		Reason:         reason,
	}
}

func sliceActionLimit(value float64) int {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0
	}
	truncated := math.Trunc(value)
	if truncated < 0 {
		return 0
	}
	if truncated > 1e6 {
		return 1_000_000
	}
	return int(truncated)
}

// ApplyStreamMemoryActions mirrors applyStreamMemoryActions.
func (s *ApplyService) ApplyStreamMemoryActions(ctx context.Context, params ApplyParams) (ApplyResult, error) {
	results := make([]ActionResult, 0)
	config, err := s.memories.GetApplyConfig(ctx, params.ChannelID, params.IsNewChannel)
	if err != nil {
		return ApplyResult{Results: results}, err
	}
	actions := params.Actions
	if actions == nil {
		actions = []MemoryAction{}
	}
	maxActions := math.Max(1, config.MaxActionsPerRun)
	limit := sliceActionLimit(maxActions)
	if limit < len(actions) {
		actions = actions[:limit]
	}
	deleteCount := 0
	for _, action := range actions {
		if params.AssertActive != nil {
			if err := params.AssertActive(); err != nil {
				result := ApplyResult{Results: results}
				result.Totals = countActionTotals(actions, results)
				return result, err
			}
		}
		confidence := normalizeConfidence(action.Confidence)
		targetMemoryID := NormalizeText(action.TargetMemoryID)
		outcome := func() (result ActionResult) {
			defer func() {
				if recovered := recover(); recovered != nil {
					message := "action failed"
					if err, ok := recovered.(error); ok {
						message = err.Error()
					}
					result = buildFailed(action, message)
				}
			}()
			switch action.Action {
			case MemoryActionNoop:
				return buildSkipped(action, "noop_action")
			case MemoryActionCreate:
				if !config.AutoApplyCreates {
					return buildSkipped(action, "auto_apply_create_disabled")
				}
				if confidence < config.CreateMinConfidence {
					return buildSkipped(action, "create_confidence_below_threshold")
				}
				risk := NormalizeText(action.Risk)
				if risk == "" {
					risk = MemoryRiskLow
				}
				content := NormalizeText(action.Content)
				if content == "" {
					content = NormalizeText(action.Summary)
				}
				createResult := s.memories.CreateOrUpdateChannelMemory(ctx, CreateMemoryInput{
					ChannelID:            params.ChannelID,
					ChannelName:          params.ChannelName,
					Type:                 NormalizeText(action.Type),
					Risk:                 risk,
					Confidence:           &confidence,
					Subject:              &MemorySubjectInput{Scope: "channel"},
					Content:              content,
					Summary:              NormalizeText(action.Summary),
					CreatedBy:            &MemoryActorInput{Source: "system", Username: "stream_memory_worker"},
					ForceStatus:          MemoryStatusConfirmed,
					BypassLearningConfig: true,
				})
				if createResult.Error || createResult.Memory == nil {
					message := createResult.Message
					if message == "" {
						message = "failed_to_create_memory"
					}
					return buildFailed(action, message)
				}
				return buildApplied(action, "created_memory", IDString(doc.Get(createResult.Memory, "_id")))
			case MemoryActionEdit:
				if !config.AutoApplyEdits {
					return buildSkipped(action, "auto_apply_edit_disabled")
				}
				if confidence < config.EditMinConfidence {
					return buildSkipped(action, "edit_confidence_below_threshold")
				}
				if targetMemoryID == "" {
					return buildSkipped(action, "missing_target_memory_id")
				}
				risk := NormalizeText(action.Risk)
				if risk == "" {
					risk = MemoryRiskLow
				}
				content := NormalizeText(action.Content)
				summary := NormalizeText(action.Summary)
				updateResult := s.memories.UpdateChannelMemory(ctx, UpdateMemoryInput{
					ChannelID:  params.ChannelID,
					MemoryID:   targetMemoryID,
					Type:       NormalizeText(action.Type),
					Risk:       risk,
					Confidence: &confidence,
					Content:    &content,
					Summary:    &summary,
				})
				if updateResult.Error || updateResult.Memory == nil {
					message := updateResult.Message
					if message == "" {
						message = "failed_to_edit_memory"
					}
					return buildFailed(action, message)
				}
				return buildApplied(action, "updated_memory", targetMemoryID)
			case MemoryActionArchive:
				if !config.AutoApplyArchives {
					return buildSkipped(action, "auto_apply_archive_disabled")
				}
				if confidence < config.ArchiveMinConfidence {
					return buildSkipped(action, "archive_confidence_below_threshold")
				}
				if targetMemoryID == "" {
					return buildSkipped(action, "missing_target_memory_id")
				}
				source := params.Source
				if source == "" {
					source = "unknown"
				}
				archiveResult := s.memories.SetChannelMemoryStatus(ctx, SetMemoryStatusInput{
					ChannelID:    params.ChannelID,
					MemoryID:     targetMemoryID,
					Status:       MemoryStatusArchived,
					Reviewer:     &MemoryActorInput{Source: "system", Username: "stream_memory_worker"},
					ReviewReason: "auto_archive_" + source,
				})
				if archiveResult.Error || archiveResult.Memory == nil {
					message := archiveResult.Message
					if message == "" {
						message = "failed_to_archive_memory"
					}
					return buildFailed(action, message)
				}
				return buildApplied(action, "archived_memory", targetMemoryID)
			case MemoryActionDelete:
				if !config.AutoApplyPermanentDeletes {
					return buildSkipped(action, "auto_apply_delete_disabled")
				}
				maxDeletes := math.Max(0, config.MaxDeletesPerRun)
				if !math.IsNaN(maxDeletes) && float64(deleteCount) >= maxDeletes {
					return buildSkipped(action, "max_deletes_per_run_reached")
				}
				if confidence < config.DeleteMinConfidence {
					return buildSkipped(action, "delete_confidence_below_threshold")
				}
				if targetMemoryID == "" {
					return buildSkipped(action, "missing_target_memory_id")
				}
				existing, findErr := s.memories.FindMemoryByID(ctx, params.ChannelID, targetMemoryID)
				if findErr != nil || existing == nil {
					return buildSkipped(action, "memory_not_found")
				}
				now := s.memories.currentTime()
				memoryAgeDays := memoryAgeInDays(doc.Get(existing, "createdAt"), now)
				unusedSource := doc.Get(existing, "lastUsedAt")
				if !JSTruthy(unusedSource) {
					unusedSource = doc.Get(existing, "updatedAt")
				}
				unusedAgeDays := memoryAgeInDays(unusedSource, now)
				if memoryAgeDays < config.MinMemoryAgeDaysForDelete {
					return buildSkipped(action, "memory_too_new_for_delete")
				}
				if unusedAgeDays < config.MinUnusedDaysForDelete {
					return buildSkipped(action, "memory_recently_used_or_updated")
				}
				deleteResult := s.memories.DeleteChannelMemoryPermanently(ctx, params.ChannelID, targetMemoryID)
				if deleteResult.Error {
					message := deleteResult.Message
					if message == "" {
						message = "failed_to_delete_memory"
					}
					return buildFailed(action, message)
				}
				deleteCount++
				return buildApplied(action, "deleted_memory", targetMemoryID)
			default:
				return buildSkipped(action, "unsupported_action")
			}
		}()
		results = append(results, outcome)
	}
	totals := ActionTotals{
		Proposed: len(actions),
		Applied:  0,
		Skipped:  0,
		Failed:   0,
	}
	for _, result := range results {
		switch result.Status {
		case ActionResultApplied:
			totals.Applied++
		case ActionResultSkipped:
			totals.Skipped++
		case ActionResultFailed:
			totals.Failed++
		}
	}
	return ApplyResult{Results: results, Totals: totals}, nil
}

func countActionTotals(actions []MemoryAction, results []ActionResult) ActionTotals {
	totals := ActionTotals{Proposed: len(actions)}
	for _, result := range results {
		switch result.Status {
		case ActionResultApplied:
			totals.Applied++
		case ActionResultSkipped:
			totals.Skipped++
		case ActionResultFailed:
			totals.Failed++
		}
	}
	return totals
}

// ActionMetricCounts groups results by `${action}:${status}` preserving first
// insertion order.
func ActionMetricCounts(results []ActionResult) ([]string, map[string]int) {
	order := make([]string, 0)
	counts := make(map[string]int)
	for _, result := range results {
		key := result.Action + ":" + result.Status
		if _, exists := counts[key]; !exists {
			order = append(order, key)
		}
		counts[key]++
	}
	return order, counts
}

// NormalizeDeleteAge is a small exported wrapper for tests of age rules.
func NormalizeDeleteAge(value any, now time.Time) float64 {
	return memoryAgeInDays(value, now)
}
