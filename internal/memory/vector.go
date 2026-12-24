package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nunseik/memoryctl/schema"
)

type SimilarChunkHit struct {
	Score    float64  `json:"score"`
	Chunk    Chunk    `json:"chunk"`
	ItemID   int64    `json:"item_id"`
	Title    string   `json:"title"`
	ItemType string   `json:"item_type"`
	Status   string   `json:"status"`
	Platform string   `json:"platform,omitempty"`
	Area     string   `json:"area,omitempty"`
	Tags     []string `json:"tags,omitempty"`
}

// InitVectorSchema applies the optional pgvector layer. With an empty path it
// uses the copy embedded in the binary; a path overrides it.
func (s *Store) InitVectorSchema(ctx context.Context, explicitPath string) error {
	sqlText, err := loadSQL(explicitPath, schema.Vector)
	if err != nil {
		return fmt.Errorf("read vector schema file: %w", err)
	}
	return s.execStatements(ctx, sqlText, "apply vector schema statement")
}

// vectorColumnDimensions returns the size of the optional pgvector column, or 0
// if vector-init has not created it.
func (s *Store) vectorColumnDimensions(ctx context.Context) (int, error) {
	var dimensions int
	// For pgvector columns, atttypmod is the declared number of dimensions.
	err := s.pool.QueryRow(ctx, `
		SELECT atttypmod
		FROM pg_attribute
		WHERE attrelid = to_regclass('ops_memory.memory_chunks')
		  AND attname = 'embedding'
		  AND NOT attisdropped
	`).Scan(&dimensions)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("check vector column: %w", err)
	}
	return dimensions, nil
}

func (s *Store) ReplaceChunksForItem(ctx context.Context, projectKey string, itemID int64, chunks []CreateChunkInput) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin chunk transaction: %w", err)
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, `
		DELETE FROM ops_memory.memory_chunks
		WHERE project_key = $1 AND item_id = $2
	`, projectKey, itemID); err != nil {
		return fmt.Errorf("delete old chunks: %w", err)
	}

	for _, chunk := range chunks {
		metadata := chunk.Metadata
		if len(metadata) == 0 {
			metadata = []byte(`{}`)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO ops_memory.memory_chunks (
				project_key, item_id, chunk_index, chunk_text, token_estimate, metadata
			)
			VALUES ($1, $2, $3, $4, $5, $6)
		`, projectKey, itemID, chunk.ChunkIndex, chunk.ChunkText, chunk.TokenEstimate, metadata); err != nil {
			return fmt.Errorf("insert chunk %d: %w", chunk.ChunkIndex, err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit chunk transaction: %w", err)
	}
	return nil
}

func (s *Store) ListChunks(ctx context.Context, projectKey string, onlyWithoutEmbedding bool, embeddingModel string, limit int, offset int) ([]Chunk, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, project_key, item_id, chunk_index, chunk_text,
			token_estimate, COALESCE(embedding_model, ''), embedding_dimensions,
			embedding_json, metadata, created_at
		FROM ops_memory.memory_chunks
		WHERE project_key = $1
		  AND ($2::bool = false OR embedding_json IS NULL)
		  AND ($3::text = '' OR COALESCE(embedding_model, '') = $3 OR embedding_model IS NULL)
		ORDER BY item_id ASC, chunk_index ASC
		LIMIT $4 OFFSET $5
	`, projectKey, onlyWithoutEmbedding, embeddingModel, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("list chunks: %w", err)
	}
	defer rows.Close()

	chunks := make([]Chunk, 0)
	for rows.Next() {
		chunk, err := scanChunk(rows)
		if err != nil {
			return nil, err
		}
		chunks = append(chunks, *chunk)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate chunks: %w", err)
	}
	return chunks, nil
}

func (s *Store) UpdateChunkEmbedding(ctx context.Context, projectKey string, chunkID int64, vector []float32, model string, metadata []byte) (*Chunk, error) {
	if len(metadata) == 0 {
		metadata = []byte(`{}`)
	}
	vectorJSON, err := json.Marshal(vector)
	if err != nil {
		return nil, fmt.Errorf("encode embedding: %w", err)
	}
	dimension := len(vector)
	columnDimensions, err := s.vectorColumnDimensions(ctx)
	if err != nil {
		return nil, err
	}

	var row pgx.Row
	if columnDimensions != 0 {
		// The column only accepts vectors of its own size. For any other size,
		// clear it, so it never keeps the vector of a previous model.
		var columnValue *string
		if dimension == columnDimensions {
			literal := vectorLiteral(vector)
			columnValue = &literal
		}
		row = s.pool.QueryRow(ctx, `
			UPDATE ops_memory.memory_chunks
			SET
				embedding_model = $3,
				embedding_dimensions = $4,
				embedding_json = $5,
				metadata = COALESCE(metadata, '{}'::jsonb) || $6::jsonb,
				embedding = $7::vector
			WHERE id = $1
			  AND project_key = $2
			RETURNING id, project_key, item_id, chunk_index, chunk_text,
				token_estimate, COALESCE(embedding_model, ''), embedding_dimensions,
				embedding_json, metadata, created_at
		`, chunkID, projectKey, model, dimension, vectorJSON, metadata, columnValue)
	} else {
		row = s.pool.QueryRow(ctx, `
			UPDATE ops_memory.memory_chunks
			SET
				embedding_model = $3,
				embedding_dimensions = $4,
				embedding_json = $5,
				metadata = COALESCE(metadata, '{}'::jsonb) || $6::jsonb
			WHERE id = $1
			  AND project_key = $2
			RETURNING id, project_key, item_id, chunk_index, chunk_text,
				token_estimate, COALESCE(embedding_model, ''), embedding_dimensions,
				embedding_json, metadata, created_at
		`, chunkID, projectKey, model, dimension, vectorJSON, metadata)
	}

	chunk, err := scanChunk(row)
	if err != nil {
		return nil, err
	}
	return chunk, nil
}

func (s *Store) SemanticSearch(ctx context.Context, projectKey string, queryVector []float32, limit int, itemType string, status string) ([]SimilarChunkHit, error) {
	if limit <= 0 {
		limit = 10
	}
	rows, err := s.pool.Query(ctx, `
		SELECT c.id, c.project_key, c.item_id, c.chunk_index, c.chunk_text,
			c.token_estimate, COALESCE(c.embedding_model, ''), c.embedding_dimensions,
			c.embedding_json, c.metadata, c.created_at,
			i.title, i.item_type, i.status, COALESCE(i.platform, ''), COALESCE(i.area, ''), i.tags
		FROM ops_memory.memory_chunks c
		JOIN ops_memory.memory_items i ON i.id = c.item_id
		WHERE c.project_key = $1
		  AND c.embedding_json IS NOT NULL
		  AND ($2::text = '' OR i.item_type = $2)
		  AND ($3::text = '' OR i.status = $3)
	`, projectKey, itemType, status)
	if err != nil {
		return nil, fmt.Errorf("semantic search query: %w", err)
	}
	defer rows.Close()

	hits := make([]SimilarChunkHit, 0)
	for rows.Next() {
		chunk, title, chunkItemType, chunkStatus, platform, area, tags, err := scanChunkWithItem(rows)
		if err != nil {
			return nil, err
		}
		if len(chunk.EmbeddingJSON) == 0 {
			continue
		}
		score := cosineSimilarity(queryVector, chunk.EmbeddingJSON)
		hits = append(hits, SimilarChunkHit{
			Score:    score,
			Chunk:    *chunk,
			ItemID:   chunk.ItemID,
			Title:    title,
			ItemType: chunkItemType,
			Status:   chunkStatus,
			Platform: platform,
			Area:     area,
			Tags:     tags,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate semantic search rows: %w", err)
	}

	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score == hits[j].Score {
			if hits[i].Chunk.ItemID == hits[j].Chunk.ItemID {
				return hits[i].Chunk.ChunkIndex < hits[j].Chunk.ChunkIndex
			}
			return hits[i].Chunk.ItemID < hits[j].Chunk.ItemID
		}
		return hits[i].Score > hits[j].Score
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, nil
}

func vectorLiteral(vector []float32) string {
	parts := make([]string, len(vector))
	for i, value := range vector {
		parts[i] = fmt.Sprintf("%f", value)
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func cosineSimilarity(a []float32, b []float32) float64 {
	if len(a) == 0 || len(b) == 0 || len(a) != len(b) {
		return 0
	}
	var dot float64
	var normA float64
	var normB float64
	for i := range a {
		dot += float64(a[i] * b[i])
		normA += float64(a[i] * a[i])
		normB += float64(b[i] * b[i])
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	return dot / (math.Sqrt(normA) * math.Sqrt(normB))
}

type chunkScanner interface {
	Scan(dest ...any) error
}

func scanChunk(row chunkScanner) (*Chunk, error) {
	var chunk Chunk
	var tokenEstimate pgtype.Int4
	var embeddingDimensions pgtype.Int4
	var embeddingJSONBytes []byte
	var metadataBytes []byte
	var createdAt time.Time
	if err := row.Scan(
		&chunk.ID,
		&chunk.ProjectKey,
		&chunk.ItemID,
		&chunk.ChunkIndex,
		&chunk.ChunkText,
		&tokenEstimate,
		&chunk.EmbeddingModel,
		&embeddingDimensions,
		&embeddingJSONBytes,
		&metadataBytes,
		&createdAt,
	); err != nil {
		return nil, fmt.Errorf("scan chunk: %w", err)
	}
	if tokenEstimate.Valid {
		value := tokenEstimate.Int32
		chunk.TokenEstimate = &value
	}
	if embeddingDimensions.Valid {
		value := embeddingDimensions.Int32
		chunk.EmbeddingDimensions = &value
	}
	chunk.Metadata = json.RawMessage(metadataBytes)
	chunk.CreatedAt = createdAt.Format(time.RFC3339)
	if len(embeddingJSONBytes) > 0 {
		vector, err := parseEmbeddingJSON(embeddingJSONBytes)
		if err != nil {
			return nil, err
		}
		chunk.EmbeddingJSON = vector
	}
	return &chunk, nil
}

func scanChunkWithItem(row chunkScanner) (*Chunk, string, string, string, string, string, []string, error) {
	var chunk Chunk
	var tokenEstimate pgtype.Int4
	var embeddingDimensions pgtype.Int4
	var embeddingJSONBytes []byte
	var metadataBytes []byte
	var createdAt time.Time
	var title, itemType, status, platform, area string
	var tags []string
	if err := row.Scan(
		&chunk.ID,
		&chunk.ProjectKey,
		&chunk.ItemID,
		&chunk.ChunkIndex,
		&chunk.ChunkText,
		&tokenEstimate,
		&chunk.EmbeddingModel,
		&embeddingDimensions,
		&embeddingJSONBytes,
		&metadataBytes,
		&createdAt,
		&title,
		&itemType,
		&status,
		&platform,
		&area,
		&tags,
	); err != nil {
		return nil, "", "", "", "", "", nil, fmt.Errorf("scan chunk with item: %w", err)
	}
	if tokenEstimate.Valid {
		value := tokenEstimate.Int32
		chunk.TokenEstimate = &value
	}
	if embeddingDimensions.Valid {
		value := embeddingDimensions.Int32
		chunk.EmbeddingDimensions = &value
	}
	chunk.Metadata = json.RawMessage(metadataBytes)
	chunk.CreatedAt = createdAt.Format(time.RFC3339)
	if len(embeddingJSONBytes) > 0 {
		vector, err := parseEmbeddingJSON(embeddingJSONBytes)
		if err != nil {
			return nil, "", "", "", "", "", nil, err
		}
		chunk.EmbeddingJSON = vector
	}
	return &chunk, title, itemType, status, platform, area, tags, nil
}

func parseEmbeddingJSON(raw []byte) ([]float32, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var values []float64
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil, fmt.Errorf("parse embedding json: %w", err)
	}
	vector := make([]float32, len(values))
	for i, value := range values {
		vector[i] = float32(value)
	}
	return vector, nil
}
