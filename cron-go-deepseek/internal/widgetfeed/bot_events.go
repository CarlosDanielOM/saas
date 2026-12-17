package widgetfeed

// DuelEvent describes the duel widget event published by the duel worker. It
// carries public fighter names and, once ended, the winner and loser logins.
type DuelEvent struct {
	ID         string
	Phase      string
	Challenger string
	Opponent   string
	Mode       string
	Winner     string
	Loser      string
	EndsAt     int64
}

type duelPayload struct {
	ID         string  `json:"id"`
	Phase      string  `json:"phase"`
	Challenger string  `json:"challenger"`
	Opponent   string  `json:"opponent"`
	Mode       string  `json:"mode"`
	Winner     *string `json:"winner"`
	Loser      *string `json:"loser"`
	EndsAt     int64   `json:"endsAt"`
	At         int64   `json:"at"`
	Test       bool    `json:"test"`
}

// PublishDuel publishes a duel `started` or `ended` event. The result stays
// hidden while the fight is running, matching duelWidgetEvent.
func (p *Publisher) PublishDuel(channel string, event DuelEvent) {
	if p == nil {
		return
	}
	payload := duelPayload{
		ID:         event.ID,
		Phase:      event.Phase,
		Challenger: event.Challenger,
		Opponent:   event.Opponent,
		Mode:       event.Mode,
		EndsAt:     event.EndsAt,
		At:         p.clock.Now().UnixMilli(),
		Test:       false,
	}
	if event.Phase == "ended" {
		winner := event.Winner
		loser := event.Loser
		payload.Winner = &winner
		payload.Loser = &loser
	}
	p.PublishToWidgets(channel, "duel", payload)
}
