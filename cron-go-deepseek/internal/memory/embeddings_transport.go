package memory

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/doc"
)

func defaultEmbeddingModelKind(model, kind string) (string, string) {
	if model == "" {
		model = "lfm2.5-embedding-350m"
	}
	if kind == "" {
		kind = "document"
	}
	return model, kind
}

// sendEmbeddingRequest performs the shared OpenAI-compatible LFM2 request with
// retries and a bounded response body. Single and batch callers share the same
// transport behavior.
func (c *EmbeddingsClient) sendEmbeddingRequest(ctx context.Context, requestBody map[string]any) (*http.Response, []byte, error) {
	encoded, err := marshalJSONNoEscape(requestBody)
	if err != nil {
		return nil, nil, err
	}
	options := fetchRetryOptions{
		retries: c.retries,
		delays:  []time.Duration{1 * time.Second, 3 * time.Second, 5 * time.Second},
		timeout: time.Duration(c.timeout) * time.Millisecond,
		retryOn: map[int]bool{429: true, 500: true, 502: true, 503: true, 504: true},
	}
	resp, err := requestWithRetry(ctx, c.clock, c.doer, http.MethodPost, c.url, map[string]string{
		"Content-Type": "application/json",
	}, encoded, options)
	if err != nil {
		return nil, nil, err
	}
	if resp == nil {
		return nil, nil, errors.New("http response is nil")
	}
	if resp.Body == nil {
		return resp, nil, nil
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, lfm2MaxResponseBytes+1))
	if readErr != nil || len(raw) > lfm2MaxResponseBytes {
		return resp, nil, errors.New("failed to read embeddings response")
	}
	return resp, raw, nil
}

func embeddingHTTPErrorMessage(resp *http.Response) string {
	if resp == nil {
		return "LFM2 API error: 0 "
	}
	statusText := strings.TrimSpace(strings.TrimPrefix(resp.Status, strconv.Itoa(resp.StatusCode)))
	if statusText == "" {
		statusText = http.StatusText(resp.StatusCode)
	}
	return "LFM2 API error: " + strconv.Itoa(resp.StatusCode) + " " + statusText
}

func decodeEmbeddingPayload(raw []byte) (any, bool) {
	var payload any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, false
	}
	return payload, true
}

func embeddingPayloadError(payload any) (string, bool) {
	payloadMap := doc.Map(payload)
	if payloadMap == nil {
		return "", false
	}
	errorObject := doc.Map(payloadMap, "error")
	if errorObject == nil {
		return "", false
	}
	return doc.String(errorObject, "message"), true
}

func decodeEmbeddingVector(raw any) ([]float64, bool) {
	rawVector := doc.Array(raw)
	if rawVector == nil {
		return nil, false
	}
	vector := make([]float64, 0, len(rawVector))
	for _, value := range rawVector {
		number, ok := jsonNumber(value)
		if !ok {
			return nil, false
		}
		vector = append(vector, number)
	}
	return vector, true
}
