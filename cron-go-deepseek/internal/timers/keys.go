package timers

// Exact Redis key contracts preserved from timer.worker.ts.
const (
	TimerActiveKey = "timer:active"
)

// TimerChannelKey is timer:channel:<channelID>:timers.
func TimerChannelKey(channelID string) string {
	return "timer:channel:" + channelID + ":timers"
}

// TimerHeartbeatKey is timer:channel:<channelID>:heartbeat:<timerID>.
func TimerHeartbeatKey(channelID, timerID string) string {
	return "timer:channel:" + channelID + ":heartbeat:" + timerID
}

// TimerHeartbeatUnitKey is timer:channel:<channelID>:heartbeat-unit:<timerID>.
func TimerHeartbeatUnitKey(channelID, timerID string) string {
	return "timer:channel:" + channelID + ":heartbeat-unit:" + timerID
}
