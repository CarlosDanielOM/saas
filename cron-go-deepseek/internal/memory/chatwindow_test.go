package memory

import (
	"context"
	"errors"
	"testing"
)

type fakeChatWindowClient struct {
	counts    []int64
	countCall int
	countErr  error
	points    [][]map[string]any
	scrollReq []map[string]any
	scrollErr error
}

func (f *fakeChatWindowClient) CountPoints(_ context.Context, _ string, _ any, _ bool) (int64, error) {
	if f.countErr != nil {
		return 0, f.countErr
	}
	if len(f.counts) == 0 {
		return 0, nil
	}
	index := f.countCall
	if index >= len(f.counts) {
		index = len(f.counts) - 1
	}
	f.countCall++
	return f.counts[index], nil
}

func (f *fakeChatWindowClient) ScrollPoints(_ context.Context, _ string, request map[string]any) ([]map[string]any, error) {
	f.scrollReq = append(f.scrollReq, request)
	if f.scrollErr != nil {
		return nil, f.scrollErr
	}
	if len(f.points) == 0 {
		return nil, nil
	}
	index := len(f.scrollReq) - 1
	if index >= len(f.points) {
		index = len(f.points) - 1
	}
	return f.points[index], nil
}

func TestPlanWindowSlicesAndQuotaAllocation(t *testing.T) {
	slices := PlanWindowSlices(100, 109, 4)
	// 4 slices of 10 seconds: 100..101? span 10, count 4 => [100,102), [102,105), [105,107), [107,109].
	if len(slices) != 4 {
		t.Fatalf("slices = %+v", slices)
	}
	if slices[0].Gte != 100 || slices[0].Lt == nil || *slices[0].Lt != 102 {
		t.Fatalf("first slice = %+v", slices[0])
	}
	if slices[3].Lte == nil || *slices[3].Lte != 109 {
		t.Fatalf("last slice = %+v", slices[3])
	}
	quotas := AllocateSliceQuotas([]int64{0, 1, 9}, 5)
	if quotas[0] != 0 || quotas[1] != 1 || quotas[2] != 4 {
		t.Fatalf("quotas = %v", quotas)
	}
}

func TestRetrieveChannelChatWindowMultibyteAndSort(t *testing.T) {
	client := &fakeChatWindowClient{
		counts: []int64{2},
		points: [][]map[string]any{{
			{"payload": map[string]any{"channel_id": "ch-ñ", "username": "Usuario🎬", "user_id": "u1", "message": "hola café ☕", "timestamp": 105}},
			{"payload": map[string]any{"channel_id": "ch-ñ", "username": "user2", "user_id": "u2", "message": "日本語", "timestamp": 100, "language": "ja"}},
			{"payload": map[string]any{"channel_id": "other", "message": "skip", "timestamp": 101}},
		}},
	}
	result := RetrieveChannelChatWindow(context.Background(), client, ChatWindowParams{
		ChannelID: " ch-ñ ",
		FromUnix:  100,
		ToUnix:    110,
		Limit:     10,
	})
	if result.Error {
		t.Fatalf("result = %+v", result)
	}
	if result.Total != 2 || len(result.Items) != 2 {
		t.Fatalf("items = %+v total=%d", result.Items, result.Total)
	}
	if result.Items[0].Timestamp != 100 || result.Items[0].Message != "日本語" {
		t.Fatalf("first item = %+v", result.Items[0])
	}
	if result.Items[1].Username != "Usuario🎬" || result.Items[1].Message != "hola café ☕" {
		t.Fatalf("second item = %+v", result.Items[1])
	}
	if len(client.scrollReq) != 1 || client.scrollReq[0]["filter"] == nil {
		t.Fatalf("scroll request = %+v", client.scrollReq)
	}
}

func TestRetrieveChannelChatWindowErrorsAndInvalidParams(t *testing.T) {
	invalid := RetrieveChannelChatWindow(context.Background(), &fakeChatWindowClient{}, ChatWindowParams{ChannelID: "ch", FromUnix: 10, ToUnix: 5, Limit: 1})
	if !invalid.Error || invalid.Message != "Invalid chat window parameters" || invalid.Items == nil {
		t.Fatalf("invalid = %+v", invalid)
	}
	failing := RetrieveChannelChatWindow(context.Background(), &fakeChatWindowClient{countErr: errors.New("qdrant down")}, ChatWindowParams{ChannelID: "ch", FromUnix: 1, ToUnix: 10, Limit: 1})
	if !failing.Error || failing.Message != "Failed to retrieve chat window context" || len(failing.Items) != 0 {
		t.Fatalf("failing = %+v", failing)
	}
}
