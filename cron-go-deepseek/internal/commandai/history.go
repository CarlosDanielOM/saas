package commandai

import (
	"sort"
	"strings"
)

func mergeChatHistories(threadHistory, liveHistory, semanticHistory []ChatContextMessage, backgroundLimit int) []ChatContextMessage {
	ids := make(map[string]struct{})
	legacyKeys := make(map[string]struct{})
	thread := make([]ChatContextMessage, 0)
	background := make([]ChatContextMessage, 0)

	groups := [][]ChatContextMessage{threadHistory, liveHistory, semanticHistory}
	for _, group := range groups {
		for _, item := range group {
			var key string
			if encoded, err := marshalJSONNoEscape([]any{strings.ToLower(item.Username), item.Timestamp, item.Message}); err == nil {
				key = string(encoded)
			} else {
				key = strings.ToLower(item.Username) + "\x00" + jsString(item.Timestamp) + "\x00" + item.Message
			}
			if item.SourceMessageID != "" {
				if _, seen := ids[item.SourceMessageID]; seen {
					continue
				}
			}
			if _, seen := legacyKeys[key]; seen {
				continue
			}
			if item.SourceMessageID != "" {
				ids[item.SourceMessageID] = struct{}{}
			}
			legacyKeys[key] = struct{}{}
			if item.Source == "thread" {
				thread = append(thread, item)
			} else {
				background = append(background, item)
			}
		}
	}

	sort.SliceStable(thread, func(i, j int) bool {
		return thread[i].Timestamp < thread[j].Timestamp
	})
	sort.SliceStable(background, func(i, j int) bool {
		return background[i].Timestamp > background[j].Timestamp
	})
	if backgroundLimit < 0 {
		backgroundLimit = 0
	}
	if len(background) > backgroundLimit {
		background = background[:backgroundLimit]
	}
	result := make([]ChatContextMessage, 0, len(thread)+len(background))
	result = append(result, thread...)
	result = append(result, background...)
	return result
}

func getSemanticMemoryLimitForTier(planTier string) int {
	switch planTier {
	case "pro":
		return 15
	case "premium":
		return 6
	default:
		return 3
	}
}

func getEffectiveSemanticLimit(planTier string, userLimit *float64) int {
	if planTier == "" {
		planTier = "free"
	}
	defaultLimit := getSemanticMemoryLimitForTier(planTier)
	effective := float64(defaultLimit)
	if userLimit != nil {
		effective = *userLimit
	}
	if effective > 30 {
		effective = 30
	}
	return int(effective)
}

func getBackgroundHistoryLimitForTier(planTier string) int {
	switch planTier {
	case "pro":
		return 100
	case "premium":
		return 35
	default:
		return 15
	}
}

func memoryContextLimitsForTier(planTier string) (channel, currentUser int) {
	switch planTier {
	case "pro":
		return 6, 5
	case "premium":
		return 4, 3
	default:
		return 2, 2
	}
}
