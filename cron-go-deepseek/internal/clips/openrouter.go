package clips

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

const (
	openRouterChatURL = "https://openrouter.ai/api/v1/chat/completions"
	openRouterMaxBody = 8 << 20
)

// PermanentRequestError marks failures that must not be retried.
type PermanentRequestError struct {
	Message string
}

func (e *PermanentRequestError) Error() string { return e.Message }

type rateLimitError struct{}

func (e *rateLimitError) Error() string { return "OpenRouter clip rate limited" }

// AudioAnalysisInput mirrors AudioRequest.
type AudioAnalysisInput struct {
	ChannelID        string
	RecommendationID string
	DurationSeconds  float64
	Language         ClipRecommendationLanguage
	AudioPath        string
	CoreStartSeconds float64
	CoreEndSeconds   float64
	AssertActive     func(context.Context) error
}

// VideoVerificationInput mirrors VideoRequest.
type VideoVerificationInput struct {
	ChannelID        string
	RecommendationID string
	DurationSeconds  float64
	Language         ClipRecommendationLanguage
	VideoPath        string
	Candidate        AudioCandidate
	AssertActive     func(context.Context) error
}

type clipRequest struct {
	RecommendationID string
	ChannelID        string
	DurationSeconds  float64
	Language         ClipRecommendationLanguage
	AssertActive     func(context.Context) error
}

type routeConfig struct {
	Model     string
	Provider  string
	Reasoning any
}

type audioReasoning struct {
	Enabled bool `json:"enabled"`
}

type videoReasoning struct {
	Effort  string `json:"effort"`
	Exclude bool   `json:"exclude"`
}

var clipRoutes = map[string]routeConfig{
	"audio": {
		Model:     ClipAudioModelID,
		Provider:  "alibaba",
		Reasoning: audioReasoning{Enabled: false},
	},
	"video": {
		Model:     ClipVideoModelID,
		Provider:  "meta",
		Reasoning: videoReasoning{Effort: "low", Exclude: true},
	},
}

type providerSpec struct {
	Only           []string `json:"only"`
	DataCollection string   `json:"data_collection"`
	AllowFallbacks bool     `json:"allow_fallbacks"`
}

type responseFormatSpec struct {
	Type string `json:"type"`
}

type messageSpec struct {
	Role    string `json:"role"`
	Content []any  `json:"content"`
}

type textContentSpec struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type audioDataSpec struct {
	Data   string `json:"data"`
	Format string `json:"format"`
}

type audioContentSpec struct {
	Type       string        `json:"type"`
	InputAudio audioDataSpec `json:"input_audio"`
}

type videoURLSpec struct {
	URL string `json:"url"`
}

type videoContentSpec struct {
	Type     string       `json:"type"`
	VideoURL videoURLSpec `json:"video_url"`
}

type openRouterRequestSpec struct {
	Model          string             `json:"model"`
	Reasoning      any                `json:"reasoning"`
	User           string             `json:"user"`
	Provider       providerSpec       `json:"provider"`
	Messages       []messageSpec      `json:"messages"`
	ResponseFormat responseFormatSpec `json:"response_format"`
	MaxTokens      int                `json:"max_tokens"`
}

// OpenRouterClient ports openrouter_clip_recommendations.client.ts over
// env.HTTP. Cache stores exact-request parsed checkpoints; Clock provides
// retry waits and usage elapsed time.
type OpenRouterClient struct {
	Doer     platform.Doer
	Vars     platform.Vars
	Log      platform.Logger
	Clock    platform.Clock
	Cache    CheckpointCache
	ReadFile func(path string) ([]byte, error)
}

func (c *OpenRouterClient) vars() platform.Vars {
	if c != nil && c.Vars != nil {
		return c.Vars
	}
	return platform.OSVars{}
}

func (c *OpenRouterClient) readFile(path string) ([]byte, error) {
	if c != nil && c.ReadFile != nil {
		return c.ReadFile(path)
	}
	return os.ReadFile(path)
}

func (c *OpenRouterClient) logUsage(ctx context.Context, input clipRequest, mode string, route routeConfig, started time.Time, usage any) {
	if c == nil || c.Log == nil {
		return
	}
	fields := map[string]any{
		"model":     route.Model,
		"provider":  route.Provider,
		"elapsedMs": ClockNow(c.Clock).Sub(started).Milliseconds(),
	}
	if input.RecommendationID != "" {
		fields["recommendationID"] = input.RecommendationID
	}
	if usageMap, ok := usage.(map[string]any); ok {
		if cost, ok := mapNumber(usageMap, "cost"); ok {
			fields["costUsd"] = cost
		} else if costValue, exists := usageMap["cost"]; exists {
			if number, ok := jsonFiniteNumber(costValue); ok {
				fields["costUsd"] = number
			}
		}
		if number, ok := jsonFiniteNumber(usageMap["prompt_tokens"]); ok {
			fields["promptTokens"] = number
		}
		if number, ok := jsonFiniteNumber(usageMap["completion_tokens"]); ok {
			fields["completionTokens"] = number
		}
	}
	_ = c.Log.Log(ctx, platform.LogLevelInfo, "clip_recommendations", "OpenRouter clip usage", fields,
		platform.LogOptions{
			Destination: platform.LogDestinationConsole,
			ChannelID:   input.ChannelID,
		})
}

func (c *OpenRouterClient) requestCompletion(
	ctx context.Context,
	mode string,
	body []byte,
	input clipRequest,
) (any, error) {
	route := clipRoutes[mode]
	started := ClockNow(c.Clock)
	if c == nil || c.Doer == nil {
		return nil, errors.New("OpenRouter HTTP client is not configured")
	}
	requestCtx, cancel := context.WithTimeout(ctx, ClipOpenRouterTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(requestCtx, http.MethodPost, openRouterChatURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	apiKey := c.vars().Get("OPENROUTER_API_KEY")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("HTTP-Referer", "https://domdimabot.com")
	req.Header.Set("X-Title", "DomDimaBot")
	response, err := c.Doer.Do(req)
	if err != nil {
		return nil, err
	}
	if response == nil {
		return nil, errors.New("OpenRouter request returned no response")
	}
	if response.Body == nil {
		return nil, errors.New("OpenRouter response returned no body")
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64*1024))
		status := response.StatusCode
		if status == 429 {
			return nil, &rateLimitError{}
		}
		if status == 408 || status >= 500 {
			return nil, errors.New("Transient OpenRouter failure")
		}
		return nil, &PermanentRequestError{Message: fmt.Sprintf("OpenRouter clip %s request failed (HTTP %d)", mode, status)}
	}
	raw, readErr := io.ReadAll(io.LimitReader(response.Body, openRouterMaxBody+1))
	if readErr != nil {
		return nil, readErr
	}
	if len(raw) > openRouterMaxBody {
		return nil, errors.New("OpenRouter response body is too large")
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, err
	}
	payload, _ := decoded.(map[string]any)
	if payload == nil {
		payload = map[string]any{}
	}
	var choice map[string]any
	if choices, ok := payload["choices"].([]any); ok && len(choices) > 0 {
		choice, _ = choices[0].(map[string]any)
	}
	if JSTruthy(payload["error"]) || (choice != nil && JSTruthy(choice["error"])) {
		return nil, errors.New("OpenRouter completion failed")
	}
	providerValue, providerOK := payload["provider"].(string)
	if !providerOK || strings.ToLower(providerValue) != route.Provider {
		return nil, &PermanentRequestError{Message: fmt.Sprintf("OpenRouter clip %s provider or model mismatch", mode)}
	}
	if modelValue, exists := payload["model"]; exists {
		modelText, ok := modelValue.(string)
		if !ok || modelText != route.Model {
			return nil, &PermanentRequestError{Message: fmt.Sprintf("OpenRouter clip %s provider or model mismatch", mode)}
		}
	}
	if usage, exists := payload["usage"]; exists && JSTruthy(usage) {
		c.logUsage(ctx, input, mode, route, started, usage)
	}
	if choice == nil {
		return nil, errors.New("Incomplete clip response")
	}
	finishReason, finishOK := choice["finish_reason"].(string)
	message, _ := choice["message"].(map[string]any)
	contentValue, contentOK := message["content"].(string)
	if !finishOK || finishReason != "stop" || !contentOK {
		return nil, errors.New("Incomplete clip response")
	}
	trimmed := strings.TrimSpace(contentValue)
	fenced := fencedJSONPattern.FindStringSubmatch(trimmed)
	if len(fenced) == 2 {
		trimmed = fenced[1]
	}
	var parsed any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return nil, err
	}
	return parsed, nil
}

var fencedJSONPattern = regexp.MustCompile("(?is)^```(?:json)?\\s*([\\s\\S]*?)\\s*```$")

func callOpenRouter[T any](
	ctx context.Context,
	client *OpenRouterClient,
	input clipRequest,
	mode string,
	path string,
	prompt string,
	parse func(any) (T, error),
) (T, error) {
	var zero T
	ctx = ensureContext(ctx)
	if client == nil {
		return zero, errors.New("OpenRouter client is not configured")
	}
	apiKey := client.vars().Get("OPENROUTER_API_KEY")
	if apiKey == "" {
		return zero, &PermanentRequestError{Message: "OPENROUTER_API_KEY is required for clip recommendations"}
	}
	route := clipRoutes[mode]
	data, err := client.readFile(path)
	if err != nil {
		return zero, err
	}
	encodedMedia := base64.StdEncoding.EncodeToString(data)
	if len(encodedMedia) > ClipMediaUploadLimit {
		return zero, &PermanentRequestError{Message: "Clip media exceeds the upload limit"}
	}
	var media any
	if mode == "audio" {
		media = audioContentSpec{
			Type:       "input_audio",
			InputAudio: audioDataSpec{Data: encodedMedia, Format: "mp3"},
		}
	} else {
		media = videoContentSpec{
			Type:     "video_url",
			VideoURL: videoURLSpec{URL: "data:video/mp4;base64," + encodedMedia},
		}
	}
	requestSpec := openRouterRequestSpec{
		Model:     route.Model,
		Reasoning: route.Reasoning,
		User:      input.ChannelID,
		Provider: providerSpec{
			Only:           []string{route.Provider},
			DataCollection: "deny",
			AllowFallbacks: false,
		},
		Messages: []messageSpec{{
			Role: "user",
			Content: []any{
				textContentSpec{Type: "text", Text: prompt},
				media,
			},
		}},
		ResponseFormat: responseFormatSpec{Type: "json_object"},
		MaxTokens:      ClipOpenRouterMaxTokens,
	}
	body, err := MarshalJSONNoEscape(requestSpec)
	if err != nil {
		return zero, err
	}
	return Checkpoint(ctx, client.Cache, input.RecommendationID, string(body), func() (T, error) {
		for attempt := 0; ; attempt++ {
			if input.AssertActive != nil {
				if err := input.AssertActive(ctx); err != nil {
					return zero, err
				}
			}
			parsedValue, callErr := func() (T, error) {
				rawResponse, requestErr := client.requestCompletion(ctx, mode, body, input)
				if requestErr != nil {
					return zero, requestErr
				}
				return parse(rawResponse)
			}()
			if callErr == nil {
				return parsedValue, nil
			}
			var permanent *PermanentRequestError
			if errors.As(callErr, &permanent) {
				return zero, callErr
			}
			if attempt >= 1 {
				return zero, fmt.Errorf("OpenRouter clip %s request failed or returned invalid data after two attempts", mode)
			}
			delay := time.Second
			var limited *rateLimitError
			if errors.As(callErr, &limited) {
				delay = 30 * time.Second
			}
			if sleepErr := ClockSleep(ctx, client.Clock, delay); sleepErr != nil {
				return zero, sleepErr
			}
		}
	}, input.AssertActive)
}

// AnalyzeVodAudioForClipMoments ports analyzeVodAudioForClipMoments.
func (c *OpenRouterClient) AnalyzeVodAudioForClipMoments(ctx context.Context, input AudioAnalysisInput) ([]AudioCandidate, error) {
	duration := input.DurationSeconds
	lo := input.CoreStartSeconds
	hi := input.CoreEndSeconds
	if !finite(duration) || !finite(lo) || !finite(hi) || duration < 5 || lo < 0 || lo >= hi || hi > duration {
		return nil, errors.New("Invalid local audio core")
	}
	request := clipRequest{
		RecommendationID: input.RecommendationID,
		ChannelID:        input.ChannelID,
		DurationSeconds:  duration,
		Language:         input.Language,
		AssertActive:     input.AssertActive,
	}
	prompt := BuildAudioDiscoveryUserPrompt(AudioDiscoveryPromptInput{
		Language:         input.Language,
		DurationSeconds:  duration,
		CoreStartSeconds: lo,
		CoreEndSeconds:   hi,
	})
	return callOpenRouter(ctx, c, request, "audio", input.AudioPath, prompt, func(data any) ([]AudioCandidate, error) {
		return parseAudioResponse(data, input)
	})
}

// VerifyCandidateVideo ports verifyCandidateVideo.
func (c *OpenRouterClient) VerifyCandidateVideo(ctx context.Context, input VideoVerificationInput) (VideoVerificationResult, error) {
	candidate := input.Candidate
	duration := input.DurationSeconds
	if !finite(candidate.StartSeconds) || !finite(candidate.PayoffSeconds) || !finite(candidate.EndSeconds) || !finite(duration) ||
		duration < 5 || candidate.StartSeconds < 0 || candidate.StartSeconds > candidate.PayoffSeconds ||
		candidate.PayoffSeconds > candidate.EndSeconds || candidate.EndSeconds > duration {
		return VideoVerificationResult{}, errors.New("Invalid local video candidate")
	}
	request := clipRequest{
		RecommendationID: input.RecommendationID,
		ChannelID:        input.ChannelID,
		DurationSeconds:  duration,
		Language:         input.Language,
		AssertActive:     input.AssertActive,
	}
	prompt := BuildVideoVerificationUserPrompt(VideoVerificationPromptInput{
		Language:        input.Language,
		DurationSeconds: duration,
		Candidate:       candidate,
	})
	return callOpenRouter(ctx, c, request, "video", input.VideoPath, prompt, func(data any) (VideoVerificationResult, error) {
		return parseVideoResponse(data, input)
	})
}

func jsonFiniteNumber(value any) (float64, bool) {
	number, ok := value.(float64)
	if !ok || math.IsNaN(number) || math.IsInf(number, 0) {
		return 0, false
	}
	return number, true
}

func displayText(value any) string {
	text, ok := value.(string)
	if !ok {
		return ""
	}
	collapsed := strings.Join(strings.Fields(text), " ")
	return doc.LimitRunes(collapsed, 500)
}

func parseDecision(value any) (string, error) {
	label := strings.ToLower(displayText(value))
	if label == "keep" {
		return "keep", nil
	}
	if label == "reject" || nearMissPattern.MatchString(label) {
		return "reject", nil
	}
	return "", errors.New("Invalid clip decision")
}

var nearMissPattern = regexp.MustCompile(`^near[-_ ]miss$`)

type parsedCut struct {
	StartSeconds  float64
	PayoffSeconds float64
	EndSeconds    float64
}

func parseCut(item map[string]any, duration float64, mode string) (parsedCut, error) {
	start, startOK := jsonFiniteNumber(item["start"])
	payoff, payoffOK := jsonFiniteNumber(item["payoff"])
	rawEnd, endOK := jsonFiniteNumber(item["end"])
	if !startOK || !payoffOK || !endOK {
		return parsedCut{}, errors.New("Invalid local clip range")
	}
	end := rawEnd
	// The last frame of a fractional window can be reported at the next whole second.
	if rawEnd == math.Ceil(duration) {
		end = duration
	}
	if start < 0 || start > payoff || payoff >= end || end > duration ||
		end-start < 5 || end-start > 60 || (mode == "video" && payoff > end-1) {
		return parsedCut{}, errors.New("Invalid local clip range")
	}
	return parsedCut{StartSeconds: start, PayoffSeconds: payoff, EndSeconds: end}, nil
}

func parseAudioResponse(data any, input AudioAnalysisInput) ([]AudioCandidate, error) {
	record, ok := data.(map[string]any)
	if !ok {
		return nil, errors.New("Missing audio moments")
	}
	moments, ok := record["moments"].([]any)
	if !ok {
		return nil, errors.New("Missing audio moments")
	}
	candidates := make([]AudioCandidate, 0)
	for _, rawMoment := range moments {
		moment, ok := rawMoment.(map[string]any)
		if !ok {
			return nil, errors.New("Invalid audio moment")
		}
		// A rejected near-miss need not have usable cut boundaries.
		decision, err := parseDecision(moment["decision"])
		if err != nil {
			return nil, err
		}
		if decision == "reject" {
			continue
		}
		// Ignore context owned by an adjacent core, even if its proposed cut is incomplete.
		if payoff, payoffOK := jsonFiniteNumber(moment["payoff"]); payoffOK && payoff >= 0 && payoff < input.DurationSeconds &&
			(payoff < input.CoreStartSeconds || payoff >= input.CoreEndSeconds) {
			continue
		}
		cut, err := parseCut(moment, input.DurationSeconds, "audio")
		if err != nil {
			return nil, err
		}
		reason := displayText(moment["title"])
		if reason == "" {
			reason = displayText(moment["reason"])
		}
		score, scoreOK := jsonFiniteNumber(moment["score"])
		if reason == "" || !scoreOK || score < 0 || score > 100 {
			return nil, errors.New("Invalid audio recommendation")
		}
		candidates = append(candidates, AudioCandidate{
			StartSeconds:  cut.StartSeconds,
			PayoffSeconds: cut.PayoffSeconds,
			EndSeconds:    cut.EndSeconds,
			Reason:        reason,
			Confidence:    score / 100,
		})
	}
	return candidates, nil
}

func parseVideoResponse(data any, input VideoVerificationInput) (VideoVerificationResult, error) {
	record, ok := data.(map[string]any)
	if !ok {
		return VideoVerificationResult{}, errors.New("Missing video verdict")
	}
	decision, err := parseDecision(record["decision"])
	if err != nil {
		return VideoVerificationResult{}, err
	}
	approved := decision == "keep"
	startSeconds := input.Candidate.StartSeconds
	endSeconds := input.Candidate.EndSeconds
	if approved {
		cut, cutErr := parseCut(record, input.DurationSeconds, "video")
		if cutErr != nil {
			return VideoVerificationResult{}, cutErr
		}
		startSeconds = cut.StartSeconds
		endSeconds = cut.EndSeconds
	}
	why := displayText(record["reason"])
	if why == "" {
		return VideoVerificationResult{}, errors.New("Missing video explanation")
	}
	title := displayText(record["title"])
	return VideoVerificationResult{
		Approved:     approved,
		Why:          why,
		Title:        title,
		StartSeconds: startSeconds,
		EndSeconds:   endSeconds,
	}, nil
}
