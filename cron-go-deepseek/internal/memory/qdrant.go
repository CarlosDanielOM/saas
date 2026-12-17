package memory

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"dimacron/internal/doc"
	"dimacron/internal/integrations/qdrant"
	"dimacron/internal/platform"
)

// QdrantError describes a Qdrant REST failure without leaking bodies or URLs.
// It aliases the shared transport's error type so callers see one shape.
type QdrantError = qdrant.RequestError

// QdrantClient is the stream memory adapter over the shared Qdrant transport.
type QdrantClient struct {
	client *qdrant.Client
}

// NewQdrantClient validates QDRANT_HOST, QDRANT_PORT and QDRANT_API_KEY.
func NewQdrantClient(vars platform.Vars, doer platform.Doer) (*QdrantClient, error) {
	shared, err := qdrant.NewClient(vars, doer)
	if err != nil {
		return nil, err
	}
	if doer == nil {
		return nil, errors.New("Qdrant HTTP client is not configured")
	}
	return &QdrantClient{client: shared}, nil
}

func (c *QdrantClient) request(ctx context.Context, method, path string, body any) (any, error) {
	if c == nil || c.client == nil {
		return nil, &QdrantError{Name: "TypeError", Message: "http client is not configured"}
	}
	return c.client.Request(ctx, method, path, body)
}

type qdrantCountRequest struct {
	Filter any  `json:"filter,omitempty"`
	Exact  bool `json:"exact"`
}

// CountPoints calls POST /collections/{collection}/points/count.
func (c *QdrantClient) CountPoints(ctx context.Context, collection string, filter any, exact bool) (int64, error) {
	root, err := c.request(ctx, http.MethodPost, qdrant.CollectionPath(collection, "/points/count"), qdrantCountRequest{Filter: filter, Exact: exact})
	if err != nil {
		return 0, err
	}
	result := doc.Map(root, "result")
	if result == nil {
		return 0, &QdrantError{Name: "Error", Message: "Result came uninitialized"}
	}
	countValue := doc.Get(result, "count")
	count, ok := qdrant.NonNegativeInt(countValue)
	if !ok {
		return 0, &QdrantError{Name: "TypeError", Message: "count is not a non-negative integer"}
	}
	return count, nil
}

// ScrollPoints calls POST /collections/{collection}/points/scroll and returns
// the result points payloads as decoded documents.
func (c *QdrantClient) ScrollPoints(ctx context.Context, collection string, request map[string]any) ([]map[string]any, error) {
	root, err := c.request(ctx, http.MethodPost, qdrant.CollectionPath(collection, "/points/scroll"), request)
	if err != nil {
		return nil, err
	}
	result := doc.Map(root, "result")
	if result == nil {
		return nil, &QdrantError{Name: "TypeError", Message: "result is not iterable"}
	}
	rawPoints := doc.Get(result, "points")
	if rawPoints == nil {
		return []map[string]any{}, nil
	}
	points := doc.Array(rawPoints)
	if points == nil {
		return nil, &QdrantError{Name: "TypeError", Message: "result points is not iterable"}
	}
	out := make([]map[string]any, 0, len(points))
	for _, item := range points {
		if point := doc.Map(item); point != nil {
			out = append(out, point)
		}
	}
	return out, nil
}

// RetrievePoints calls POST /collections/{collection}/points with ids.
func (c *QdrantClient) RetrievePoints(ctx context.Context, collection string, id int64) ([]map[string]any, error) {
	request := map[string]any{
		"ids":          []any{id},
		"with_payload": true,
		"with_vector":  false,
	}
	root, err := c.request(ctx, http.MethodPost, qdrant.CollectionPath(collection, "/points"), request)
	if err != nil {
		return nil, err
	}
	result := doc.Array(root, "result")
	if result == nil {
		return []map[string]any{}, nil
	}
	out := make([]map[string]any, 0, len(result))
	for _, item := range result {
		if point := doc.Map(item); point != nil {
			out = append(out, point)
		}
	}
	return out, nil
}

// UpsertPoints calls PUT /collections/{collection}/points?wait=true.
func (c *QdrantClient) UpsertPoints(ctx context.Context, collection string, points []any) error {
	_, err := c.request(ctx, http.MethodPut, qdrant.CollectionPath(collection, "/points?wait=true"), map[string]any{"points": points})
	return err
}

// DeletePoints calls POST /collections/{collection}/points/delete?wait=true
// with a points selector.
func (c *QdrantClient) DeletePoints(ctx context.Context, collection string, ids []int64) error {
	_, err := c.request(ctx, http.MethodPost, qdrant.CollectionPath(collection, "/points/delete?wait=true"), map[string]any{"points": ids})
	return err
}

// DeletePointsByFilter calls POST /collections/{collection}/points/delete?wait=true
// with a filter selector.
func (c *QdrantClient) DeletePointsByFilter(ctx context.Context, collection string, filter any) error {
	_, err := c.request(ctx, http.MethodPost, qdrant.CollectionPath(collection, "/points/delete?wait=true"), map[string]any{"filter": filter})
	return err
}

// GenerateQdrantPointID mirrors qdrant_point_id.ts: first 32 bits of md5 of
// `${namespace}:${entityID}:${timestamp}`.
func GenerateQdrantPointID(namespace, entityID string, timestamp int64) int64 {
	sum := md5.Sum([]byte(fmt.Sprintf("%s:%s:%d", namespace, entityID, timestamp)))
	encoded := hex.EncodeToString(sum[:])
	parsed, _ := strconv.ParseUint(encoded[:8], 16, 32)
	return int64(parsed)
}

// QdrantPointBelongsToMemory mirrors qdrantPointBelongsToMemory.
func QdrantPointBelongsToMemory(payload map[string]any, memoryID, channelID string) bool {
	return doc.String(payload, "memory_id") == memoryID && doc.String(payload, "channel_id") == channelID
}

// EmbeddingUpsertParams mirrors IUpsertChannelMemoryParams.
type EmbeddingUpsertParams struct {
	QdrantPointID   int64
	MemoryID        string
	ChannelID       string
	MemoryType      string
	Status          string
	Risk            string
	Confidence      float64
	SubjectScope    string
	SubjectUsername string
	SubjectUserID   string
	Content         string
	Summary         string
	CreatedAtUnix   int64
	UpdatedAtUnix   int64
}

// EmbeddingGenerator generates one vector; *EmbeddingsClient implements it.
type EmbeddingGenerator interface {
	GenerateEmbedding(ctx context.Context, text, model, kind string) EmbeddingResult
}

// EmbeddingResult mirrors IEmbeddingResult in lfm2_embeddings.
type EmbeddingResult struct {
	Error     bool
	Message   string
	Embedding []float64
	Model     string
	Tokens    int64
}

// UpsertChannelMemoryEmbedding mirrors upsertChannelMemoryEmbedding.
func UpsertChannelMemoryEmbedding(ctx context.Context, client *QdrantClient, generator EmbeddingGenerator, params EmbeddingUpsertParams) error {
	if params.QdrantPointID < 0 || params.MemoryID == "" || params.ChannelID == "" {
		return errors.New("Missing or invalid qdrantPointID, memoryId, or channelID")
	}
	points, err := client.RetrievePoints(ctx, QdrantMemoriesCollection, params.QdrantPointID)
	if err != nil {
		return errors.New("Failed to upsert channel memory embedding")
	}
	if len(points) > 0 {
		payload := doc.Map(points[0], "payload")
		if payload == nil {
			payload = map[string]any{}
		}
		if !QdrantPointBelongsToMemory(payload, params.MemoryID, params.ChannelID) {
			return errors.New("Qdrant point ID collision detected; refusing to overwrite another memory")
		}
	}
	embeddingInput := strings.TrimSpace(strings.TrimSpace(params.Summary) + "\n" + strings.TrimSpace(params.Content))
	if embeddingInput == "" {
		return errors.New("Memory content is empty")
	}
	result := generator.GenerateEmbedding(ctx, embeddingInput, "lfm2.5-embedding-350m", "document")
	if result.Error || len(result.Embedding) == 0 {
		message := result.Message
		if message == "" {
			message = "Failed to generate memory embedding"
		}
		return errors.New(message)
	}
	point := map[string]any{
		"id":     params.QdrantPointID,
		"vector": result.Embedding,
		"payload": map[string]any{
			"memory_id":        params.MemoryID,
			"channel_id":       params.ChannelID,
			"memory_type":      params.MemoryType,
			"status":           params.Status,
			"risk":             params.Risk,
			"confidence":       params.Confidence,
			"subject_scope":    params.SubjectScope,
			"subject_username": params.SubjectUsername,
			"subject_user_id":  params.SubjectUserID,
			"content":          params.Content,
			"summary":          params.Summary,
			"created_at":       params.CreatedAtUnix,
			"updated_at":       params.UpdatedAtUnix,
		},
	}
	if err := client.UpsertPoints(ctx, QdrantMemoriesCollection, []any{point}); err != nil {
		return errors.New("Failed to upsert channel memory embedding")
	}
	return nil
}

// DeleteChannelMemoryEmbedding mirrors deleteChannelMemoryEmbedding.
func DeleteChannelMemoryEmbedding(ctx context.Context, client *QdrantClient, qdrantPointID int64, channelID, memoryID string) error {
	if qdrantPointID < 0 {
		return errors.New("Missing or invalid qdrantPointID")
	}
	points, err := client.RetrievePoints(ctx, QdrantMemoriesCollection, qdrantPointID)
	if err != nil {
		return errors.New("Failed to delete channel memory embedding")
	}
	if len(points) == 0 {
		return nil
	}
	payload := doc.Map(points[0], "payload")
	if payload == nil {
		payload = map[string]any{}
	}
	if memoryID != "" && !QdrantPointBelongsToMemory(payload, memoryID, channelID) {
		return errors.New("Qdrant point ID collision detected; refusing to delete another memory")
	}
	if err := client.DeletePoints(ctx, QdrantMemoriesCollection, []int64{qdrantPointID}); err != nil {
		return errors.New("Failed to delete channel memory embedding")
	}
	return nil
}
