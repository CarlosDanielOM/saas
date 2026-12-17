package roulette

// DrawActor is the identity frozen onto a winner action when the draw is
// started. Identity comes only from the authenticated API or server AST.
type DrawActor struct {
	UserID          string `bson:"userId" json:"userId"`
	UserLogin       string `bson:"userLogin" json:"userLogin"`
	UserDisplayName string `bson:"userDisplayName" json:"userDisplayName"`
	Argument        string `bson:"argument,omitempty" json:"argument,omitempty"`
}

// ActionStatus is the durable winner-action state.
type ActionStatus string

const (
	ActionPending ActionStatus = "pending"
	ActionRunning ActionStatus = "running"
	ActionDone    ActionStatus = "done"
	ActionFailed  ActionStatus = "failed"
	ActionSkipped ActionStatus = "skipped"
)

// WinnerAction is one frozen item action stored on roulette_channels.actions.
type WinnerAction struct {
	DrawID     string       `bson:"drawId" json:"drawId"`
	RouletteID string       `bson:"rouletteId" json:"rouletteId"`
	ItemID     string       `bson:"itemId" json:"itemId"`
	Label      string       `bson:"label" json:"label"`
	Source     string       `bson:"source" json:"source"`
	DueAt      int64        `bson:"dueAt" json:"dueAt"`
	Status     ActionStatus `bson:"status" json:"status"`
	Actor      *DrawActor   `bson:"actor,omitempty" json:"actor,omitempty"`
	StartedAt  *int64       `bson:"startedAt,omitempty" json:"startedAt,omitempty"`
	FinishedAt *int64       `bson:"finishedAt,omitempty" json:"finishedAt,omitempty"`
}

// RouletteError mirrors the baseline typed validation error shape.
type RouletteError struct {
	Code    string
	Message string
	Status  int
	Row     int
}

func (e *RouletteError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

func newRouletteError(code, message string, status int) error {
	if status == 0 {
		status = 400
	}
	return &RouletteError{Code: code, Message: message, Status: status}
}
