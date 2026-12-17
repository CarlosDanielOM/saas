package memory

// ValidateChannelMemoryType enforces the exact ChannelAIMemorySchema type enum
// before any memory write or provider work.
func ValidateChannelMemoryType(value string) string {
	if !containsString(memoryTypes, value) {
		return "Invalid memory type"
	}
	return ""
}

// ValidateChannelMemoryRisk enforces the exact ChannelAIMemorySchema risk enum
// before any memory write or provider work.
func ValidateChannelMemoryRisk(value string) string {
	if !containsString(memoryRisks, value) {
		return "Invalid memory risk"
	}
	return ""
}

// ValidateChannelMemoryEnums validates the pair written to channelaimemories.
func ValidateChannelMemoryEnums(memoryType, risk string) string {
	if message := ValidateChannelMemoryType(memoryType); message != "" {
		return message
	}
	return ValidateChannelMemoryRisk(risk)
}
