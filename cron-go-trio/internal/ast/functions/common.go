package functions

import (
	"regexp"
	"strconv"

	"dimacron/internal/ast"
	"dimacron/internal/billing"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

type GrowthRecorder interface {
	RecordTriggerSent(channel, source string)
	RecordAIRequested(channel, requestID string)
	RecordAIAnswered(channel, requestID string, tokens, credits int64)
}

type Deps struct {
	Env      *core.Env
	Twitch   *twitch.Client
	Billing  *billing.Client
	Chat     ast.ChatSender
	Activity ast.ActivityRecorder
	Growth   GrowthRecorder
	Rand     func(int) int
}

func register(r *ast.Registry, name string, level int, h ast.Handler) error {
	return r.Register(name, h, &ast.Metadata{MinUserLevel: level})
}

func arg(c *ast.Call, i int) ast.Value {
	if i < 0 || i >= len(c.Args) {
		return nil
	}
	return c.Args[i]
}

// A null AST value is a distinct sentinel, unlike a missing argument.
func argumentTruthy(value ast.Value) bool {
	switch value.(type) {
	case ast.Null, *ast.Null:
		return false
	}
	return doc.Truthy(value)
}

func textArg(c *ast.Call, i int) string { return c.Arg(i) }
func join(c *ast.Call, start int) string {
	if start >= len(c.Args) {
		return ""
	}
	return ast.JoinArgs(c.Args[max(start, 0):], " ")
}

func database(c *ast.Call, d Deps) (*mongo.Database, error) {
	return d.Env.Mongo.Database(c.Ctx, "AST functions")
}

func cache(c *ast.Call, d Deps) (*redis.Client, error) {
	return d.Env.Redis.Client(c.Ctx, "AST functions")
}

var decimalPrefix = regexp.MustCompile("^[+-]?[0-9]+")

func integerPrefix(s string) float64 {
	part := decimalPrefix.FindString(ast.Trim(s))
	n, _ := strconv.ParseFloat(part, 64)
	return n
}
