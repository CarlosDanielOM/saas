package ast

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	twitchint "dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

func TestEngineModeParseRenderExecuteGoals(t *testing.T) {
	store := newMemStore()
	registry := testRegistry(t)
	accounts := fakeAccounts{accounts: map[string]*AccountInfo{"123": {ID: "123", Name: "Streamer", PlanTier: PlanPro}}}
	delivery := &recordingDelivery{result: DeliveryResult{Attempted: true, Message: "AST message delivered", Status: 200, Sent: 1}}
	engine, err := NewEngine(&platform.Env{}, Deps{Store: store, Registry: registry, Accounts: accounts, Delivery: delivery})
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.Register("user", func(_ context.Context, call *Call, _ []Value) (Value, error) {
		if call.Context.UserDisplayName != "" {
			return call.Context.UserDisplayName, nil
		}
		return call.Context.UserLogin, nil
	}, FunctionMeta{Description: "user", Syntax: "user", Category: "test"}); err != nil {
		t.Fatal(err)
	}
	level10 := 10

	// Acceptance 1: timer render with synthetic broadcaster chatter.
	result, err := engine.Execute(context.Background(), Request{
		Mode:   ModeExecute,
		Source: "Hello $(upper hola) $(user)!",
		Context: ContextSpec{
			ChannelID: "123",
			ScopeType: "timer",
			ScopeName: "reminder",
			EventData: map[string]any{
				"chatter_user_id":    "123",
				"chatter_user_login": "streamer",
				"chatter_user_name":  "Streamer",
				"badges":             []any{},
			},
			UserLevel: &level10,
		},
		Delivery: DeliveryOptions{ChatEnabled: true, Origin: "timer"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.ParsedText != "Hello HOLA Streamer!" {
		t.Fatalf("timer text = %q", result.ParsedText)
	}
	if len(delivery.messages) != 1 || delivery.messages[0].ParsedText != "Hello HOLA Streamer!" ||
		delivery.options[0].Origin != "timer" {
		t.Fatalf("delivery = %#v %#v", delivery.messages, delivery.options)
	}

	result, err = engine.Execute(context.Background(), Request{
		Mode:    ModeRender,
		Source:  "%(x)",
		Context: ContextSpec{ChannelID: "123", Variables: map[string]string{"x": "seeded"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.ParsedText != "seeded" {
		t.Fatalf("memory variable = %q", result.ParsedText)
	}

	// Acceptance 2: widgets render invokes one action and sends no chat.
	var pollCalls int
	var pollArg string
	if err := registry.Register("start.poll", func(_ context.Context, _ *Call, args []Value) (Value, error) {
		pollCalls++
		if len(args) > 0 {
			pollArg = jsString(args[0])
		}
		return "", nil
	}, FunctionMeta{Description: "poll", Syntax: "start.poll", Category: "test"}); err != nil {
		t.Fatal(err)
	}
	delivery.messages = nil
	delivery.options = nil
	result, err = engine.Execute(context.Background(), Request{
		Mode:             ModeRender,
		Source:           `$(start.poll "Card;Card 1/Card 2/Card 3/Card 4/Card 5;30;0")`,
		LiteralArguments: true,
		Context:          ContextSpec{ChannelID: "widget1", ScopeType: "widgets", ScopeName: "pack", UserPlan: PlanPro, UserLevel: &level10},
		Delivery:         DeliveryOptions{ChatEnabled: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.ParsedText != "" || pollCalls != 1 ||
		pollArg != "Card;Card 1/Card 2/Card 3/Card 4/Card 5;30;0" || len(delivery.messages) != 0 {
		t.Fatalf("widgets = %q calls=%d arg=%q delivery=%d", result.ParsedText, pollCalls, pollArg, len(delivery.messages))
	}

	// Acceptance 3: roulette ModeParse validates only.
	var rouletteActions int
	if err := registry.Register("roulette.add", func(_ context.Context, _ *Call, _ []Value) (Value, error) {
		rouletteActions++
		return "", nil
	}, FunctionMeta{Description: "roulette", Syntax: "roulette.add", Category: "test"}); err != nil {
		t.Fatal(err)
	}
	result, err = engine.Execute(context.Background(), Request{
		Mode:   ModeParse,
		Source: `$(roulette.add wheel "Prize" 2 10)`,
	})
	if err != nil || result.ParsedText != "" || rouletteActions != 0 {
		t.Fatalf("roulette parse = %q %v actions=%d", result.ParsedText, err, rouletteActions)
	}
	result, err = engine.Execute(context.Background(), Request{Mode: ModeParse, Source: "$(roulette.add wheel"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.ParsedText, "[Parse error:") || !strings.Contains(strings.ToLower(result.ParsedText), "unclosed") || rouletteActions != 0 {
		t.Fatalf("roulette invalid = %q actions=%d", result.ParsedText, rouletteActions)
	}

	// Acceptance 4: goals AST vs literal message.
	delivery.messages = nil
	result, err = engine.Execute(context.Background(), Request{
		Mode:     ModeExecute,
		Source:   "Done $(upper ok)",
		Context:  ContextSpec{ChannelID: "123", ScopeType: "goal", ScopeName: "goal1", UserLevel: &level10},
		Delivery: DeliveryOptions{ChatEnabled: true, Origin: "command"},
	})
	if err != nil || result.ParsedText != "Done OK" || len(delivery.messages) != 1 || delivery.messages[0].ParsedText != "Done OK" {
		t.Fatalf("goal AST = %q %v msg=%#v", result.ParsedText, err, delivery.messages)
	}
	delivery.messages = nil
	result, err = engine.Execute(context.Background(), Request{
		Mode:     ModeDeliverLiteral,
		Source:   "$(upper ok)",
		Context:  ContextSpec{ChannelID: "123"},
		Delivery: DeliveryOptions{ChatEnabled: true, Origin: "command"},
	})
	if err != nil || result.ParsedText != "$(upper ok)" || len(delivery.messages) != 1 || delivery.messages[0].ParsedText != "$(upper ok)" {
		t.Fatalf("goal literal = %q %v msg=%#v", result.ParsedText, err, delivery.messages)
	}
}

func TestEngineDefaultDeliveryOuterThenRefs(t *testing.T) {
	store := newMemStore()
	registry := testRegistry(t)
	accounts := fakeAccounts{accounts: map[string]*AccountInfo{"123": {ID: "123", Name: "Streamer", PlanTier: PlanPro}}}
	sender := &fakeSender{}
	executor := &fakeExecutor{results: map[string]CommandBodyResult{
		"other": {Message: "Other reply", Status: 200, Type: "success"},
	}}
	activity := &fakeActivity{}
	delivery := &DefaultDelivery{Sender: sender, Executor: executor, Activity: activity, Clock: newFakeClock()}
	engine, err := NewEngine(&platform.Env{}, Deps{Store: store, Registry: registry, Accounts: accounts, Delivery: delivery})
	if err != nil {
		t.Fatal(err)
	}
	result, err := engine.Execute(context.Background(), Request{
		Mode:   ModeExecute,
		Source: "Root #(other hi)",
		Context: ContextSpec{
			ChannelID: "123",
			EventData: map[string]any{
				"chatter_user_id": "42", "chatter_user_login": "viewer", "chatter_user_name": "Viewer",
			},
		},
		Delivery: DeliveryOptions{ChatEnabled: true, Origin: "timer"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.ParsedText != "Root " || !result.Delivery.Attempted || result.Delivery.Error || result.Delivery.Sent != 2 {
		t.Fatalf("result = %#v", result)
	}
	if len(sender.calls) != 2 || sender.calls[0].text != "Root" || sender.calls[1].text != "Other reply" {
		t.Fatalf("sender calls = %#v", sender.calls)
	}
	if sender.calls[0].options.Origin != "timer" || sender.calls[1].options.Origin != "command" {
		t.Fatalf("origins = %#v %#v", sender.calls[0].options, sender.calls[1].options)
	}
	if len(result.CommandReferences) != 1 || result.CommandReferences[0].CommandName != "other" || result.CommandReferences[0].Argument != "hi" {
		t.Fatalf("refs = %#v", result.CommandReferences)
	}
	if len(executor.calls) != 1 || executor.calls[0].ChannelID != "123" || executor.calls[0].CommandName != "other" {
		t.Fatalf("executor calls = %#v", executor.calls)
	}
}

func TestDefaultDeliveryFailureAndRecursion(t *testing.T) {
	message := DeliveryMessage{
		ParsedText: "  Root  ",
		CommandReferences: []CommandRef{
			{ChannelID: "123", CommandName: "a", EventData: map[string]any{"chatter_user_id": "42"}},
		},
	}
	// Outer failure stops before references.
	sender := &fakeSender{results: []ChatSendResult{{
		Error: true, Message: "rejected", Type: "rejected", Status: 400, Outcome: "rejected", HTTPStatus: 400,
	}}}
	executor := &fakeExecutor{results: map[string]CommandBodyResult{"a": {Message: "A", Status: 200, Type: "success"}}}
	activity := &fakeActivity{}
	delivery := &DefaultDelivery{Sender: sender, Executor: executor, Activity: activity, Clock: newFakeClock()}
	result, err := delivery.Deliver(context.Background(), "123", message, DeliveryOptions{ChatEnabled: true, Origin: "command"})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Error || result.Message != "rejected" || result.Status != 400 || len(executor.calls) != 0 {
		t.Fatalf("outer failure = %#v calls=%d", result, len(executor.calls))
	}
	if len(activity.inputs) != 1 || activity.inputs[0].Kind != "bot_message" ||
		activity.inputs[0].Outcome != "failed" || activity.inputs[0].Reason != "twitch_rejected" {
		t.Fatalf("activity = %#v", activity.inputs)
	}

	// Empty outer text still dispatches refs.
	sender = &fakeSender{}
	executor = &fakeExecutor{results: map[string]CommandBodyResult{"a": {Message: "A", Status: 200, Type: "success"}}}
	delivery = &DefaultDelivery{Sender: sender, Executor: executor, Clock: newFakeClock()}
	result, err = delivery.Deliver(context.Background(), "123", DeliveryMessage{ParsedText: "   ", CommandReferences: message.CommandReferences}, DeliveryOptions{ChatEnabled: true})
	if err != nil || result.Error || len(sender.calls) != 1 || sender.calls[0].text != "A" || len(executor.calls) != 1 {
		t.Fatalf("empty outer = %#v sender=%#v exec=%d err=%v", result, sender.calls, len(executor.calls), err)
	}

	// Chat suppression still executes referenced actions.
	sender = &fakeSender{}
	executor = &fakeExecutor{results: map[string]CommandBodyResult{"a": {Message: "A", Status: 200, Type: "success"}}}
	delivery = &DefaultDelivery{Sender: sender, Executor: executor, Clock: newFakeClock()}
	result, err = delivery.Deliver(context.Background(), "123", DeliveryMessage{ParsedText: "Root", CommandReferences: message.CommandReferences}, DeliveryOptions{ChatEnabled: false})
	if err != nil || result.Error || len(sender.calls) != 0 || len(executor.calls) != 1 {
		t.Fatalf("suppressed = %#v sender=%#v exec=%d", result, sender.calls, len(executor.calls))
	}

	// Executor exception records failed and continues with the next reference.
	sender = &fakeSender{}
	executor = &fakeExecutor{
		results: map[string]CommandBodyResult{"b": {Message: "B", Status: 200, Type: "success"}},
		errs:    map[string]error{"a": context.DeadlineExceeded},
	}
	// Use a non-cancelled context so the executor error is treated as a
	// reference failure, not cancellation of the whole delivery.
	activity = &fakeActivity{}
	delivery = &DefaultDelivery{Sender: sender, Executor: executor, Activity: activity, Clock: newFakeClock()}
	result, err = delivery.Deliver(context.Background(), "123", DeliveryMessage{
		ParsedText: "Root",
		CommandReferences: []CommandRef{
			{ChannelID: "123", CommandName: "a"},
			{ChannelID: "123", CommandName: "b"},
		},
	}, DeliveryOptions{ChatEnabled: true})
	if err != nil || result.Error || len(sender.calls) != 2 || sender.calls[0].text != "Root" || sender.calls[1].text != "B" {
		t.Fatalf("exception continue = %#v sender=%#v err=%v", result, sender.calls, err)
	}
	foundFailed := false
	for _, input := range activity.inputs {
		if input.Kind == "command" && input.Name == "!a" && input.Outcome == "failed" && input.Reason == "error" {
			foundFailed = true
		}
	}
	if !foundFailed {
		t.Fatalf("failed activity missing: %#v", activity.inputs)
	}

	// Recursive references preserve path order.
	sender = &fakeSender{}
	executor = &fakeExecutor{results: map[string]CommandBodyResult{
		"a": {Message: "A", Status: 200, Type: "success", CommandReferences: []CommandRef{{ChannelID: "123", CommandName: "b"}}},
		"b": {Message: "B", Status: 200, Type: "success"},
	}}
	delivery = &DefaultDelivery{Sender: sender, Executor: executor, Clock: newFakeClock()}
	result, err = delivery.Deliver(context.Background(), "123", message, DeliveryOptions{ChatEnabled: true, Origin: "command"})
	if err != nil || result.Error || len(sender.calls) != 3 ||
		sender.calls[0].text != "Root" || sender.calls[1].text != "A" || sender.calls[2].text != "B" || result.Sent != 3 {
		t.Fatalf("recursive = %#v sender=%#v err=%v", result, sender.calls, err)
	}
}

type fakeExecutor struct {
	mu      sync.Mutex
	calls   []CommandRef
	results map[string]CommandBodyResult
	errs    map[string]error
}

func (f *fakeExecutor) ExecuteReference(ctx context.Context, request CommandRef) (CommandBodyResult, error) {
	if err := ctx.Err(); err != nil {
		return CommandBodyResult{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, request)
	if err := f.errs[request.CommandName]; err != nil {
		return CommandBodyResult{}, err
	}
	result, ok := f.results[request.CommandName]
	if !ok {
		return CommandBodyResult{Error: true, Message: "Command does not exist", Status: 400, Type: "command_not_found"}, nil
	}
	return result, nil
}

type fakeCommandStore struct {
	mu            sync.Mutex
	doc           *CommandDocument
	lookupFailure *CommandBodyResult
	loadErr       error
	acquireSeq    []bool
	acquireErr    error
	acquireCalls  []struct {
		key      string
		duration time.Duration
	}
	keywordEnabled  bool
	keywordCount    int
	keywordFound    bool
	keywordErr      error
	savedKeyword    []int
	savedKeywordErr error
	savedCommand    []int
}

func (s *fakeCommandStore) LoadCommand(ctx context.Context, channelID, command string) (*CommandDocument, *CommandBodyResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.doc, s.lookupFailure, s.loadErr
}

func (s *fakeCommandStore) AcquireCooldown(ctx context.Context, key string, duration time.Duration) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.acquireCalls = append(s.acquireCalls, struct {
		key      string
		duration time.Duration
	}{key, duration})
	if s.acquireErr != nil {
		return false, s.acquireErr
	}
	if len(s.acquireSeq) == 0 {
		return true, nil
	}
	value := s.acquireSeq[0]
	s.acquireSeq = s.acquireSeq[1:]
	return value, nil
}

func (s *fakeCommandStore) KeywordState(ctx context.Context, channelID, id string) (bool, int, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.keywordEnabled, s.keywordCount, s.keywordFound, s.keywordErr
}

func (s *fakeCommandStore) SaveKeywordCount(ctx context.Context, channelID, id string, count int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.savedKeyword = append(s.savedKeyword, count)
	return s.savedKeywordErr
}

func (s *fakeCommandStore) SaveCommandCount(ctx context.Context, channelID, command string, count int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.savedCommand = append(s.savedCommand, count)
	return nil
}

type fakeRenderer struct {
	mu      sync.Mutex
	inputs  []CommandRenderInput
	results []CommandRenderResult
	err     error
}

func (r *fakeRenderer) RenderCommand(ctx context.Context, input CommandRenderInput) (CommandRenderResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.inputs = append(r.inputs, input)
	if r.err != nil {
		return CommandRenderResult{}, r.err
	}
	if len(r.results) == 0 {
		return CommandRenderResult{ParsedText: "rendered"}, nil
	}
	result := r.results[0]
	r.results = r.results[1:]
	return result, nil
}

func TestDefaultReferenceExecutorSemantics(t *testing.T) {
	renderer := &fakeRenderer{results: []CommandRenderResult{
		{ParsedText: "first", Count: 1, CountModified: true},
		{ParsedText: "second", Count: 2, CountModified: true},
	}}
	store := &fakeCommandStore{
		doc: &CommandDocument{
			ID: "cmd1", Name: "Alias", Cmd: "a", Message: "A body", Enabled: true,
			Activation: "command", Cooldown: 30, Count: 1, UserLevel: 1,
		},
		acquireSeq: []bool{true, false},
	}
	accounts := fakeAccounts{accounts: map[string]*AccountInfo{"123": {ID: "123", Name: "Streamer", PlanTier: PlanFree}}}
	executor := &DefaultReferenceExecutor{Renderer: renderer, Commands: store, Accounts: accounts}
	auth := CommandExecutionAuthorization{Origin: "authored", Identity: CreateBroadcasterIdentity()}
	request := CommandRef{ChannelID: "123", CommandName: "a", Argument: "hi", Authorization: auth}

	result, err := executor.ExecuteReference(context.Background(), request)
	if err != nil || result.Error || result.Message != "first" || !result.CountModified {
		t.Fatalf("first ref = %#v err=%v", result, err)
	}
	if len(store.acquireCalls) != 1 || store.acquireCalls[0].key != "command:execution:cooldown:123:a" ||
		store.acquireCalls[0].duration != 30*time.Second {
		t.Fatalf("cooldown calls = %#v", store.acquireCalls)
	}
	if len(store.savedCommand) != 1 || store.savedCommand[0] != 1 {
		t.Fatalf("saved command = %#v", store.savedCommand)
	}
	if len(renderer.inputs) != 1 || renderer.inputs[0].Command.ID != "cmd1" ||
		renderer.inputs[0].ExecutionName != "a" {
		t.Fatalf("render input = %#v", renderer.inputs)
	}

	result, err = executor.ExecuteReference(context.Background(), request)
	if err != nil || !result.Error || result.Type != "command_cooldown" || result.Status != 429 {
		t.Fatalf("cooldown ref = %#v err=%v", result, err)
	}

	// Disabled command stops before permission/render.
	store.doc.Enabled = false
	result, err = executor.ExecuteReference(context.Background(), request)
	if err != nil || !result.Error || result.Type != "command_disabled" {
		t.Fatalf("disabled = %#v err=%v", result, err)
	}

	// Permission is enforced for llm/chat, skipped for authored.
	store.doc.Enabled = true
	store.doc.Cooldown = 0
	store.doc.UserLevel = 7
	viewer := CommandExecutionAuthorization{Origin: "chat", Identity: CreateUserIdentity(1, nil, "42", "viewer")}
	result, err = executor.ExecuteReference(context.Background(), CommandRef{ChannelID: "123", CommandName: "a", Authorization: viewer})
	if err != nil || !result.Error || result.Type != "permission_denied" || result.Status != 403 {
		t.Fatalf("permission = %#v err=%v", result, err)
	}
	mod := CommandExecutionAuthorization{Origin: "chat", Identity: CreateUserIdentity(7, []string{"mod"}, "42", "viewer")}
	result, err = executor.ExecuteReference(context.Background(), CommandRef{ChannelID: "123", CommandName: "a", Authorization: mod})
	if err != nil || result.Error || result.Message != "second" {
		t.Fatalf("mod allowed = %#v err=%v", result, err)
	}

	// Tag permission expression and invalid-expression fail-closed.
	store.doc.UserLevel = 0
	store.doc.PermissionExpression = map[string]any{"role": "vip"}
	store.acquireSeq = []bool{true}
	result, err = executor.ExecuteReference(context.Background(), CommandRef{ChannelID: "123", CommandName: "a", Authorization: viewer})
	if err != nil || !result.Error || result.Type != "permission_denied" {
		t.Fatalf("vip role denied = %#v err=%v", result, err)
	}
	vip := CommandExecutionAuthorization{Origin: "chat", Identity: CreateUserIdentity(5, []string{"vip"}, "42", "viewer")}
	renderer.results = append(renderer.results, CommandRenderResult{ParsedText: "vip"})
	result, err = executor.ExecuteReference(context.Background(), CommandRef{ChannelID: "123", CommandName: "a", Authorization: vip})
	if err != nil || result.Error || result.Message != "vip" {
		t.Fatalf("vip allowed = %#v err=%v", result, err)
	}
	store.doc.PermissionExpression = map[string]any{"bogus": true}
	result, err = executor.ExecuteReference(context.Background(), CommandRef{ChannelID: "123", CommandName: "a", Authorization: CommandExecutionAuthorization{Origin: "authored", Identity: CreateBroadcasterIdentity()}})
	if err != nil || result.Error {
		t.Fatalf("authored should bypass command policy = %#v err=%v", result, err)
	}

	// Keyword minimum cooldown and keyword count persistence.
	store.doc.PermissionExpression = nil
	store.doc.Activation = "keyword"
	store.doc.ID = "kw1"
	store.doc.Cooldown = 0
	store.keywordEnabled = true
	store.keywordFound = true
	store.keywordCount = 4
	store.acquireSeq = []bool{true}
	store.acquireCalls = nil
	renderer.results = append(renderer.results, CommandRenderResult{ParsedText: "kw", Count: 5, CountModified: true})
	channelEffect := ScopeEffect(NewTwitchEffectContext(TwitchEffectInput{
		ChannelID: "123",
		Origin:    EffectOrigin{Kind: "chat-command", ID: "m1", OccurredAt: "2026-01-02T03:04:05Z"},
		Actor:     EffectActor{UserID: "42", DisplayName: "Viewer"},
	}), "123", "command:parent")
	result, err = executor.ExecuteReference(context.Background(), CommandRef{
		ChannelID: "123", CommandName: "keyword", Authorization: auth,
		EffectContext: channelEffect,
	})
	if err != nil || result.Error || result.Message != "kw" {
		t.Fatalf("keyword = %#v err=%v", result, err)
	}
	if len(store.acquireCalls) != 1 || store.acquireCalls[0].key != "command:execution:cooldown:123:keyword:kw1" ||
		store.acquireCalls[0].duration != 5*time.Second {
		t.Fatalf("keyword cooldown = %#v", store.acquireCalls)
	}
	if len(store.savedKeyword) != 1 || store.savedKeyword[0] != 5 {
		t.Fatalf("keyword count = %#v", store.savedKeyword)
	}
	kwInput := renderer.inputs[len(renderer.inputs)-1]
	if kwInput.EffectContext == nil || len(kwInput.EffectContext.state.path) < 2 ||
		kwInput.EffectContext.state.path[len(kwInput.EffectContext.state.path)-1] != "command:kw1" {
		t.Fatalf("keyword effect scope = %#v", kwInput.EffectContext)
	}

	// LLM authorization does not carry effect authority.
	store.doc.Activation = "command"
	store.doc.UserLevel = 0
	store.doc.Cooldown = 0
	renderer.results = append(renderer.results, CommandRenderResult{ParsedText: "llm"})
	llm := CommandExecutionAuthorization{Origin: "llm", Identity: CreateUserIdentity(1, nil, "42", "viewer")}
	result, err = executor.ExecuteReference(context.Background(), CommandRef{
		ChannelID: "123", CommandName: "a", Authorization: llm, EffectContext: channelEffect,
	})
	if err != nil || result.Error {
		t.Fatalf("llm = %#v err=%v", result, err)
	}
	llmInput := renderer.inputs[len(renderer.inputs)-1]
	if llmInput.EffectContext != nil {
		t.Fatalf("llm effect = %#v", llmInput.EffectContext)
	}

	// Lookup failure and renderer errors.
	store.lookupFailure = &CommandBodyResult{Error: true, Message: "Command does not exist", Status: 400, Type: "command_not_found"}
	result, err = executor.ExecuteReference(context.Background(), request)
	if err != nil || !result.Error || result.Type != "command_not_found" {
		t.Fatalf("lookup failure = %#v err=%v", result, err)
	}
	store.lookupFailure = nil
	renderer.err = context.DeadlineExceeded
	if _, err := executor.ExecuteReference(context.Background(), request); err == nil {
		t.Fatal("renderer error swallowed")
	}
}

func TestEngineReferencedCommandRecursion(t *testing.T) {
	store := newMemStore()
	registry := testRegistry(t)
	accounts := fakeAccounts{accounts: map[string]*AccountInfo{"123": {ID: "123", Name: "Streamer", PlanTier: PlanPro}}}
	engine, err := NewEngine(&platform.Env{}, Deps{Store: store, Registry: registry, Accounts: accounts})
	if err != nil {
		t.Fatal(err)
	}
	commandStore := &fakeCommandStore{doc: &CommandDocument{
		ID: "cmd2", Name: "Other", Cmd: "other", Message: "Other says $(upper &p1)",
		Enabled: true, Activation: "command", Cooldown: 0, Count: 0, UserLevel: 0,
	}}
	sender := &fakeSender{}
	delivery := &DefaultDelivery{
		Sender:   sender,
		Activity: &fakeActivity{},
		Clock:    newFakeClock(),
		Executor: &DefaultReferenceExecutor{Renderer: engine, Commands: commandStore, Accounts: accounts},
	}
	engine.delivery = delivery
	result, err := engine.Execute(context.Background(), Request{
		Mode:   ModeExecute,
		Source: "Root #(other hello)",
		Context: ContextSpec{
			ChannelID: "123",
			EventData: map[string]any{
				"chatter_user_id": "42", "chatter_user_login": "viewer", "chatter_user_name": "Viewer",
			},
		},
		Delivery: DeliveryOptions{ChatEnabled: true, Origin: "command"},
	})
	if err != nil || result.Delivery.Error || len(sender.calls) != 2 ||
		sender.calls[0].text != "Root" || sender.calls[1].text != "Other says HELLO" {
		t.Fatalf("recursion = %#v sender=%#v err=%v", result, sender.calls, err)
	}
}

func TestTimerSchedulingAndLimits(t *testing.T) {
	registry := testRegistry(t)
	var timerBodyEffects int
	if err := registry.Register("effect", func(_ context.Context, _ *Call, _ []Value) (Value, error) {
		timerBodyEffects++
		return "EFFECT", nil
	}, FunctionMeta{Description: "effect", Syntax: "effect", Category: "test"}); err != nil {
		t.Fatal(err)
	}
	clock := newFakeClock()
	accounts := fakeAccounts{accounts: map[string]*AccountInfo{"123": {ID: "123", Name: "Streamer", PlanTier: PlanPro}}}
	var scheduled []AstTimerJob
	var payloads [][]byte
	scheduler := func(ctx context.Context, job AstTimerJob, payload []byte) error {
		scheduled = append(scheduled, job)
		payloads = append(payloads, append([]byte(nil), payload...))
		return nil
	}
	delivery := &recordingDelivery{}
	engine, err := NewEngine(&platform.Env{Clock: clock}, Deps{
		Store: newMemStore(), Registry: registry, Accounts: accounts, Delivery: delivery, Clock: clock, TimerScheduler: scheduler,
	})
	if err != nil {
		t.Fatal(err)
	}
	level10 := 10
	effect := scopedTestEffect()
	result, err := engine.Execute(context.Background(), Request{
		Mode:   ModeRender,
		Source: `$(timer 5 hi $(effect))`,
		Context: ContextSpec{
			ChannelID: "123", ScopeType: "timer", ScopeName: "t", UserLevel: &level10,
			EffectContext: effect,
			EventData:     map[string]any{"chatter_user_id": "123", "chatter_user_login": "streamer"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.ParsedText != "" || timerBodyEffects != 0 {
		t.Fatalf("timer result = %q effects=%d", result.ParsedText, timerBodyEffects)
	}
	if len(scheduled) != 1 {
		t.Fatalf("scheduled = %d", len(scheduled))
	}
	job := scheduled[0]
	if job.Version != 1 || job.ID == "" || job.DueAt != clock.Now().UnixMilli()+5000 ||
		job.ExpiresAt != job.DueAt+TimerGraceMs {
		t.Fatalf("job envelope = %#v now=%d", job, clock.Now().UnixMilli())
	}
	if job.Context.BroadcasterID != "123" || job.Context.TimerDepth != 1 {
		t.Fatalf("job context = %#v", job.Context)
	}
	if job.Body == nil || len(job.Body.Children) != 2 {
		t.Fatalf("job body = %#v", job.Body)
	}
	if _, ok := job.Body.Children[1].(*FunctionNode); !ok {
		t.Fatalf("nested body child = %T", job.Body.Children[1])
	}
	payload := string(payloads[0])
	if strings.Contains(payload, "effectContext") || strings.Contains(payload, "EFFECT") {
		t.Fatalf("timer payload leaked effect or evaluated body: %s", payload)
	}
	var decoded map[string]any
	if err := json.Unmarshal(payloads[0], &decoded); err != nil {
		t.Fatal(err)
	}
	var roundTrip AstTimerJob
	if err := json.Unmarshal(payloads[0], &roundTrip); err != nil {
		t.Fatalf("timer job round-trip: %v", err)
	}
	if roundTrip.Body == nil || len(roundTrip.Body.Children) != 2 {
		t.Fatalf("round-trip body = %#v", roundTrip.Body)
	}

	// Duration expression can read variables.
	scheduled = nil
	result, err = engine.Execute(context.Background(), Request{
		Mode:    ModeRender,
		Source:  `$(timer %(seconds) "Time is up!")`,
		Context: ContextSpec{ChannelID: "123", Variables: map[string]string{"seconds": "300"}},
	})
	if err != nil || result.ParsedText != "" || len(scheduled) != 1 || scheduled[0].DueAt != clock.Now().UnixMilli()+300000 {
		t.Fatalf("computed timer = %q %#v %v", result.ParsedText, scheduled, err)
	}

	// Validation failures do not schedule.
	for _, tc := range []struct {
		source  string
		context ContextSpec
		want    string
	}{
		{`$(timer)`, ContextSpec{ChannelID: "123"}, "timer: usage: $(timer seconds message_and_actions)"},
		{`$(timer 300)`, ContextSpec{ChannelID: "123"}, "timer: usage: $(timer seconds message_and_actions)"},
		{`$(timer 0 hi)`, ContextSpec{ChannelID: "123"}, "timer: seconds must be between 1 and 604800"},
		{`$(timer 604801 hi)`, ContextSpec{ChannelID: "123"}, "timer: seconds must be between 1 and 604800"},
		{`$(timer 5 hi)`, ContextSpec{ChannelID: "123", RefState: &RefState{TimerDepth: MaxTimerDepth}}, "timer: maximum nested timer depth reached"},
		{`$(timer 5 hi)`, ContextSpec{ChannelID: "", Platform: "twitch"}, "timer: requires a Twitch channel"},
		{`$(timer 5 hi)`, ContextSpec{ChannelID: "123", Platform: "youtube"}, "timer: requires a Twitch channel"},
	} {
		scheduled = nil
		result, err := engine.Execute(context.Background(), Request{Mode: ModeRender, Source: tc.source, Context: tc.context})
		if err != nil {
			t.Fatalf("%s error = %v", tc.source, err)
		}
		if result.ParsedText != tc.want || len(scheduled) != 0 {
			t.Fatalf("%s = %q scheduled=%d, want %q", tc.source, result.ParsedText, len(scheduled), tc.want)
		}
	}
}

func TestWidgetSignalAndGoalProvenanceAcceptance(t *testing.T) {
	registry := NewRegistry()
	var signalKeys []string
	var signalNames []string
	if err := registry.Register("widget.signal", func(_ context.Context, call *Call, args []Value) (Value, error) {
		ctx := call.Context
		if ctx.EnforceFunctionPermissions || ctx.Authorization == nil || ctx.Authorization.Origin != "authored" ||
			ctx.TimerDepth > 0 || ctx.Platform != "twitch" {
			return "Error: widget_signal_context_required", nil
		}
		name := ""
		if len(args) > 0 {
			name = strings.TrimSpace(jsString(args[0]))
		}
		signal, status := NextWidgetSignal(ctx.EffectContext, ctx.BroadcasterID)
		if status != "" {
			return "Error: widget_signal_context_required", nil
		}
		signalKeys = append(signalKeys, signal.ActionKey)
		signalNames = append(signalNames, name)
		return "", nil
	}, FunctionMeta{Description: "signal", Syntax: "widget.signal name", Category: "test"}); err != nil {
		t.Fatal(err)
	}
	var goalKeys []string
	if err := registry.Register("goal.add", func(_ context.Context, call *Call, _ []Value) (Value, error) {
		ctx := call.Context
		if ctx.Authorization == nil || ctx.Authorization.Origin == "llm" || ctx.Platform != "twitch" {
			return "Error: goal_permission_required", nil
		}
		contribution, ok := NextGoalContribution(ctx.EffectContext, ctx.BroadcasterID)
		if !ok {
			return "Error: goal_permission_required", nil
		}
		goalKeys = append(goalKeys, contribution.ActionKey)
		return "", nil
	}, FunctionMeta{Description: "goal", Syntax: "goal.add", Category: "test"}); err != nil {
		t.Fatal(err)
	}
	accounts := fakeAccounts{accounts: map[string]*AccountInfo{"123": {ID: "123", Name: "Streamer", PlanTier: PlanPro}}}
	engine, err := NewEngine(&platform.Env{}, Deps{Store: newMemStore(), Registry: registry, Accounts: accounts, Delivery: &recordingDelivery{}})
	if err != nil {
		t.Fatal(err)
	}
	ingress := func() *EffectContext {
		return ScopeEffect(NewTwitchEffectContext(TwitchEffectInput{
			ChannelID: "12345",
			Origin:    EffectOrigin{Kind: "twitch-event", ID: "event-1", OccurredAt: "2026-01-02T03:04:05Z"},
			Actor:     EffectActor{UserID: "42", DisplayName: "Viewer"},
		}), "12345", "eventsub:cfg1:channel.follow")
	}
	level10 := 10
	for i := 0; i < 2; i++ {
		result, err := engine.Execute(context.Background(), Request{
			Mode:   ModeRender,
			Source: `$(widget.signal hype)`,
			Context: ContextSpec{
				ChannelID: "12345", EffectContext: ingress(), UserLevel: &level10,
				EventData: map[string]any{"broadcaster_user_id": "12345"},
			},
		})
		if err != nil || result.ParsedText != "" {
			t.Fatalf("signal run %d = %q err=%v", i, result.ParsedText, err)
		}
	}
	if len(signalKeys) != 2 || signalKeys[0] != signalKeys[1] ||
		!strings.HasPrefix(signalKeys[0], "signal:v1:") || signalNames[0] != "hype" {
		t.Fatalf("signal keys = %#v names=%#v", signalKeys, signalNames)
	}
	// Timer context has no effect authority and is rejected by the function gate.
	result, err := engine.Execute(context.Background(), Request{
		Mode:    ModeRender,
		Source:  `$(widget.signal hype)`,
		Context: ContextSpec{ChannelID: "12345", RefState: &RefState{TimerDepth: 1}, UserLevel: &level10},
	})
	if err != nil || result.ParsedText != "Error: widget_signal_context_required" {
		t.Fatalf("timer widget = %q err=%v", result.ParsedText, err)
	}
	// goal.add without provenance returns the baseline permission error.
	result, err = engine.Execute(context.Background(), Request{
		Mode:    ModeRender,
		Source:  `$(goal.add sticker 3)`,
		Context: ContextSpec{ChannelID: "12345", ScopeType: "command", ScopeName: "cmd", UserLevel: &level10},
	})
	if err != nil || result.ParsedText != "Error: goal_permission_required" {
		t.Fatalf("goal without provenance = %q err=%v", result.ParsedText, err)
	}
	result, err = engine.Execute(context.Background(), Request{
		Mode:    ModeRender,
		Source:  `$(goal.add sticker 3)`,
		Context: ContextSpec{ChannelID: "12345", EffectContext: ingress(), UserLevel: &level10},
	})
	if err != nil || result.ParsedText != "" || len(goalKeys) != 1 || !strings.HasPrefix(goalKeys[0], "goal:v1:") {
		t.Fatalf("goal with provenance = %q keys=%#v err=%v", result.ParsedText, goalKeys, err)
	}
}

func TestDefaultDeliveryUsesJavaScriptTrimForOuterMessages(t *testing.T) {
	// JavaScript trim removes U+FEFF and NBSP, so a whitespace-only timer
	// message must not attempt a send or write a bot_message row.
	sender := &fakeSender{}
	activity := &fakeActivity{}
	delivery := &DefaultDelivery{Sender: sender, Activity: activity, Clock: newFakeClock()}
	result, err := delivery.Deliver(context.Background(), "123", DeliveryMessage{ParsedText: " \t\uFEFF \u00A0"}, DeliveryOptions{ChatEnabled: true, Origin: "timer"})
	if err != nil || result.Error || result.Attempted || result.Sent != 0 {
		t.Fatalf("whitespace-only delivery = %#v err=%v", result, err)
	}
	if len(sender.calls) != 0 || len(activity.inputs) != 0 {
		t.Fatalf("whitespace-only delivery sent/reported: calls=%#v activity=%#v", sender.calls, activity.inputs)
	}

	// Leading/trailing JS whitespace is trimmed from the sent and recorded text.
	sender = &fakeSender{}
	activity = &fakeActivity{}
	delivery = &DefaultDelivery{Sender: sender, Activity: activity, Clock: newFakeClock()}
	result, err = delivery.Deliver(context.Background(), "123", DeliveryMessage{ParsedText: "\uFEFF hola ñ😀 \u00A0"}, DeliveryOptions{ChatEnabled: true, Origin: "timer"})
	if err != nil || result.Error || !result.Attempted || result.Sent != 1 {
		t.Fatalf("trimmed delivery = %#v err=%v", result, err)
	}
	if len(sender.calls) != 1 || sender.calls[0].text != "hola ñ😀" {
		t.Fatalf("trimmed sender calls = %#v", sender.calls)
	}
	if len(activity.inputs) != 1 || activity.inputs[0].Text != "hola ñ😀" {
		t.Fatalf("trimmed activity = %#v", activity.inputs)
	}

	// U+0085 NEL is kept by JavaScript trim and must still be sent.
	sender = &fakeSender{}
	activity = &fakeActivity{}
	delivery = &DefaultDelivery{Sender: sender, Activity: activity, Clock: newFakeClock()}
	result, err = delivery.Deliver(context.Background(), "123", DeliveryMessage{ParsedText: "\u0085"}, DeliveryOptions{ChatEnabled: true, Origin: "timer"})
	if err != nil || result.Error || !result.Attempted || result.Sent != 1 {
		t.Fatalf("NEL delivery = %#v err=%v", result, err)
	}
	if len(sender.calls) != 1 || sender.calls[0].text != "\u0085" {
		t.Fatalf("NEL sender calls = %#v", sender.calls)
	}
	if len(activity.inputs) != 1 || activity.inputs[0].Text != "\u0085" {
		t.Fatalf("NEL activity = %#v", activity.inputs)
	}
}

func TestDefaultChatSenderMapsMissingAppTokenToNoToken(t *testing.T) {
	twitch := &fakeTwitch{err: &twitchint.AuthError{Kind: platform.TwitchAuthApp, Status: 500, Message: "Failed to get Twitch app token"}}
	env := &platform.Env{Twitch: twitch}
	sender := &DefaultChatSender{Env: env}
	result, err := sender.SendChat(context.Background(), "123", "hola ñ😀", DeliveryOptions{Origin: "timer"})
	if err != nil || !result.Error || result.Outcome != "no_token" ||
		result.Message != "Failed to get Twitch app token" || result.Status != 500 || result.Type != "error" {
		t.Fatalf("no_token result = %#v err=%v", result, err)
	}

	activity := &fakeActivity{}
	delivery := &DefaultDelivery{Env: env, Sender: sender, Activity: activity, Clock: newFakeClock()}
	delivered, err := delivery.Deliver(context.Background(), "123", DeliveryMessage{ParsedText: "\uFEFF hola ñ😀 \u00A0"}, DeliveryOptions{ChatEnabled: true, Origin: "timer"})
	if err != nil || !delivered.Error || !delivered.Attempted || delivered.Sent != 0 ||
		delivered.Message != "Failed to get Twitch app token" {
		t.Fatalf("delivery = %#v err=%v", delivered, err)
	}
	if len(activity.inputs) != 1 {
		t.Fatalf("activity = %#v", activity.inputs)
	}
	row := BuildActivityRow(activity.inputs[0], newFakeClock().Now())
	if row == nil || row["kind"] != "bot_message" || row["name"] != "timer" ||
		row["outcome"] != "failed" || row["reason"] != "no_token" || row["text"] != "hola ñ😀" ||
		row["ref"] != "" || row["actorID"] != "" || row["actorLogin"] != "" || row["actorName"] != "" {
		t.Fatalf("no_token activity row = %#v", row)
	}
	data, ok := row["data"].(map[string]any)
	if !ok || len(data) != 1 || data["origin"] != "timer" {
		t.Fatalf("no_token activity data = %#v", row["data"])
	}

	nilSender := &DefaultChatSender{Env: &platform.Env{}}
	nilResult, nilErr := nilSender.SendChat(context.Background(), "123", "hola", DeliveryOptions{})
	if nilErr != nil || !nilResult.Error || nilResult.Outcome != "no_token" ||
		nilResult.Message != "Failed to get Twitch app token" || nilResult.Status != 500 || nilResult.Type != "error" {
		t.Fatalf("nil twitch result = %#v err=%v", nilResult, nilErr)
	}
}

func TestDefaultChatSenderAndActivityRow(t *testing.T) {
	twitch := &fakeTwitch{response: platform.HelixResponse{
		Status: 200,
		Body:   []byte(`{"data":[{"is_sent":true,"message_id":"msg-1"}]}`),
	}}
	sender := &DefaultChatSender{Env: &platform.Env{Twitch: twitch}}
	result, err := sender.SendChat(context.Background(), "123", "hello", DeliveryOptions{})
	if err != nil || result.Error || result.Outcome != "sent" || result.MessageID != "msg-1" {
		t.Fatalf("send success = %#v err=%v", result, err)
	}
	if len(twitch.requests) != 1 {
		t.Fatalf("requests = %#v", twitch.requests)
	}
	req := twitch.requests[0]
	if req.method != "POST" || req.path != "chat/messages" || req.auth.Kind != platform.TwitchAuthApp {
		t.Fatalf("request = %#v", req)
	}
	body := req.body.(map[string]any)
	if body["broadcaster_id"] != "123" || body["sender_id"] != "698614112" ||
		body["message"] != "hello" || body["for_source_only"] != true {
		t.Fatalf("body = %#v", body)
	}

	twitch.response = platform.HelixResponse{
		Status: 200,
		Body:   []byte(`{"data":[{"is_sent":false,"message_id":"msg-2","drop_reason":{"message":"held"}}]}`),
	}
	result, err = sender.SendChat(context.Background(), "123", "hello", DeliveryOptions{})
	if err != nil || !result.Error || result.Outcome != "held" || result.Type != "held_for_moderation" ||
		result.MessageID != "msg-2" || result.TwitchMessage != "held" {
		t.Fatalf("held = %#v err=%v", result, err)
	}

	twitch.response = platform.HelixResponse{Status: 429, Body: []byte(`{"error":"rate_limit","message":"slow down"}`)}
	result, err = sender.SendChat(context.Background(), "123", "hello", DeliveryOptions{})
	if err != nil || !result.Error || result.Outcome != "rejected" || result.Status != 429 ||
		result.Message != "slow down" || result.Type != "rate_limit" {
		t.Fatalf("rejected = %#v err=%v", result, err)
	}

	twitch.response = platform.HelixResponse{Status: 200, Body: []byte(`not-json`)}
	result, err = sender.SendChat(context.Background(), "123", "hello", DeliveryOptions{})
	if err != nil || !result.Error || result.Outcome != "exception" {
		t.Fatalf("exception = %#v err=%v", result, err)
	}

	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	at := now.Add(-time.Second)
	row := BuildActivityRow(ActivityInput{
		Kind:       "command",
		Name:       "!!long!",
		ChannelID:  "123",
		Outcome:    "failed",
		Reason:     "error",
		Actor:      Actor{ID: "42", Login: "Viewer", Name: "Viewer"},
		Text:       "secret token=abcdefghij and a@b.com",
		Ref:        "msg-1",
		DurationMs: 25,
		Data:       map[string]any{"trigger": "reference", "empty": nil, "bad": math.NaN()},
		At:         at,
		Service:    "cron",
	}, now)
	if row == nil {
		t.Fatal("activity row nil")
	}
	if row["_id"] == "" || row["kind"] != "command" || row["outcome"] != "failed" ||
		row["actorLogin"] != "viewer" || row["ref"] != "msg-1" ||
		row["expiresAt"].(time.Time) != at.Add(30*24*time.Hour) {
		t.Fatalf("row = %#v", row)
	}
	text := row["text"].(string)
	if strings.Contains(text, "token=abcdefghij") || strings.Contains(text, "a@b.com") {
		t.Fatalf("activity text not scrubbed: %q", text)
	}
	data := row["data"].(map[string]any)
	if _, ok := data["bad"]; ok {
		t.Fatalf("NaN data kept: %#v", data)
	}
	if _, ok := data["empty"]; !ok {
		t.Fatalf("null data dropped: %#v", data)
	}
	dedupe := BuildActivityRow(ActivityInput{
		Kind: "command", Name: "!x", ChannelID: "123", Outcome: "ok", DedupeKey: "same", At: at,
	}, now)
	dedupe2 := BuildActivityRow(ActivityInput{
		Kind: "command", Name: "!x", ChannelID: "123", Outcome: "ok", DedupeKey: "same", At: at,
	}, now)
	if dedupe["_id"] != dedupe2["_id"] || len(dedupe["_id"].(string)) != 40 {
		t.Fatalf("dedupe ids = %v %v", dedupe["_id"], dedupe2["_id"])
	}
	if BuildActivityRow(ActivityInput{Kind: "bad", Name: "x"}, now) != nil {
		t.Fatal("invalid kind row kept")
	}
	if BuildActivityRow(ActivityInput{Kind: "command", Name: "   "}, now) != nil {
		t.Fatal("empty name row kept")
	}
	if BuildActivityRow(ActivityInput{Kind: "command", Name: " \uFEFF \u00A0"}, now) != nil {
		t.Fatal("JavaScript-whitespace name row kept")
	}
	if trimmed := BuildActivityRow(ActivityInput{Kind: "system", Name: "\uFEFF boot \u00A0"}, now); trimmed == nil || trimmed["name"] != "boot" {
		t.Fatalf("JavaScript trim row = %#v", trimmed)
	}
	if nel := BuildActivityRow(ActivityInput{Kind: "system", Name: "\u0085boot\u0085"}, now); nel == nil || nel["name"] != "\u0085boot\u0085" {
		t.Fatalf("NEL name row = %#v", nel)
	}
}
