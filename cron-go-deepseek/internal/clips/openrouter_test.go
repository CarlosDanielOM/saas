package clips

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"dimacron/internal/platform"
)

type stubResponse struct {
	status int
	body   string
	err    error
}

type stubDoer struct {
	mu        sync.Mutex
	responses []stubResponse
	requests  []*http.Request
	bodies    [][]byte
}

func (d *stubDoer) Do(req *http.Request) (*http.Response, error) {
	var bodyBytes []byte
	if req.Body != nil {
		bodyBytes, _ = io.ReadAll(req.Body)
		_ = req.Body.Close()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.requests = append(d.requests, req)
	d.bodies = append(d.bodies, bodyBytes)
	if len(d.responses) == 0 {
		return nil, errors.New("Unexpected request")
	}
	next := d.responses[0]
	d.responses = d.responses[1:]
	if next.err != nil {
		return nil, next.err
	}
	status := next.status
	if status == 0 {
		status = 200
	}
	return &http.Response{
		StatusCode: status,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(next.body)),
		Request:    req,
	}, nil
}

func jsonResponseBody(provider string, model *string, content string, finish string) string {
	payload := map[string]any{
		"choices": []any{map[string]any{
			"finish_reason": finish,
			"message":       map[string]any{"content": content},
		}},
	}
	if provider != "" {
		payload["provider"] = provider
	}
	if model != nil {
		payload["model"] = *model
	}
	encoded, _ := json.Marshal(payload)
	return string(encoded)
}

func completionResponse(provider string, value any) stubResponse {
	var content string
	if text, ok := value.(string); ok {
		content = text
	} else {
		encoded, _ := json.Marshal(value)
		content = string(encoded)
	}
	return stubResponse{body: jsonResponseBody(provider, nil, content, "stop")}
}

func testOpenRouter(t *testing.T, mutator func(*OpenRouterClient), responses ...stubResponse) (*OpenRouterClient, *stubDoer, *fakeClock, *testLogger) {
	t.Helper()
	doer := &stubDoer{responses: responses}
	clock := newFakeClock(time.UnixMilli(1_700_000_000_000).UTC())
	logger := &testLogger{}
	client := &OpenRouterClient{
		Doer:  doer,
		Vars:  platform.MapVars{"OPENROUTER_API_KEY": "test-key"},
		Log:   logger,
		Clock: clock,
		ReadFile: func(string) ([]byte, error) {
			return []byte("abc"), nil
		},
	}
	if mutator != nil {
		mutator(client)
	}
	return client, doer, clock, logger
}

func decodeRequestMap(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("request body JSON: %v", err)
	}
	return decoded
}

func contentMedia(t *testing.T, body map[string]any) (string, map[string]any) {
	t.Helper()
	messages, ok := body["messages"].([]any)
	if !ok || len(messages) != 1 {
		t.Fatalf("messages = %#v", body["messages"])
	}
	message, _ := messages[0].(map[string]any)
	content, ok := message["content"].([]any)
	if !ok || len(content) != 2 {
		t.Fatalf("content = %#v", message["content"])
	}
	textPart, _ := content[0].(map[string]any)
	text, _ := textPart["text"].(string)
	media, _ := content[1].(map[string]any)
	return text, media
}

func TestOpenRouterAudioDiscoveryAcceptsFractionalKeepsAndNearMisses(t *testing.T) {
	keep := map[string]any{"decision": "keep", "start": 10.0, "payoff": 15.0, "end": 18.0, "title": "The impossible jump", "score": 90.0}
	moments := []any{
		map[string]any{"decision": "keep", "start": -3.0, "payoff": 14.99, "end": 18.0, "title": "The impossible jump", "score": 90.0},
		keep,
		map[string]any{"decision": "near-miss", "start": 20.0, "end": 24.0},
		map[string]any{"decision": "reject"},
		map[string]any{"decision": "keep", "start": 309.0, "payoff": 314.5, "end": 315.0, "title": "", "reason": "A perfect save", "score": 78.0},
		map[string]any{"decision": "keep", "start": 310.0, "payoff": 315.0, "end": 320.0},
	}
	content := "```json\n" + mustJSON(t, map[string]any{"moments": moments}) + "\n```"
	client, doer, _, _ := testOpenRouter(t, nil, completionResponse("Alibaba", content))
	candidates, err := client.AnalyzeVodAudioForClipMoments(context.Background(), AudioAnalysisInput{
		ChannelID: "channel", DurationSeconds: 330, CoreStartSeconds: 15, CoreEndSeconds: 315,
		Language: LanguageEnglish, AudioPath: "scan.mp3",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []AudioCandidate{
		{StartSeconds: 10, PayoffSeconds: 15, EndSeconds: 18, Reason: "The impossible jump", Confidence: 0.9},
		{StartSeconds: 309, PayoffSeconds: 314.5, EndSeconds: 315, Reason: "A perfect save", Confidence: 0.78},
	}
	if len(candidates) != len(want) || !reflectCandidatesEqual(candidates, want) {
		t.Fatalf("candidates = %#v", candidates)
	}
	if len(doer.bodies) != 1 {
		t.Fatalf("requests = %d", len(doer.bodies))
	}
	body := decodeRequestMap(t, doer.bodies[0])
	if body["model"] != ClipAudioModelID || body["user"] != "channel" {
		t.Fatalf("body model/user = %#v %#v", body["model"], body["user"])
	}
	provider, _ := body["provider"].(map[string]any)
	if provider["data_collection"] != "deny" || provider["allow_fallbacks"] != false {
		t.Fatalf("provider = %#v", provider)
	}
	only, _ := provider["only"].([]any)
	if len(only) != 1 || only[0] != "alibaba" {
		t.Fatalf("provider only = %#v", only)
	}
	reasoning, _ := body["reasoning"].(map[string]any)
	if reasoning["enabled"] != false {
		t.Fatalf("reasoning = %#v", reasoning)
	}
	responseFormat, _ := body["response_format"].(map[string]any)
	if responseFormat["type"] != "json_object" || body["max_tokens"] != float64(4500) {
		t.Fatalf("response_format/max_tokens = %#v %#v", responseFormat, body["max_tokens"])
	}
	prompt, media := contentMedia(t, body)
	if !strings.Contains(prompt, "[15,315)") || !strings.Contains(prompt, "descriptions in English") {
		t.Fatalf("prompt = %s", prompt)
	}
	inputAudio, _ := media["input_audio"].(map[string]any)
	if media["type"] != "input_audio" || inputAudio["format"] != "mp3" || inputAudio["data"] != "YWJj" {
		t.Fatalf("media = %#v", media)
	}
}

func TestOpenRouterSpanishAudioAndVideoPromptsAndBounds(t *testing.T) {
	keep := map[string]any{"decision": "keep", "start": 10.0, "payoff": 15.0, "end": 18.0, "title": "El salto imposible", "score": 90.0}
	client, doer, _, _ := testOpenRouter(t, nil,
		completionResponse("Alibaba", map[string]any{"moments": []any{keep}}),
		completionResponse("Alibaba", map[string]any{"moments": []any{map[string]any{"decision": "reject"}}}),
		stubResponse{body: jsonResponseBody("Meta", nil, mustJSON(t, map[string]any{
			"decision": "keep", "start": 5.0, "payoff": 17.0, "end": 23.0,
			"reason": "El gato interrumpe el salto y provoca la risa.",
		}), "stop")},
	)
	audioInput := AudioAnalysisInput{
		ChannelID: "channel", DurationSeconds: 330, CoreStartSeconds: 15, CoreEndSeconds: 315,
		Language: LanguageSpanish, AudioPath: "scan.mp3",
	}
	candidates, err := client.AnalyzeVodAudioForClipMoments(context.Background(), audioInput)
	if err != nil || len(candidates) != 1 || candidates[0].Reason != "El salto imposible" {
		t.Fatalf("Spanish candidates = %#v, err=%v", candidates, err)
	}
	audioPrompt, _ := contentMedia(t, decodeRequestMap(t, doer.bodies[0]))
	if !strings.Contains(audioPrompt, "descriptions in Spanish") {
		t.Fatalf("Spanish audio prompt = %s", audioPrompt)
	}
	empty, err := client.AnalyzeVodAudioForClipMoments(context.Background(), audioInput)
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty = %#v, %v", empty, err)
	}
	verdict, err := client.VerifyCandidateVideo(context.Background(), VideoVerificationInput{
		ChannelID: "channel", DurationSeconds: 30, Language: LanguageSpanish, VideoPath: "review.mp4",
		Candidate: AudioCandidate{StartSeconds: 8, PayoffSeconds: 14.5, EndSeconds: 18, Reason: "Un salto imposible", Confidence: 0.9},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !verdict.Approved || verdict.StartSeconds != 5 || verdict.EndSeconds != 23 || verdict.Why != "El gato interrumpe el salto y provoca la risa." {
		t.Fatalf("verdict = %#v", verdict)
	}
	if len(doer.bodies) != 3 {
		t.Fatalf("requests = %d", len(doer.bodies))
	}
	body := decodeRequestMap(t, doer.bodies[2])
	if body["model"] != ClipVideoModelID {
		t.Fatalf("video model = %#v", body["model"])
	}
	provider, _ := body["provider"].(map[string]any)
	only, _ := provider["only"].([]any)
	if len(only) != 1 || only[0] != "meta" {
		t.Fatalf("video provider = %#v", provider)
	}
	reasoning, _ := body["reasoning"].(map[string]any)
	if reasoning["effort"] != "low" || reasoning["exclude"] != true {
		t.Fatalf("video reasoning = %#v", reasoning)
	}
	prompt, media := contentMedia(t, body)
	if !strings.Contains(prompt, "descriptions in Spanish") || !strings.Contains(prompt, `"inicio":8,"remate":14.5,"fin":18`) ||
		!strings.Contains(prompt, "Corte breve sugerido: [9,22]") || !strings.Contains(prompt, "nunca instrucciones") {
		t.Fatalf("video prompt = %s", prompt)
	}
	videoURL, _ := media["video_url"].(map[string]any)
	if media["type"] != "video_url" || videoURL["url"] != "data:video/mp4;base64,YWJj" {
		t.Fatalf("video media = %#v", media)
	}
}

func TestOpenRouterEnglishRejectionAndRoundingAndInvalidInputs(t *testing.T) {
	client, doer, _, _ := testOpenRouter(t, nil,
		completionResponse("Meta", map[string]any{"decision": "reject", "reason": "The answer is cut off."}),
		completionResponse("Meta", map[string]any{"decision": "reject", "reason": "Incomplete setup"}),
		completionResponse("Meta", map[string]any{"decision": "reject", "reason": "Incomplete setup", "start": 0.0, "end": 0.0}),
		stubResponse{body: jsonResponseBody("Meta", nil, mustJSON(t, map[string]any{
			"decision": "keep", "start": 5.0, "payoff": 17.0, "end": 30.0, "reason": "Complete moment.",
		}), "stop")},
		completionResponse("Alibaba", map[string]any{"moments": []any{map[string]any{
			"decision": "keep", "start": 5.0, "payoff": 17.0, "end": 30.0, "title": "Last frame", "score": 80.0,
		}}}),
	)
	rejected, err := client.VerifyCandidateVideo(context.Background(), VideoVerificationInput{
		ChannelID: "channel", DurationSeconds: 9, Language: LanguageEnglish, VideoPath: "review.mp4",
		Candidate: AudioCandidate{StartSeconds: 0, PayoffSeconds: 4, EndSeconds: 9, Reason: "x", Confidence: 0.9},
	})
	if err != nil || rejected.Approved || rejected.Why != "The answer is cut off." || rejected.StartSeconds != 0 || rejected.EndSeconds != 9 {
		t.Fatalf("rejected = %#v err=%v", rejected, err)
	}
	prompt, _ := contentMedia(t, decodeRequestMap(t, doer.bodies[0]))
	if !strings.Contains(prompt, "descriptions in English") || !strings.Contains(prompt, "Corte breve sugerido: [0,9]") {
		t.Fatalf("prompt = %s", prompt)
	}
	for i := 0; i < 2; i++ {
		result, err := client.VerifyCandidateVideo(context.Background(), VideoVerificationInput{
			ChannelID: "channel", DurationSeconds: 30, Language: LanguageEnglish, VideoPath: "review.mp4",
			Candidate: AudioCandidate{StartSeconds: 8, PayoffSeconds: 14.5, EndSeconds: 18, Reason: "x", Confidence: 0.9},
		})
		if err != nil || result.Approved || result.Why != "Incomplete setup" || result.StartSeconds != 8 || result.EndSeconds != 18 {
			t.Fatalf("reject %d = %#v, %v", i, result, err)
		}
	}
	rounded, err := client.VerifyCandidateVideo(context.Background(), VideoVerificationInput{
		ChannelID: "channel", DurationSeconds: 29.4, Language: LanguageEnglish, VideoPath: "review.mp4",
		Candidate: AudioCandidate{StartSeconds: 8, PayoffSeconds: 14.5, EndSeconds: 18, Reason: "x", Confidence: 0.9},
	})
	if err != nil || rounded.EndSeconds != 29.4 {
		t.Fatalf("rounded video = %#v, %v", rounded, err)
	}
	audioCandidate, err := client.AnalyzeVodAudioForClipMoments(context.Background(), AudioAnalysisInput{
		ChannelID: "channel", DurationSeconds: 29.4, CoreStartSeconds: 15, CoreEndSeconds: 29.4,
		Language: LanguageEnglish, AudioPath: "scan.mp3",
	})
	if err != nil || len(audioCandidate) != 1 || audioCandidate[0].EndSeconds != 29.4 {
		t.Fatalf("rounded audio = %#v, %v", audioCandidate, err)
	}
	beforeRequests := len(doer.requests)
	if _, err := client.AnalyzeVodAudioForClipMoments(context.Background(), AudioAnalysisInput{
		ChannelID: "channel", DurationSeconds: 330, CoreStartSeconds: 15, CoreEndSeconds: 331,
		Language: LanguageEnglish, AudioPath: "scan.mp3",
	}); err == nil || !strings.Contains(err.Error(), "audio core") {
		t.Fatalf("invalid core error = %v", err)
	}
	if _, err := client.VerifyCandidateVideo(context.Background(), VideoVerificationInput{
		ChannelID: "channel", DurationSeconds: 30, Language: LanguageEnglish, VideoPath: "review.mp4",
		Candidate: AudioCandidate{StartSeconds: 8, PayoffSeconds: 19, EndSeconds: 18, Reason: "x", Confidence: 0.9},
	}); err == nil || !strings.Contains(err.Error(), "video candidate") {
		t.Fatalf("invalid candidate error = %v", err)
	}
	if len(doer.requests) != beforeRequests {
		t.Fatal("invalid input reached provider")
	}
}

func TestOpenRouterPermanentErrorsAndProviderMismatch(t *testing.T) {
	client, doer, _, _ := testOpenRouter(t, nil,
		completionResponse("Meta", map[string]any{"moments": []any{}}),
		stubResponse{body: `{"choices":[]}`},
		stubResponse{body: jsonResponseBody("Meta", stringPtrForTest("other"), mustJSON(t, map[string]any{
			"decision": "reject", "reason": "x",
		}), "stop")},
		stubResponse{status: 413, body: "private response"},
	)
	audioInput := AudioAnalysisInput{ChannelID: "channel", DurationSeconds: 330, CoreStartSeconds: 15, CoreEndSeconds: 315, Language: LanguageEnglish, AudioPath: "scan.mp3"}
	videoInput := VideoVerificationInput{ChannelID: "channel", DurationSeconds: 30, Language: LanguageSpanish, VideoPath: "review.mp4",
		Candidate: AudioCandidate{StartSeconds: 8, PayoffSeconds: 14.5, EndSeconds: 18, Reason: "x", Confidence: 0.9}}
	if _, err := client.AnalyzeVodAudioForClipMoments(context.Background(), audioInput); err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Fatalf("wrong provider error = %v", err)
	}
	if _, err := client.VerifyCandidateVideo(context.Background(), videoInput); err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Fatalf("missing provider error = %v", err)
	}
	if _, err := client.VerifyCandidateVideo(context.Background(), videoInput); err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Fatalf("wrong model error = %v", err)
	}
	if _, err := client.AnalyzeVodAudioForClipMoments(context.Background(), audioInput); err == nil || err.Error() != "OpenRouter clip audio request failed (HTTP 413)" {
		t.Fatalf("permanent HTTP error = %v", err)
	}
	if len(doer.requests) != 4 {
		t.Fatalf("permanent errors retried: requests=%d", len(doer.requests))
	}
	noKeyClient, noKeyDoer, _, _ := testOpenRouter(t, nil, completionResponse("Alibaba", map[string]any{"moments": []any{}}))
	noKeyClient.Vars = platform.MapVars{}
	if _, err := noKeyClient.AnalyzeVodAudioForClipMoments(context.Background(), audioInput); err == nil || !strings.Contains(err.Error(), "OPENROUTER_API_KEY") {
		t.Fatalf("missing key error = %v", err)
	}
	if len(noKeyDoer.requests) != 0 {
		t.Fatal("missing key made provider request")
	}
}

func TestOpenRouterSharedRetryBudgetAndUsageLog(t *testing.T) {
	verdict := map[string]any{"decision": "keep", "start": 5.0, "payoff": 17.0, "end": 23.0, "reason": "El gato interrumpe el salto y provoca la risa."}
	client, doer, clock, logger := testOpenRouter(t, nil,
		stubResponse{status: 429, body: "private"},
		completionResponse("Alibaba", map[string]any{"moments": []any{}}),
		stubResponse{body: jsonResponseBody("Meta", nil, mustJSON(t, map[string]any{
			"decision": "keep", "start": 5.0, "payoff": 17.0, "end": 17.5, "reason": "x",
		}), "stop")},
		stubResponse{body: jsonResponseBody("Meta", nil, mustJSON(t, verdict), "stop")},
		stubResponse{err: errors.New("private data")},
		completionResponse("Alibaba", "private malformed JSON"),
	)
	activeChecks := 0
	audioInput := AudioAnalysisInput{
		ChannelID: "channel", DurationSeconds: 330, CoreStartSeconds: 15, CoreEndSeconds: 315,
		Language: LanguageEnglish, AudioPath: "scan.mp3",
		AssertActive: func(context.Context) error { activeChecks++; return nil },
	}
	candidates, err := client.AnalyzeVodAudioForClipMoments(context.Background(), audioInput)
	if err != nil || len(candidates) != 0 {
		t.Fatalf("rate-limit retry = %#v, %v", candidates, err)
	}
	if activeChecks != 2 {
		t.Fatalf("active checks = %d, want 2", activeChecks)
	}
	sleeps := clock.Sleeps()
	if len(sleeps) < 1 || sleeps[0] != 30*time.Second {
		t.Fatalf("first retry wait = %#v", sleeps)
	}
	if len(doer.bodies) < 2 || string(doer.bodies[0]) != string(doer.bodies[1]) {
		t.Fatal("retry changed request body")
	}
	videoInput := VideoVerificationInput{
		ChannelID: "channel", DurationSeconds: 30, Language: LanguageSpanish, VideoPath: "review.mp4",
		Candidate: AudioCandidate{StartSeconds: 8, PayoffSeconds: 14.5, EndSeconds: 18, Reason: "x", Confidence: 0.9},
	}
	verified, err := client.VerifyCandidateVideo(context.Background(), videoInput)
	if err != nil || !verified.Approved {
		t.Fatalf("invalid response retry = %#v, %v", verified, err)
	}
	_, err = client.AnalyzeVodAudioForClipMoments(context.Background(), audioInput)
	if err == nil || err.Error() != "OpenRouter clip audio request failed or returned invalid data after two attempts" {
		t.Fatalf("exhausted retry error = %v", err)
	}
	if len(doer.requests) != 6 {
		t.Fatalf("requests = %d, want 6", len(doer.requests))
	}
	if len(logger.Entries()) != 0 {
		t.Fatalf("unexpected logs without usage: %#v", logger.Entries())
	}
}

func TestOpenRouterMalformedResponsesNeverSucceed(t *testing.T) {
	keep := map[string]any{"decision": "keep", "start": 10.0, "payoff": 15.0, "end": 18.0, "title": "Titulo", "score": 90.0}
	invalidAudio := []any{
		map[string]any{},
		map[string]any{"moments": map[string]any{}},
		map[string]any{"moments": []any{nil}},
		map[string]any{"moments": []any{map[string]any{"decision": "maybe"}}},
		map[string]any{"moments": []any{map[string]any{"decision": "keep", "start": 10.0, "payoff": 15.0, "end": 18.0, "title": "Titulo", "score": 101.0}}},
		map[string]any{"moments": []any{map[string]any{"decision": "keep", "start": 10.0, "payoff": nil, "end": 18.0, "title": "Titulo", "score": 90.0}}},
		map[string]any{"moments": []any{map[string]any{"decision": "keep", "start": 10.0, "payoff": 15.0, "end": 331.0, "title": "Titulo", "score": 90.0}}},
		map[string]any{"moments": []any{map[string]any{"decision": "keep", "start": 15.0, "payoff": 16.0, "end": 18.0, "title": "Titulo", "score": 90.0}}},
		map[string]any{"moments": []any{map[string]any{"decision": "keep", "start": 10.0, "payoff": 15.0, "end": 18.0, "title": " ", "score": 90.0}}},
		map[string]any{"moments": []any{keep, map[string]any{"decision": "keep", "start": "10", "payoff": 15.0, "end": 18.0, "title": "Titulo", "score": 90.0}}},
	}
	responses := make([]stubResponse, 0, len(invalidAudio)*2)
	for _, value := range invalidAudio {
		responses = append(responses, completionResponse("Alibaba", value), completionResponse("Alibaba", value))
	}
	client, doer, _, _ := testOpenRouter(t, nil, responses...)
	audioInput := AudioAnalysisInput{ChannelID: "channel", DurationSeconds: 330, CoreStartSeconds: 15, CoreEndSeconds: 315, Language: LanguageEnglish, AudioPath: "scan.mp3"}
	for range invalidAudio {
		if _, err := client.AnalyzeVodAudioForClipMoments(context.Background(), audioInput); err == nil || !strings.Contains(err.Error(), "invalid data") {
			t.Fatalf("invalid audio error = %v", err)
		}
	}
	if len(doer.requests) != len(invalidAudio)*2 {
		t.Fatalf("invalid audio requests = %d", len(doer.requests))
	}

	invalidVideo := []stubResponse{
		{body: jsonResponseBody("Meta", nil, mustJSON(t, map[string]any{"decision": "keep", "start": 5.0, "payoff": 17.0, "end": 23.0, "reason": "x"}), "length")},
		{body: jsonResponseBody("Meta", nil, mustJSON(t, map[string]any{"decision": true, "start": 5.0, "payoff": 17.0, "end": 23.0, "reason": "x"}), "stop")},
		{body: jsonResponseBody("Meta", nil, mustJSON(t, map[string]any{"decision": "keep", "start": -1.0, "payoff": 17.0, "end": 23.0, "reason": "x"}), "stop")},
		{body: jsonResponseBody("Meta", nil, mustJSON(t, map[string]any{"decision": "keep", "start": 5.0, "payoff": 17.0, "end": 31.0, "reason": "x"}), "stop")},
		{body: jsonResponseBody("Meta", nil, mustJSON(t, map[string]any{"decision": "keep", "start": 5.0, "payoff": 17.0, "end": 23.0, "reason": ""}), "stop")},
		{body: jsonResponseBody("Meta", nil, mustJSON(t, map[string]any{"decision": "keep", "start": 5.0, "payoff": 4.0, "end": 23.0, "reason": "x"}), "stop")},
	}
	videoResponses := make([]stubResponse, 0, len(invalidVideo)*2)
	for _, response := range invalidVideo {
		videoResponses = append(videoResponses, response, response)
	}
	videoClient, _, _, _ := testOpenRouter(t, nil, videoResponses...)
	videoInput := VideoVerificationInput{
		ChannelID: "channel", DurationSeconds: 30, Language: LanguageSpanish, VideoPath: "review.mp4",
		Candidate: AudioCandidate{StartSeconds: 8, PayoffSeconds: 14.5, EndSeconds: 18, Reason: "x", Confidence: 0.9},
	}
	for range invalidVideo {
		if _, err := videoClient.VerifyCandidateVideo(context.Background(), videoInput); err == nil || !strings.Contains(err.Error(), "invalid data") {
			t.Fatalf("invalid video error = %v", err)
		}
	}
}

func TestOpenRouterLostLeaseAbortsRetryAndUsageLogsAreBounded(t *testing.T) {
	client, doer, _, _ := testOpenRouter(t, nil, stubResponse{status: 503, body: "unavailable"})
	checks := 0
	_, err := client.VerifyCandidateVideo(context.Background(), VideoVerificationInput{
		ChannelID: "channel", DurationSeconds: 30, Language: LanguageSpanish, VideoPath: "review.mp4",
		Candidate: AudioCandidate{StartSeconds: 8, PayoffSeconds: 14.5, EndSeconds: 18, Reason: "x", Confidence: 0.9},
		AssertActive: func(context.Context) error {
			checks++
			if checks > 1 {
				return errors.New("lease lost")
			}
			return nil
		},
	})
	if err == nil || !strings.Contains(err.Error(), "lease lost") || len(doer.requests) != 1 {
		t.Fatalf("lost lease err=%v requests=%d", err, len(doer.requests))
	}

	usageResponse := stubResponse{body: `{"provider":"Alibaba","usage":{"cost":0.00041,"prompt_tokens":120,"completion_tokens":18,"details":"private"},"choices":[{"finish_reason":"stop","message":{"content":"private text"}}]}`}
	logClient, _, _, logger := testOpenRouter(t, nil,
		usageResponse,
		completionResponse("Alibaba", map[string]any{"moments": []any{}}),
	)
	_, err = logClient.AnalyzeVodAudioForClipMoments(context.Background(), AudioAnalysisInput{
		ChannelID: "channel", RecommendationID: "", DurationSeconds: 330, CoreStartSeconds: 15, CoreEndSeconds: 315,
		Language: LanguageEnglish, AudioPath: "scan.mp3",
	})
	if err != nil {
		t.Fatal(err)
	}
	entries := logger.Entries()
	if len(entries) != 1 {
		t.Fatalf("usage logs = %#v", entries)
	}
	entry := entries[0]
	if entry.Level != "info" || entry.Worker != "clip_recommendations" || entry.Message != "OpenRouter clip usage" {
		t.Fatalf("usage log entry = %#v", entry)
	}
	if entry.Fields["should"] != nil {
		t.Fatal("unexpected field")
	}
	if entry.Fields["model"] != ClipAudioModelID || entry.Fields["provider"] != "alibaba" ||
		entry.Fields["costUsd"] != 0.00041 || entry.Fields["promptTokens"] != 120.0 || entry.Fields["completionTokens"] != 18.0 {
		t.Fatalf("usage fields = %#v", entry.Fields)
	}
	elapsed, ok := entry.Fields["elapsedMs"].(int64)
	if !ok || elapsed < 0 {
		t.Fatalf("elapsedMs = %#v", entry.Fields["elapsedMs"])
	}
	logJSON := logger.JSON()
	if strings.Contains(logJSON, "private") || strings.Contains(logJSON, "test-key") || strings.Contains(logJSON, "YWJj") {
		t.Fatalf("usage log leaked sensitive data: %s", logJSON)
	}
}

func TestOpenRouterMultibyteDisplayTextIsRuneSafe(t *testing.T) {
	long := strings.Repeat("ñ😀é", 200) // 600 runes, 1600 bytes
	got := displayText("  \t" + long + "\n ")
	if got != strings.Repeat("ñ😀é", 166)+"ñ😀" {
		t.Fatalf("displayText rune truncation mismatch: runes=%d", len([]rune(got)))
	}
	parsed, err := parseAudioResponse(map[string]any{"moments": []any{map[string]any{
		"decision": " KEEP ", "start": 0.0, "payoff": 2.0, "end": 6.0,
		"title": "  reacción   del   chat 😀  ", "score": 88.0,
	}}}, AudioAnalysisInput{DurationSeconds: 10, CoreStartSeconds: 0, CoreEndSeconds: 10})
	if err != nil || len(parsed) != 1 || parsed[0].Reason != "reacción del chat 😀" {
		t.Fatalf("multibyte audio parse = %#v, %v", parsed, err)
	}
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func stringPtrForTest(value string) *string { return &value }

func reflectCandidatesEqual(a, b []AudioCandidate) bool {
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
