package widgets

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

type serviceHarness struct {
	client   *Client
	store    *fakeStore
	polls    *fakePollSource
	renderer *fakeRenderer
	rng      *testRandom
	clock    *testClock
}

func newServiceHarness(now int64) *serviceHarness {
	store := newFakeStore()
	polls := &fakePollSource{}
	renderer := &fakeRenderer{}
	rng := &testRandom{}
	clock := newTestClock(now)
	client := newClientWithDeps(&platform.Env{}, store, polls, renderer, rng, clock)
	return &serviceHarness{client: client, store: store, polls: polls, renderer: renderer, rng: rng, clock: clock}
}

func jsonStringForTest(t *testing.T, value string) string {
	t.Helper()
	encoded, err := wire.MarshalJSON(value)
	if err != nil {
		t.Fatalf("marshal JSON string: %v", err)
	}
	return string(encoded)
}

func activePollData(title string) *PollData {
	choices := make([]PollChoice, 0, 5)
	for index := 1; index <= 5; index++ {
		choices = append(choices, PollChoice{ID: "c" + string(rune('0'+index)), Title: "Card " + string(rune('0'+index))})
	}
	return &PollData{ID: "poll-1", Title: title, Status: "ACTIVE", Choices: choices, ChannelID: "123", Channel: "canal"}
}

func pollingState(t *testing.T) State {
	t.Helper()
	state := Initial()
	state.Config = configWith(t, state.Config, map[string]any{"spinSeconds": 1})
	if err := Start(&state, 1000, nil); err != nil {
		t.Fatal(err)
	}
	state.Run.Cards = []int{0, 1, 2, 3, 4}
	state.Run.ChoiceIDs = []string{"c1", "c2", "c3", "c4", "c5"}
	state.Run.PollID = ptrString("poll-1")
	state.Run.PollTitle = "Elige carta ñ😀"
	state.Phase = PhasePolling
	state.NextAt = ptrInt64(1000)
	return state
}

func TestPollLaunchCreateFlowAndPollingAdvance(t *testing.T) {
	h := newServiceHarness(1000)
	state := Initial()
	state.Config = configWith(t, state.Config, map[string]any{
		"pollSeconds": 15, "jokerChance": 100, "jokerPointsPerVote": 40,
	})
	h.rng.uuids = []string{"run-1234-5678-9abc-def012345678"}
	if err := Start(&state, 1000, nil); err != nil {
		t.Fatal(err)
	}
	draw := state.Run.Draw
	state.Phase = PhaseCharacterResult
	state.Run.CharacterID = ptrString(draw.ItemID)
	state.NextAt = ptrInt64(0)
	h.store.premium["123"] = true
	h.store.put("123", &Stored{Revision: 0, State: state, DueAt: ptrInt64(0)})
	poll := activePollData(state.Run.PollTitle)
	h.polls.responses = []PollResult{{Error: true, Message: "Poll not found"}, {Data: poll}}
	h.renderer.parsed = ""

	result, err := h.client.SettleDue(context.Background())
	if err != nil {
		t.Fatalf("SettleDue: %v", err)
	}
	if result.Events != 1 || !result.More {
		t.Fatalf("settle result = %+v", result)
	}
	expectedSource := `$(start.poll "` + jsonStringForTest(t, state.Run.PollTitle+";Card 1/Card 2/Card 3/Card 4/Card 5;15;40") + `")`
	_ = expectedSource
	expected := "$(start.poll " + jsonStringForTest(t, state.Run.PollTitle+";Card 1/Card 2/Card 3/Card 4/Card 5;15;40") + ")"
	if h.renderer.calls != 1 || h.renderer.sources[0] != expected {
		t.Fatalf("renderer source = %q want %q", h.renderer.sources, expected)
	}
	spec := h.renderer.specs[0]
	if spec.ChannelID != "123" || spec.ScopeType != "widgets" || spec.ScopeName != "dbd-killer-challenge" ||
		spec.UserPlan != "pro" || spec.UserLevel != 10 || !spec.LiteralArguments {
		t.Fatalf("renderer spec = %+v", spec)
	}
	if h.polls.calls != 2 || h.polls.channels[0] != "123" || h.polls.channels[1] != "123" ||
		h.polls.pollIDs[0] != nil || h.polls.pollIDs[1] != nil {
		t.Fatalf("poll calls = %d channels=%v ids=%v", h.polls.calls, h.polls.channels, h.polls.pollIDs)
	}
	doc := h.store.doc("123")
	if doc.Revision != 1 || doc.State.Phase != PhasePolling || doc.State.Run.PollID == nil || *doc.State.Run.PollID != "poll-1" ||
		len(doc.State.Run.ChoiceIDs) != 5 || doc.State.Run.ChoiceIDs[0] != "c1" || doc.State.Run.PollEndsAt == nil ||
		*doc.State.Run.PollEndsAt != 16000 || doc.State.NextAt == nil || *doc.State.NextAt != 1000 ||
		doc.DueAt == nil || *doc.DueAt != 1000 || doc.State.Run.Error != nil {
		t.Fatalf("polling doc = %+v", doc)
	}
	if doc.State.Run.Joker == nil || !*doc.State.Run.Joker {
		t.Fatalf("joker = %v", doc.State.Run.Joker)
	}

	// Next tick reads the active poll and parks the next 3-second check.
	result, err = h.client.SettleDue(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Events != 1 || result.More {
		t.Fatalf("polling tick result = %+v", result)
	}
	if h.polls.calls != 3 || h.polls.pollIDs[2] == nil || *h.polls.pollIDs[2] != "poll-1" {
		t.Fatalf("polling tick query = calls %d ids %v", h.polls.calls, h.polls.pollIDs)
	}
	doc = h.store.doc("123")
	if doc.Revision != 2 || doc.State.Phase != PhasePolling || doc.State.NextAt == nil || *doc.State.NextAt != 4000 ||
		doc.DueAt == nil || *doc.DueAt != 4000 || len(doc.State.Run.Votes) != 5 || doc.State.Run.Error != nil {
		t.Fatalf("active polling tick doc = %+v", doc)
	}
}

func TestPollLaunchPriceVariants(t *testing.T) {
	cases := []struct {
		name         string
		overrides    map[string]any
		expectedCode string
		joker        bool
	}{
		{"joker", map[string]any{"pollSeconds": 15, "jokerChance": 100, "jokerPointsPerVote": 40}, "40", true},
		{"paid", map[string]any{"pollSeconds": 15, "channelPointsVoting": true, "channelPointsPerVote": 300, "jokerChance": 0}, "300", false},
		{"free", map[string]any{"pollSeconds": 15, "channelPointsVoting": false, "jokerChance": 0}, "0", false},
	}
	for _, testCase := range cases {
		h := newServiceHarness(1000)
		state := Initial()
		state.Config = configWith(t, state.Config, testCase.overrides)
		h.rng.uuids = []string{"run-price-1234-5678-9abc-def012345678"}
		if err := Start(&state, 1000, nil); err != nil {
			t.Fatalf("%s start: %v", testCase.name, err)
		}
		state.Phase = PhaseCharacterResult
		state.Run.CharacterID = ptrString(state.Run.Draw.ItemID)
		state.NextAt = ptrInt64(0)
		h.store.premium["123"] = true
		h.store.put("123", &Stored{Revision: 0, State: state, DueAt: ptrInt64(0)})
		h.polls.responses = []PollResult{{Error: true, Message: "Poll not found"}, {Data: activePollData(state.Run.PollTitle)}}
		if _, err := h.client.SettleDue(context.Background()); err != nil {
			t.Fatalf("%s settle: %v", testCase.name, err)
		}
		if h.renderer.calls != 1 {
			t.Fatalf("%s renderer calls = %d", testCase.name, h.renderer.calls)
		}
		want := "$(start.poll " + jsonStringForTest(t, state.Run.PollTitle+";Card 1/Card 2/Card 3/Card 4/Card 5;15;"+testCase.expectedCode) + ")"
		if h.renderer.sources[0] != want {
			t.Fatalf("%s source = %q want %q", testCase.name, h.renderer.sources[0], want)
		}
		doc := h.store.doc("123")
		if doc.State.Phase != PhasePolling {
			t.Fatalf("%s phase = %s error=%v", testCase.name, doc.State.Phase, doc.State.Run.Error)
		}
		if testCase.joker {
			if doc.State.Run.Joker == nil || !*doc.State.Run.Joker {
				t.Fatalf("%s joker not set", testCase.name)
			}
		} else if doc.State.Run.Joker != nil {
			t.Fatalf("%s unexpected joker %v", testCase.name, *doc.State.Run.Joker)
		}
	}
}

func TestPollLaunchFailuresTruncationAndExistingPoll(t *testing.T) {
	makeState := func(h *serviceHarness) State {
		state := Initial()
		if err := Start(&state, 1000, nil); err != nil {
			t.Fatal(err)
		}
		state.Phase = PhasePollStarting
		state.NextAt = ptrInt64(1000)
		return state
	}
	// Provider error surfaced by AST is stored as poll-error.
	h := newServiceHarness(1000)
	state := makeState(h)
	h.store.premium["123"] = true
	h.store.put("123", &Stored{Revision: 0, State: state, DueAt: ptrInt64(1000)})
	h.polls.responses = []PollResult{{Error: true, Message: "Permiso denegado ñ😀", Status: 403, Type: "permission_error"}}
	h.renderer.parsed = "Error starting poll: Permiso denegado ñ😀"
	if err := h.client.launchPoll(context.Background(), "123", &state, true); err != nil {
		t.Fatalf("launchPoll: %v", err)
	}
	doc := h.store.doc("123")
	if doc.State.Phase != PhasePollError || doc.State.Run.Error == nil || *doc.State.Run.Error != "Error starting poll: Permiso denegado ñ😀" ||
		doc.State.NextAt != nil || doc.DueAt != nil || doc.Revision != 0 || h.store.savePollCalls != 1 {
		t.Fatalf("poll-error doc = %+v", doc)
	}

	// Renderer Go error is stored, truncated to 300 native runes.
	rendererErr := errors.New("proveedor caído ñ😀")
	h = newServiceHarness(1000)
	state = makeState(h)
	h.store.premium["123"] = true
	h.store.put("123", &Stored{Revision: 0, State: state, DueAt: ptrInt64(1000)})
	h.polls.responses = []PollResult{{Error: true, Message: "Poll not found"}}
	h.renderer.err = rendererErr
	if err := h.client.launchPoll(context.Background(), "123", &state, true); err != nil {
		t.Fatal(err)
	}
	doc = h.store.doc("123")
	if doc.State.Phase != PhasePollError || doc.State.Run.Error == nil || *doc.State.Run.Error != "proveedor caído ñ😀" {
		t.Fatalf("renderer error stored = %+v", doc)
	}

	h = newServiceHarness(1000)
	state = makeState(h)
	h.store.premium["123"] = true
	h.store.put("123", &Stored{Revision: 0, State: state, DueAt: ptrInt64(1000)})
	h.polls.responses = []PollResult{{Error: true, Message: "Poll not found"}}
	h.renderer.parsed = strings.Repeat("ñ", 300) + "😀tail"
	if err := h.client.launchPoll(context.Background(), "123", &state, true); err != nil {
		t.Fatal(err)
	}
	doc = h.store.doc("123")
	if doc.State.Phase != PhasePollError || doc.State.Run.Error == nil {
		t.Fatalf("truncation phase = %s", doc.State.Phase)
	}
	text := *doc.State.Run.Error
	if !utf8.ValidString(text) || utf8.RuneCountInString(text) != 300 || text != strings.Repeat("ñ", 300) {
		t.Fatalf("truncated error = %q (runes=%d)", text, utf8.RuneCountInString(text))
	}

	// Nil renderer fails honestly.
	h = newServiceHarness(1000)
	state = makeState(h)
	h.client.SetSpecialRenderer(nil)
	h.store.premium["123"] = true
	h.store.put("123", &Stored{Revision: 0, State: state, DueAt: ptrInt64(1000)})
	h.polls.responses = []PollResult{{Error: true, Message: "Poll not found"}}
	if err := h.client.launchPoll(context.Background(), "123", &state, true); err != nil {
		t.Fatal(err)
	}
	doc = h.store.doc("123")
	if doc.State.Run.Error == nil || *doc.State.Run.Error != "widgets: AST renderer is not configured" {
		t.Fatalf("nil renderer error = %+v", doc.State.Run.Error)
	}

	// Poll confirmation failure after AST creation.
	h = newServiceHarness(1000)
	state = makeState(h)
	h.store.premium["123"] = true
	h.store.put("123", &Stored{Revision: 0, State: state, DueAt: ptrInt64(1000)})
	h.polls.responses = []PollResult{{Data: &PollData{ID: "x", Title: "wrong", Status: "ACTIVE", Choices: []PollChoice{}}}}
	h.renderer.parsed = ""
	if err := h.client.launchPoll(context.Background(), "123", &state, true); err != nil {
		t.Fatal(err)
	}
	doc = h.store.doc("123")
	if doc.State.Phase != PhasePollError || doc.State.Run.Error == nil || *doc.State.Run.Error != "Could not confirm the widget poll. Check Twitch before retrying." {
		t.Fatalf("confirmation failure = %+v", doc.State.Run.Error)
	}
	if h.renderer.calls != 1 {
		t.Fatalf("confirmation renderer calls = %d", h.renderer.calls)
	}

	// Existing matching poll skips AST creation entirely.
	h = newServiceHarness(1000)
	state = makeState(h)
	h.store.premium["123"] = true
	h.store.put("123", &Stored{Revision: 0, State: state, DueAt: ptrInt64(1000)})
	h.polls.responses = []PollResult{{Data: activePollData(state.Run.PollTitle)}}
	if err := h.client.launchPoll(context.Background(), "123", &state, true); err != nil {
		t.Fatal(err)
	}
	doc = h.store.doc("123")
	if doc.State.Phase != PhasePolling || h.renderer.calls != 0 || h.polls.calls != 1 {
		t.Fatalf("existing poll phase=%s renderer=%d polls=%d", doc.State.Phase, h.renderer.calls, h.polls.calls)
	}

	// Advance on poll-starting uses create=false and never launches the AST.
	h = newServiceHarness(1000)
	state = makeState(h)
	h.store.premium["123"] = true
	h.store.put("123", &Stored{Revision: 0, State: state, DueAt: ptrInt64(1000)})
	h.polls.responses = []PollResult{{Error: true, Message: "Poll not found"}}
	result, err := h.client.SettleDue(context.Background())
	if err != nil || result.Events != 1 {
		t.Fatalf("poll-starting advance result=%+v err=%v", result, err)
	}
	doc = h.store.doc("123")
	if doc.State.Phase != PhasePollError || h.renderer.calls != 0 ||
		*doc.State.Run.Error != "Could not confirm the widget poll. Check Twitch before retrying." {
		t.Fatalf("poll-starting advance doc phase=%s renderer=%d error=%v", doc.State.Phase, h.renderer.calls, doc.State.Run.Error)
	}
}

func TestSettleDuePollingTransitions(t *testing.T) {
	// Completed poll reveals the winning card and parks reveal hold.
	h := newServiceHarness(2000)
	state := pollingState(t)
	h.store.premium["123"] = true
	h.store.put("123", &Stored{Revision: 2, State: state, DueAt: ptrInt64(1000)})
	data := activePollData(state.Run.PollTitle)
	data.Status = "COMPLETED"
	for index := range data.Choices {
		data.Choices[index].Votes = 10
		data.Choices[index].ChannelPointsVotes = 0
	}
	data.Choices[4].Votes = 25
	data.Choices[4].ChannelPointsVotes = 20
	h.polls.responses = []PollResult{{Data: data}}
	result, err := h.client.SettleDue(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Events != 1 || result.More {
		t.Fatalf("completed result = %+v", result)
	}
	doc := h.store.doc("123")
	if doc.Revision != 3 || doc.State.Phase != PhaseReveal || doc.State.NextAt == nil || *doc.State.NextAt != 5500 ||
		doc.DueAt == nil || *doc.DueAt != 5500 || doc.State.Run.WinningCard == nil || *doc.State.Run.WinningCard != 4 ||
		doc.State.Run.PerkCount == nil || *doc.State.Run.PerkCount != 4 || doc.State.Run.Votes[4] != 25 ||
		doc.State.Run.ChannelPointsVotes[4] != 20 || h.polls.pollIDs[0] == nil || *h.polls.pollIDs[0] != "poll-1" {
		t.Fatalf("revealed doc = %+v", doc)
	}
	if len(doc.State.Run.Cards) != 5 || doc.State.Run.Cards[4] != 4 {
		t.Fatalf("cards = %v", doc.State.Run.Cards)
	}
	if _, err := h.client.SettleDue(context.Background()); err != nil {
		t.Fatal(err)
	}
	if doc2 := h.store.doc("123"); doc2.Revision != 3 || h.polls.calls != 1 {
		t.Fatalf("replay changed doc rev=%d polls=%d", doc2.Revision, h.polls.calls)
	}
	// Reveal hold settles into the first perk spin.
	h.clock.now = time.UnixMilli(5500).UTC()
	if _, err := h.client.SettleDue(context.Background()); err != nil {
		t.Fatal(err)
	}
	doc = h.store.doc("123")
	if doc.State.Phase != PhasePerkSpin || doc.State.Run.Draw == nil || doc.State.Run.Draw.Kind != "perk" ||
		doc.State.NextAt == nil || *doc.State.NextAt != 6500 || doc.Revision != 4 {
		t.Fatalf("reveal hold doc = phase %s draw %+v nextAt %v rev %d", doc.State.Phase, doc.State.Run.Draw, doc.State.NextAt, doc.Revision)
	}

	// Terminated poll enters poll-error with no deadline.
	for _, testCase := range []struct {
		name   string
		mutate func(*PollData)
		error  string
	}{
		{"terminated", func(d *PollData) { d.Status = "TERMINATED" }, "The Twitch poll was canceled. No card was revealed."},
		{"unexpected-id", func(d *PollData) { d.ID = "other"; d.Status = "COMPLETED" }, "Unexpected Twitch poll result. No card was revealed."},
		{"missing-choice", func(d *PollData) { d.Status = "COMPLETED"; d.Choices = d.Choices[:4] }, "Unexpected Twitch poll result. No card was revealed."},
	} {
		h := newServiceHarness(2000)
		state := pollingState(t)
		h.store.premium["123"] = true
		h.store.put("123", &Stored{Revision: 0, State: state, DueAt: ptrInt64(1000)})
		data := activePollData(state.Run.PollTitle)
		testCase.mutate(data)
		h.polls.responses = []PollResult{{Data: data}}
		if _, err := h.client.SettleDue(context.Background()); err != nil {
			t.Fatalf("%s settle: %v", testCase.name, err)
		}
		doc := h.store.doc("123")
		if doc.State.Phase != PhasePollError || doc.State.Run.Error == nil || *doc.State.Run.Error != testCase.error ||
			doc.State.NextAt != nil || doc.DueAt != nil || doc.Revision != 1 {
			t.Fatalf("%s doc = phase %s error %v nextAt %v dueAt %v rev %d", testCase.name, doc.State.Phase, doc.State.Run.Error, doc.State.NextAt, doc.DueAt, doc.Revision)
		}
	}

	// Provider response error retries in 5 seconds without failing the pass.
	h = newServiceHarness(2000)
	state = pollingState(t)
	h.store.premium["123"] = true
	h.store.put("123", &Stored{Revision: 0, State: state, DueAt: ptrInt64(1000)})
	h.polls.responses = []PollResult{{Error: true, Message: "Proveedor ñ😀"}}
	if result, err := h.client.SettleDue(context.Background()); err != nil || result.Events != 1 {
		t.Fatalf("provider error result=%+v err=%v", result, err)
	}
	doc = h.store.doc("123")
	if doc.State.Phase != PhasePolling || doc.State.Run.Error == nil || *doc.State.Run.Error != "Poll results temporarily unavailable" ||
		doc.State.NextAt == nil || *doc.State.NextAt != 7000 || doc.DueAt == nil || *doc.DueAt != 7000 || doc.Revision != 1 {
		t.Fatalf("temporary error doc = %+v", doc)
	}

	// Transport error propagates and leaves state untouched.
	h = newServiceHarness(2000)
	state = pollingState(t)
	h.store.premium["123"] = true
	h.store.put("123", &Stored{Revision: 0, State: state, DueAt: ptrInt64(1000)})
	h.polls.errors = []error{errors.New("provider down ñ😀")}
	result, err = h.client.SettleDue(context.Background())
	if err == nil || !errorContains(err, "provider down ñ😀") || result.Events != 0 {
		t.Fatalf("transport error result=%+v err=%v", result, err)
	}
	if doc := h.store.doc("123"); doc.Revision != 0 || doc.State.Phase != PhasePolling {
		t.Fatalf("transport error mutated doc = %+v", doc)
	}

	// Non-premium defers dueAt by one minute without incrementing revision.
	h = newServiceHarness(2000)
	state = Initial()
	state.Config = configWith(t, state.Config, map[string]any{"spinSeconds": 1})
	if err := Start(&state, 1000, nil); err != nil {
		t.Fatal(err)
	}
	state.NextAt = ptrInt64(1000)
	h.store.put("123", &Stored{Revision: 5, State: state, DueAt: ptrInt64(1000)})
	if result, err := h.client.SettleDue(context.Background()); err != nil || result.More {
		t.Fatalf("nonpremium result=%+v err=%v", result, err)
	}
	doc = h.store.doc("123")
	if doc.Revision != 5 || doc.DueAt == nil || *doc.DueAt != 62000 || doc.State.NextAt == nil || *doc.State.NextAt != 1000 || doc.State.Phase != PhaseCharacterSpin {
		t.Fatalf("nonpremium doc = %+v", doc)
	}

	// CAS conflicts retry ten times and return without error.
	h = newServiceHarness(2000)
	state = pollingState(t)
	h.store.premium["123"] = true
	h.store.put("123", &Stored{Revision: 0, State: state, DueAt: ptrInt64(1000)})
	h.store.forceSaveStateMiss = true
	data = activePollData(state.Run.PollTitle)
	data.Status = "TERMINATED"
	h.polls.responses = []PollResult{{Data: data}}
	if result, err := h.client.SettleDue(context.Background()); err != nil || !result.More {
		t.Fatalf("conflict result=%+v err=%v", result, err)
	}
	if h.store.saveStateCalls != 10 || h.store.doc("123").Revision != 0 {
		t.Fatalf("conflict saveStateCalls=%d rev=%d", h.store.saveStateCalls, h.store.doc("123").Revision)
	}

	// SaveState error propagates.
	h = newServiceHarness(2000)
	state = pollingState(t)
	h.store.premium["123"] = true
	h.store.put("123", &Stored{Revision: 0, State: state, DueAt: ptrInt64(1000)})
	h.polls.responses = []PollResult{{Data: data}}
	h.store.failSave = errors.New("write ñ😀")
	if _, err := h.client.SettleDue(context.Background()); err == nil || !errorContains(err, "write ñ😀") {
		t.Fatalf("save error = %v", err)
	}
	if doc := h.store.doc("123"); doc.Revision != 0 {
		t.Fatalf("save error mutated revision %d", doc.Revision)
	}

	// ListDue failure propagates.
	h = newServiceHarness(2000)
	h.store.failListDue = errors.New("list ñ😀")
	if _, err := h.client.SettleDue(context.Background()); err == nil || !errorContains(err, "list ñ😀") {
		t.Fatalf("list error = %v", err)
	}
}

func TestExecuteIdempotencyConflictsAndValidation(t *testing.T) {
	h := newServiceHarness(1000)
	h.store.premium["123"] = true
	ctx := context.Background()
	result, err := h.client.Execute(ctx, "123", ActionSelect, map[string]any{"packId": "dbd-killer-challenge"}, "key-1", 0)
	if err != nil || result.Replayed {
		t.Fatalf("select result=%+v err=%v", result, err)
	}
	doc := h.store.doc("123")
	if doc.Revision != 1 || len(doc.Receipts) != 1 || doc.Receipts[0].Key != wire.SHA256Hex([]byte("key-1")) || doc.Receipts[0].At != 1000 {
		t.Fatalf("select doc = %+v", doc)
	}
	result, err = h.client.Execute(ctx, "123", ActionSelect, map[string]any{"packId": "dbd-killer-challenge"}, "key-1", 0)
	if err != nil || !result.Replayed {
		t.Fatalf("replay result=%+v err=%v", result, err)
	}
	if doc := h.store.doc("123"); doc.Revision != 1 || len(doc.Receipts) != 1 {
		t.Fatalf("replay changed doc = %+v", doc)
	}
	_, err = h.client.Execute(ctx, "123", ActionSelect, map[string]any{"packId": "dbd-killer-perks"}, "key-1", 0)
	if testErrorCode(err) != "idempotency_conflict" {
		t.Fatalf("different body error = %v", err)
	}
	if widgetErr, ok := err.(*WidgetError); !ok || widgetErr.Status != 409 {
		t.Fatalf("different body status = %#v", err)
	}
	_, err = h.client.Execute(ctx, "123", ActionSelect, map[string]any{"packId": "dbd-killer-challenge"}, "key-2", 0)
	if testErrorCode(err) != "revision_conflict" {
		t.Fatalf("revision error = %v", err)
	}
	if _, err := h.client.Execute(ctx, "999", ActionSelect, map[string]any{"packId": "dbd-killer-challenge"}, "k", 0); testErrorCode(err) != "premium_required" {
		t.Fatalf("premium error = %v", err)
	}
	if _, err := h.client.Execute(ctx, "123", ActionSelect, map[string]any{"packId": "dbd-killer-challenge"}, "", 1); testErrorCode(err) != "invalid" {
		t.Fatalf("empty key error = %v", err)
	}
	if _, err := h.client.Execute(ctx, "123", ActionSelect, map[string]any{"packId": "dbd-killer-challenge"}, "k", -1); testErrorCode(err) != "invalid" {
		t.Fatalf("negative revision error = %v", err)
	}
	if _, err := h.client.Execute(ctx, "123", ActionShow, nil, "k", 1); testErrorCode(err) != "invalid" {
		t.Fatalf("nil body error = %v", err)
	}
	if _, err := h.client.Execute(ctx, "bad", ActionSelect, map[string]any{"packId": "dbd-killer-challenge"}, "k", 0); testErrorCode(err) != "invalid" {
		t.Fatalf("invalid channel error = %v", err)
	}
}

func TestExecuteActionsAndStartReplay(t *testing.T) {
	ctx := context.Background()
	h := newServiceHarness(1000)
	h.store.premium["123"] = true
	// show / hide / reject settings.
	if _, err := h.client.Execute(ctx, "123", ActionShow, map[string]any{}, "show-1", 0); err != nil {
		t.Fatal(err)
	}
	if !h.store.doc("123").State.Visible || h.store.doc("123").Revision != 1 {
		t.Fatal("show did not persist")
	}
	if _, err := h.client.Execute(ctx, "123", ActionShow, map[string]any{"extra": true}, "show-2", 1); testErrorCode(err) != "invalid" {
		t.Fatalf("show settings error = %v", err)
	}
	if _, err := h.client.Execute(ctx, "123", ActionHide, map[string]any{}, "hide-1", 1); err != nil {
		t.Fatal(err)
	}
	if h.store.doc("123").State.Visible {
		t.Fatal("hide did not persist")
	}
	// configure partial merges existing config.
	if _, err := h.client.Execute(ctx, "123", ActionConfigure, map[string]any{"language": "es", "spinSeconds": 2}, "cfg-1", 2); err != nil {
		t.Fatal(err)
	}
	doc := h.store.doc("123")
	if doc.State.Config.Language != "es" || doc.State.Config.SpinSeconds != 2 || doc.State.Config.PollSeconds != 30 || doc.Revision != 3 {
		t.Fatalf("configure doc = %+v", doc.State.Config)
	}
	// progress counts idempotently and clamps.
	if _, err := h.client.Execute(ctx, "123", ActionProgress, map[string]any{"role": "killer", "delta": 1}, "p1", 3); err != nil {
		t.Fatal(err)
	}
	if h.store.doc("123").State.Wins["killer"] != 1 {
		t.Fatal("progress +1 failed")
	}
	if _, err := h.client.Execute(ctx, "123", ActionProgress, map[string]any{"role": "killer", "delta": 1}, "p1", 3); err != nil {
		t.Fatal(err)
	}
	if h.store.doc("123").State.Wins["killer"] != 1 {
		t.Fatal("progress replay double counted")
	}
	for index := 0; index < 4; index++ {
		revision := h.store.doc("123").Revision
		if _, err := h.client.Execute(ctx, "123", ActionProgress, map[string]any{"role": "killer", "delta": 1}, "p-more-"+string(rune('a'+index)), revision); err != nil {
			t.Fatal(err)
		}
	}
	if h.store.doc("123").State.Wins["killer"] != 3 {
		t.Fatalf("progress cap = %d", h.store.doc("123").State.Wins["killer"])
	}
	revision := h.store.doc("123").Revision
	if _, err := h.client.Execute(ctx, "123", ActionProgress, map[string]any{"role": "killer", "delta": -1}, "p-down", revision); err != nil {
		t.Fatal(err)
	}
	if h.store.doc("123").State.Wins["killer"] != 2 {
		t.Fatal("progress -1 failed")
	}
	for index, body := range []map[string]any{
		{"role": "killer", "delta": 0},
		{"role": "killer", "delta": 1, "extra": true},
		{"role": "survivor"},
		{"role": "killer", "delta": "1"},
	} {
		revision = h.store.doc("123").Revision
		if _, err := h.client.Execute(ctx, "123", ActionProgress, body, "bad-progress-"+string(rune('a'+index)), revision); testErrorCode(err) != "invalid" {
			t.Fatalf("bad progress %d error = %v", index, err)
		}
	}
	// layout requires full valid object.
	layout := clonePlainMap(t, configToMap(Initial().Config)["layout"].(map[string]any))
	layout["cameraCorner"] = "top-left"
	layout["cameraWidth"] = float64(800)
	layout["cameraHeight"] = float64(640)
	layout["loadoutMode"] = "compact"
	revision = h.store.doc("123").Revision
	if _, err := h.client.Execute(ctx, "123", ActionLayout, layout, "lay-1", revision); err != nil {
		t.Fatal(err)
	}
	doc = h.store.doc("123")
	if doc.State.Config.Layout.CameraCorner != "top-left" || doc.State.Config.Layout.CameraWidth != 800 || doc.State.Config.Layout.CameraHeight != 640 || doc.State.Config.Layout.LoadoutMode != "compact" {
		t.Fatalf("layout = %+v", doc.State.Config.Layout)
	}
	revision = h.store.doc("123").Revision
	if _, err := h.client.Execute(ctx, "123", ActionLayout, map[string]any{"cameraCorner": "top-left"}, "lay-bad", revision); testErrorCode(err) != "invalid" {
		t.Fatalf("partial layout error = %v", err)
	}
	// role switches pack while idle.
	revision = h.store.doc("123").Revision
	if _, err := h.client.Execute(ctx, "123", ActionRole, map[string]any{"role": "survivor"}, "role-1", revision); err != nil {
		t.Fatal(err)
	}
	if h.store.doc("123").State.PackID != "dbd-survivor-challenge" {
		t.Fatalf("role pack = %s", h.store.doc("123").State.PackID)
	}
	revision = h.store.doc("123").Revision
	if _, err := h.client.Execute(ctx, "123", ActionRole, map[string]any{"role": "killer", "extra": true}, "role-bad", revision); testErrorCode(err) != "invalid" {
		t.Fatalf("bad role error = %v", err)
	}
	// events action stores revisioned settings.
	revision = h.store.doc("123").Revision
	eventBody := map[string]any{"enabled": true, "active": true, "allowTestEvents": false, "rules": []any{eventRuleMap(nil)}}
	if _, err := h.client.Execute(ctx, "123", ActionEvents, eventBody, "ev-1", revision); err != nil {
		t.Fatal(err)
	}
	settingsResult, err := h.client.WidgetEventSettings(ctx, "123")
	if err != nil {
		t.Fatal(err)
	}
	if settingsResult.Revision != revision+1 || !settingsResult.Settings.Enabled || !settingsResult.Settings.Active ||
		settingsResult.Settings.ActiveSince == nil || *settingsResult.Settings.ActiveSince != 1000 || len(settingsResult.Settings.Rules) != 1 {
		t.Fatalf("event settings result = %+v", settingsResult)
	}

	// start idempotency does not reroll; poll disabled avoids launch.
	h2 := newServiceHarness(1000)
	h2.store.premium["123"] = true
	sequenceState := Initial()
	sequenceState.Config = configWith(t, sequenceState.Config, map[string]any{
		"sequences": map[string]any{
			"killer":   map[string]any{"character": true, "fixedCharacterId": nil, "poll": false, "perks": false, "perkCount": 0},
			"survivor": map[string]any{"character": true, "fixedCharacterId": nil, "poll": true, "perks": true, "perkCount": 4},
		},
	})
	h2.store.put("123", &Stored{Revision: 0, State: sequenceState})
	if _, err := h2.client.Execute(ctx, "123", ActionStart, map[string]any{}, "start-1", 0); err != nil {
		t.Fatalf("start: %v", err)
	}
	started := h2.store.doc("123")
	if started.State.Phase != PhaseCharacterSpin || started.State.Run == nil || started.State.Run.Draw == nil || started.Revision != 1 {
		t.Fatalf("started state = %+v", started.State)
	}
	drawID := started.State.Run.Draw.ID
	if _, err := h2.client.Execute(ctx, "123", ActionStart, map[string]any{}, "start-1", 0); err != nil {
		t.Fatalf("start replay: %v", err)
	}
	replayed := h2.store.doc("123")
	if replayed.Revision != 1 || replayed.State.Run.Draw.ID != drawID {
		t.Fatalf("start replay rerolled: rev=%d draw=%s", replayed.Revision, replayed.State.Run.Draw.ID)
	}
	// configure/busy while active challenge.
	if _, err := h2.client.Execute(ctx, "123", ActionConfigure, map[string]any{"language": "en"}, "cfg-busy", 1); testErrorCode(err) != "busy" {
		t.Fatalf("configure busy error = %v", err)
	}
	if _, err := h2.client.Execute(ctx, "123", ActionReset, map[string]any{}, "reset-busy", 1); testErrorCode(err) != "busy" {
		t.Fatalf("reset busy error = %v", err)
	}

	// retry-poll relaunches with existing matching poll.
	h3 := newServiceHarness(1000)
	h3.store.premium["123"] = true
	op := OperationChallenge
	sequence := DefaultSequence()
	pollState := Initial()
	pollState.Phase = PhasePollError
	pollState.Run = &Run{
		Operation: &op, Sequence: &sequence, ID: "run-1", CharacterID: nil, PerkIDs: []string{},
		Cards: []int{0, 1, 2, 3, 4}, Votes: []int{0, 0, 0, 0, 0}, ChannelPointsVotes: []int{0, 0, 0, 0, 0},
		PollTitle: "Pregunta ñ😀", ChoiceIDs: []string{}, Error: ptrString("failed"),
	}
	h3.store.put("123", &Stored{Revision: 0, State: pollState})
	pollData := activePollData("Pregunta ñ😀")
	h3.polls.responses = []PollResult{{Data: pollData}}
	if _, err := h3.client.Execute(ctx, "123", ActionRetryPoll, map[string]any{}, "retry-1", 0); err != nil {
		t.Fatalf("retry-poll: %v", err)
	}
	doc = h3.store.doc("123")
	if doc.State.Phase != PhasePolling || doc.State.Run.PollID == nil || *doc.State.Run.PollID != "poll-1" ||
		doc.State.Run.Error != nil || doc.State.NextAt == nil || *doc.State.NextAt != 1000 || doc.Revision != 1 {
		t.Fatalf("retry-poll doc = %+v", doc.State)
	}
	h3.store.put("123", &Stored{Revision: 0, State: Initial()})
	if _, err := h3.client.Execute(ctx, "123", ActionRetryPoll, map[string]any{}, "retry-bad", 0); testErrorCode(err) != "invalid" {
		t.Fatalf("retry-poll idle error = %v", err)
	}

	// 20 CAS conflicts end busy.
	h4 := newServiceHarness(1000)
	h4.store.premium["123"] = true
	h4.store.forceSaveExecuteMiss = true
	_, err = h4.client.Execute(ctx, "123", ActionShow, map[string]any{}, "busy-key", 0)
	if testErrorCode(err) != "busy" || h4.store.saveExecuteCalls != 20 {
		t.Fatalf("busy error=%v calls=%d", err, h4.store.saveExecuteCalls)
	}
}

func TestSnapshotAndActionPersistenceErrors(t *testing.T) {
	h := newServiceHarness(2000)
	h.store.premium["123"] = true
	state := Initial()
	state.Config = configWith(t, state.Config, map[string]any{"spinSeconds": 1})
	if err := Start(&state, 1000, nil); err != nil {
		t.Fatal(err)
	}
	// draw ends at 2000; due exactly now.
	h.store.put("123", &Stored{Revision: 0, State: state, DueAt: ptrInt64(2000)})
	snapshot, err := h.client.Snapshot(context.Background(), "123")
	if err != nil {
		t.Fatal(err)
	}
	if snapshot["revision"] != 1 || snapshot["serverTime"] != int64(2000) || snapshot["phase"] != string(PhaseCharacterSpin) ||
		snapshot["resultPhase"] != string(PhaseCharacterResult) || snapshot["packId"] != "dbd-killer-challenge" {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	if doc := h.store.doc("123"); doc.Revision != 1 || doc.State.Phase != PhaseCharacterResult || doc.DueAt == nil || *doc.DueAt != 5000 {
		t.Fatalf("snapshot persisted = %+v", doc)
	}

	h = newServiceHarness(1000)
	h.store.premium["123"] = true
	h.store.failLoad = errors.New("mongo ñ😀")
	if _, err := h.client.Execute(context.Background(), "123", ActionShow, map[string]any{}, "k", 0); err == nil || !errorContains(err, "mongo ñ😀") {
		t.Fatalf("execute load error = %v", err)
	}
	if _, err := h.client.Snapshot(context.Background(), "123"); err == nil || !errorContains(err, "mongo ñ😀") {
		t.Fatalf("snapshot load error = %v", err)
	}
	h.store.failLoad = nil
	h.store.premium["123"] = true
	h.store.failSave = errors.New("write ñ😀")
	if _, err := h.client.Execute(context.Background(), "123", ActionShow, map[string]any{}, "k", 0); err == nil || !errorContains(err, "write ñ😀") {
		t.Fatalf("execute save error = %v", err)
	}
}
