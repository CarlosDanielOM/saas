package commandai

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

func TestASTParserToolUserIDExactMatchAndAuthorizationPreserved(t *testing.T) {
	h := newTestHarness()
	var inputs []ASTExecuteInput
	service := NewServiceWithDeps(h.deps, ServiceOptions{
		ASTExecutor: func(_ context.Context, input ASTExecuteInput) (any, error) {
			inputs = append(inputs, input)
			return "ok", nil
		},
	})
	identity := &ChatIdentity{Level: 3, Tags: []string{"mod", "ñ"}}
	cases := []struct {
		name              string
		tc                ToolContext
		wantUserID        string
		wantUserLevel     int
		wantIdentityLevel int
		wantIdentityTags  []string
	}{
		{
			name: "matching verified identity",
			tc: ToolContext{
				ChannelID: "ch1", Username: "Viewer", UserID: "200",
				Tags: ChatMessageTags{UserLevel: 2, ChatterUserID: "200", Identity: &ChatIdentity{Level: 2, Tags: []string{"subscriber", "ñ"}}},
			},
			wantUserID: "200", wantUserLevel: 2, wantIdentityLevel: 2, wantIdentityTags: []string{"subscriber", "ñ"},
		},
		{
			name: "missing chatter_user_id withholds target",
			tc: ToolContext{
				ChannelID: "ch1", Username: "Viewer", UserID: "200",
				Tags: ChatMessageTags{UserLevel: 3, Identity: &ChatIdentity{Level: 3, Tags: []string{"mod", "ñ"}}},
			},
			wantUserID: "", wantUserLevel: 3, wantIdentityLevel: 3, wantIdentityTags: []string{"mod", "ñ"},
		},
		{
			name: "mismatched ids withhold target",
			tc: ToolContext{
				ChannelID: "ch1", Username: "Viewer", UserID: "200",
				Tags: ChatMessageTags{UserLevel: 1, ChatterUserID: "201"},
			},
			wantUserID: "", wantUserLevel: 1, wantIdentityLevel: 1, wantIdentityTags: nil,
		},
		{
			name: "forged model id cannot override EventSub id",
			tc: ToolContext{
				ChannelID: "ch1", Username: "Viewer", UserID: "999",
				Tags: ChatMessageTags{UserLevel: 3, ChatterUserID: "200", Identity: identity},
			},
			wantUserID: "", wantUserLevel: 3, wantIdentityLevel: 3, wantIdentityTags: []string{"mod", "ñ"},
		},
		{
			name: "empty tool id does not bind verified EventSub id",
			tc: ToolContext{
				ChannelID: "ch1", Username: "Viewer", UserID: "",
				Tags: ChatMessageTags{UserLevel: 1, ChatterUserID: "200"},
			},
			wantUserID: "", wantUserLevel: 1, wantIdentityLevel: 1, wantIdentityTags: nil,
		},
		{
			name: "non-exact whitespace id is a mismatch",
			tc: ToolContext{
				ChannelID: "ch1", Username: "Viewer", UserID: " 200",
				Tags: ChatMessageTags{UserLevel: 1, ChatterUserID: "200"},
			},
			wantUserID: "", wantUserLevel: 1, wantIdentityLevel: 1, wantIdentityTags: nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inputs = nil
			raw := service.toolASTParser(context.Background(), map[string]any{
				"command": "ban.self 600", "userlevel": float64(7),
			}, tc.tc)
			result, ok := raw.(ASTParserToolResult)
			if !ok || !result.Success {
				t.Fatalf("result = %#v", raw)
			}
			if len(inputs) != 1 {
				t.Fatalf("inputs = %d", len(inputs))
			}
			input := inputs[0]
			if input.UserID != tc.wantUserID {
				t.Fatalf("UserID = %q, want %q", input.UserID, tc.wantUserID)
			}
			if input.UserLevel != tc.wantUserLevel || input.IdentityLevel != tc.wantIdentityLevel {
				t.Fatalf("levels = %+v", input)
			}
			if !reflect.DeepEqual(input.IdentityTags, tc.wantIdentityTags) {
				t.Fatalf("IdentityTags = %#v, want %#v", input.IdentityTags, tc.wantIdentityTags)
			}
		})
	}
}

type guardLearningSpy struct {
	*fakePersonality
	learningCalls int
}

func (s *guardLearningSpy) LearningConfig(ctx context.Context, channelID string) (LearningConfig, error) {
	s.learningCalls++
	return s.fakePersonality.LearningConfig(ctx, channelID)
}

func TestCreateMemoryToolRejectsMalformedEnumsBeforeProviderWork(t *testing.T) {
	h := newTestHarness()
	spy := &guardLearningSpy{fakePersonality: h.personality}
	h.deps.Personalities = spy
	service := h.service()
	tc := ToolContext{
		ChannelID: "ch1", Streamer: h.streamer(), Username: "Viewer", UserID: "200",
		Tags: ChatMessageTags{ChatterUserID: "200", UserLevel: 1},
	}
	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{
			name: "invalid type",
			args: map[string]any{"type": "preference ", "content": "x", "summary": "x", "risk": "low"},
			want: "Invalid memory type",
		},
		{
			name: "uppercase type",
			args: map[string]any{"type": "PREFERENCE", "content": "x", "summary": "x"},
			want: "Invalid memory type",
		},
		{
			name: "multibyte type",
			args: map[string]any{"type": "preference🎬", "content": "x", "summary": "x"},
			want: "Invalid memory type",
		},
		{
			name: "missing type",
			args: map[string]any{"content": "x", "summary": "x"},
			want: "Invalid memory type",
		},
		{
			name: "invalid risk",
			args: map[string]any{"type": "preference", "content": "x", "summary": "x", "risk": "critical"},
			want: "Invalid memory risk",
		},
		{
			name: "uppercase risk",
			args: map[string]any{"type": "preference", "content": "x", "summary": "x", "risk": "LOW"},
			want: "Invalid memory risk",
		},
		{
			name: "non-string risk",
			args: map[string]any{"type": "preference", "content": "x", "summary": "x", "risk": float64(2)},
			want: "Invalid memory risk",
		},
	}
	for _, tcCase := range cases {
		t.Run(tcCase.name, func(t *testing.T) {
			raw := service.executeTool(context.Background(), "create_memory", tcCase.args, tc)
			result, ok := raw.(CreateMemoryToolResult)
			if !ok || result.Success || result.Confirmed || result.Pending {
				t.Fatalf("result = %#v", raw)
			}
			if result.Message != "Failed to save memory" || !strings.Contains(result.Error, tcCase.want) {
				t.Fatalf("result = %+v", result)
			}
		})
	}
	if len(h.memories.createInputs) != 0 {
		t.Fatalf("memory create called %d times", len(h.memories.createInputs))
	}
	if spy.learningCalls != 0 {
		t.Fatalf("learning config called %d times", spy.learningCalls)
	}
}
