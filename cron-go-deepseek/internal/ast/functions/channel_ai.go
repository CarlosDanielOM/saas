package functions

import (
	"context"
	"errors"
	"strings"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/ast/state"
	"dimacron/internal/commandai"
	"dimacron/internal/platform"
)

// aiToolExecutionContextKey is retained for callers that mark the old direct
// handler path; AST execution uses ast.WithAIToolExecution so the marker also
// reaches deferred command rendering and timer guards.
type aiToolExecutionContextKey struct{}

func twitchSanitizeAIOutput(output string) string {
	return commandai.SanitizeOutput(output)
}

// aiToolState keeps DB variable callbacks inert like createExecutionContext's
// no-op callbacks in the baseline AST_PARSER tool while preserving the shared
// cache and viewer lookup behavior.
type aiToolState struct {
	base state.Store
}

func (s *aiToolState) CacheGet(ctx context.Context, key string) (string, bool, error) {
	if s == nil || s.base == nil {
		return "", false, errors.New("ast state: state store unavailable")
	}
	return s.base.CacheGet(ctx, key)
}

func (s *aiToolState) CacheSet(ctx context.Context, key, value string, ttl time.Duration) error {
	if s == nil || s.base == nil {
		return errors.New("ast state: state store unavailable")
	}
	return s.base.CacheSet(ctx, key, value, ttl)
}

func (s *aiToolState) CacheDel(ctx context.Context, key string) error {
	if s == nil || s.base == nil {
		return errors.New("ast state: state store unavailable")
	}
	return s.base.CacheDel(ctx, key)
}

func (s *aiToolState) CacheExists(ctx context.Context, key string) (bool, error) {
	if s == nil || s.base == nil {
		return false, errors.New("ast state: state store unavailable")
	}
	return s.base.CacheExists(ctx, key)
}

func (s *aiToolState) LoadVariable(context.Context, state.VariableKey) (string, bool, error) {
	return "", false, nil
}

func (s *aiToolState) SaveVariable(_ context.Context, _ state.VariableKey, _ string, plan state.Plan) (bool, error) {
	return plan == state.PlanPremium || plan == state.PlanPro, nil
}

func (s *aiToolState) DeleteVariable(_ context.Context, _ state.VariableKey, plan state.Plan) (bool, error) {
	return plan == state.PlanPremium || plan == state.PlanPro, nil
}

func (s *aiToolState) ResolveViewerID(ctx context.Context, login string) (string, bool, error) {
	if s == nil || s.base == nil {
		return "", false, nil
	}
	return s.base.ResolveViewerID(ctx, login)
}

func aiNodeContainsAIFunction(node ast.Node) bool {
	return ast.NodeContainsFunction(node, "ai")
}

func aiASTPlan(raw string) ast.Plan {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "premium":
		return ast.PlanPremium
	case "pro":
		return ast.PlanPro
	default:
		return ast.PlanFree
	}
}

// twitchNewAIService wires the shared AST registry and default delivery into
// the command AI service. The AST tool callback carries LLM authorization,
// never authored authority or effect provenance.
func twitchNewAIService(env *platform.Env) (*commandai.Service, error) {
	if env == nil {
		return nil, errors.New("ast: nil platform env")
	}
	registry := ast.NewRegistry()
	if err := RegisterAll(registry, Adapters{Env: env}); err != nil {
		return nil, err
	}
	baseStore := state.New(env)
	accounts := ast.NewDefaultAccountLookup(env)
	engine, err := ast.NewEngine(env, ast.Deps{
		Store:    baseStore,
		Registry: registry,
		Accounts: accounts,
		Clock:    platform.ClockOf(env),
		Logger:   env.Log,
	})
	if err != nil {
		return nil, err
	}
	delivery := ast.NewDefaultDelivery(env, baseStore, accounts, engine, env.Log)
	executor := func(ctx context.Context, input commandai.ASTExecuteInput) (any, error) {
		wrappedCtx := context.WithValue(ast.WithAIToolExecution(ctx), aiToolExecutionContextKey{}, true)
		parsed := ast.Parse(input.Command)
		if parsed.Error != "" {
			return "[Parse error: " + parsed.Error + "]", nil
		}
		if aiNodeContainsAIFunction(parsed.Ast) {
			return nil, errors.New("Error: ai is not available from the AI tool")
		}
		context := ast.NewContext()
		context.BroadcasterID = input.ChannelID
		context.UserID = input.UserID
		login := input.Username
		if login == "" {
			login = "AI"
		}
		context.UserLogin = login
		context.UserDisplayName = login
		context.UserPlan = aiASTPlan(input.UserPlan)
		context.UserLevel = input.UserLevel
		context.EnforceFunctionPermissions = true
		context.Authorization = &ast.Authorization{
			Origin: "llm",
			Identity: &ast.UserIdentity{
				Level: input.IdentityLevel,
				Tags:  append([]string(nil), input.IdentityTags...),
			},
		}
		if input.StreamerID != "" || input.StreamerName != "" {
			context.Streamer = &ast.StreamerData{ID: input.StreamerID, Name: input.StreamerName}
		}
		value, evalErr := ast.EvaluateNode(wrappedCtx, parsed.Ast, &ast.Call{
			Env:     env,
			Context: context,
			Store:   &aiToolState{base: baseStore},
		}, registry)
		if evalErr != nil {
			return nil, evalErr
		}
		if len(context.CommandReferences) > 0 {
			if _, deliverErr := delivery.Deliver(wrappedCtx, input.ChannelID, ast.DeliveryMessage{
				ParsedText:        "",
				CommandReferences: context.CommandReferences,
			}, ast.DeliveryOptions{ChatEnabled: true}); deliverErr != nil {
				return nil, deliverErr
			}
		}
		return value, nil
	}
	service := commandai.NewService(env, commandai.ServiceOptions{
		ASTExecutor:    executor,
		CatalogEntries: registry.All(),
	})
	return service, nil
}

// twitchExecuteAICommand is retained for the direct helper contract; the AST
// handler uses the same faithful service path.
func twitchExecuteAICommand(ctx context.Context, env *platform.Env, channelID, prompt string) (bool, string) {
	service, err := twitchNewAIService(env)
	if err != nil {
		return true, "[AI: Connection error]"
	}
	streamer := commandai.Streamer{ID: channelID}
	if account := twitchGetTwitchAccountByID(ctx, env, channelID); account != nil {
		streamer = commandai.Streamer{
			ID:                account.ID,
			Name:              account.Name,
			PlanTier:          account.PlanTier,
			PolarSHCustomerID: account.PolarSHCustomerID,
		}
	}
	response := service.ExecuteAICommand(ctx, streamer, commandai.UserContext{
		Username:  "unknown user",
		UserLevel: 1,
	}, prompt, "commands", commandai.ExecuteOptions{})
	return response.Error, response.Message
}

func twitchAIHandler(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
	if call == nil || call.Context == nil {
		return "[AI: No prompt provided]", nil
	}
	if ast.IsAIToolExecutionContext(ctx) || (ctx != nil && ctx.Value(aiToolExecutionContextKey{}) != nil) {
		return "Error: ai is not available from the AI tool", nil
	}
	prompt := twitchRawArgument(args, call.Context.Argument)
	if prompt == "" {
		return "[AI: No prompt provided]", nil
	}
	account := twitchGetTwitchAccountByID(ctx, call.Env, call.Context.BroadcasterID)
	if account == nil {
		return "[AI: Streamer context unavailable]", nil
	}
	username := call.Context.UserDisplayName
	if username == "" {
		username = call.Context.UserLogin
	}
	if username == "" {
		username = "unknown user"
	}
	service, err := twitchNewAIService(call.Env)
	if err != nil {
		twitchLog(ctx, call.Env, platform.LogLevelError, "executeAiCommand", "AI service setup failed", map[string]any{
			"channelID": call.Context.BroadcasterID,
			"error":     err.Error(),
		})
		return "[AI: Connection error]", nil
	}
	response := service.ExecuteAICommand(ctx, commandai.Streamer{
		ID:                account.ID,
		Name:              account.Name,
		PlanTier:          account.PlanTier,
		PolarSHCustomerID: account.PolarSHCustomerID,
	}, commandai.UserContext{
		Username:  username,
		UserLevel: call.Context.UserLevel,
	}, prompt, "ast_parser", commandai.ExecuteOptions{})
	return response.Message, nil
}
