package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nunseik/memoryctl/schema"
)

type Store struct {
	pool              *pgxpool.Pool
	supersedeTestHook func(step string) error
}

type Config struct {
	DatabaseURL string
}

type Item struct {
	ID             int64           `json:"id"`
	ProjectKey     string          `json:"project_key"`
	ItemType       string          `json:"item_type"`
	Status         string          `json:"status"`
	Title          string          `json:"title"`
	Slug           string          `json:"slug,omitempty"`
	Summary        string          `json:"summary,omitempty"`
	BodyMD         string          `json:"body_md"`
	Platform       string          `json:"platform,omitempty"`
	Area           string          `json:"area,omitempty"`
	Priority       *int16          `json:"priority,omitempty"`
	Confidence     string          `json:"confidence,omitempty"`
	Tags           []string        `json:"tags,omitempty"`
	Branch         string          `json:"branch,omitempty"`
	HeadSHA        string          `json:"head_sha,omitempty"`
	SourceKind     string          `json:"source_kind"`
	CreatedBy      string          `json:"created_by"`
	AssignedTo     string          `json:"assigned_to,omitempty"`
	SupersedesID   *int64          `json:"supersedes_item_id,omitempty"`
	CheckpointedAt *time.Time      `json:"checkpointed_at,omitempty"`
	Metadata       json.RawMessage `json:"metadata"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
	ResolvedAt     *time.Time      `json:"resolved_at,omitempty"`
	ArchivedAt     *time.Time      `json:"archived_at,omitempty"`
}

type Link struct {
	ID         int64           `json:"id"`
	ProjectKey string          `json:"project_key"`
	FromItemID int64           `json:"from_item_id"`
	ToItemID   int64           `json:"to_item_id"`
	LinkType   string          `json:"link_type"`
	Metadata   json.RawMessage `json:"metadata"`
	CreatedBy  string          `json:"created_by"`
	CreatedAt  time.Time       `json:"created_at"`
}

type Ref struct {
	ID          int64           `json:"id"`
	ProjectKey  string          `json:"project_key"`
	ItemID      int64           `json:"item_id"`
	RefKind     string          `json:"ref_kind"`
	Label       string          `json:"label,omitempty"`
	RepoPath    string          `json:"repo_path,omitempty"`
	SymbolName  string          `json:"symbol_name,omitempty"`
	CommitSHA   string          `json:"commit_sha,omitempty"`
	LineStart   *int32          `json:"line_start,omitempty"`
	LineEnd     *int32          `json:"line_end,omitempty"`
	ExternalURL string          `json:"external_url,omitempty"`
	Metadata    json.RawMessage `json:"metadata"`
	CreatedAt   time.Time       `json:"created_at"`
}

type CreateItemInput struct {
	ProjectKey       string
	ItemType         string
	Status           string
	Title            string
	Slug             string
	Summary          string
	BodyMD           string
	Platform         string
	Area             string
	Priority         *int16
	Confidence       string
	Tags             []string
	Branch           string
	HeadSHA          string
	SourceKind       string
	CreatedBy        string
	AssignedTo       string
	SupersedesItemID *int64
	CheckpointedAt   *time.Time
	Metadata         json.RawMessage
}

type ListItemsFilter struct {
	ProjectKey string
	ItemType   string
	Status     string
	Platform   string
	Area       string
	Limit      int
	Offset     int
}

type SearchFilter struct {
	ProjectKey string
	Query      string
	ItemType   string
	Status     string
	Limit      int
}

type CreateLinkInput struct {
	ProjectKey string
	FromItemID int64
	ToItemID   int64
	LinkType   string
	Metadata   json.RawMessage
	CreatedBy  string
}

type CreateRefInput struct {
	ProjectKey  string
	ItemID      int64
	RefKind     string
	Label       string
	RepoPath    string
	SymbolName  string
	CommitSHA   string
	LineStart   *int32
	LineEnd     *int32
	ExternalURL string
	Metadata    json.RawMessage
}

func NewStore(ctx context.Context, cfg Config) (*Store, error) {
	dsn, err := ResolveDatabaseURL(cfg.DatabaseURL)
	if err != nil {
		return nil, err
	}

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("connect memory database: %w", err)
	}

	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping memory database: %w", err)
	}

	return &Store{pool: pool}, nil

}

// ErrNoDatabaseURL is returned when neither an explicit URL nor
// MEMORY_DATABASE_URL is set.
var ErrNoDatabaseURL = errors.New("no memory database configured: pass --db or set MEMORY_DATABASE_URL (e.g. postgres://memory:memory@localhost:5433/memory)")

// ResolveDatabaseURL returns explicit if set, otherwise MEMORY_DATABASE_URL.
// DATABASE_URL is deliberately not used: it usually points at the
// application's own database, and init would create ops_memory there.
func ResolveDatabaseURL(explicit string) (string, error) {
	if dsn := strings.TrimSpace(explicit); dsn != "" {
		return dsn, nil
	}
	if dsn := strings.TrimSpace(os.Getenv("MEMORY_DATABASE_URL")); dsn != "" {
		return dsn, nil
	}
	return "", ErrNoDatabaseURL
}

func (s *Store) Close() {
	if s != nil && s.pool != nil {
		s.pool.Close()
	}
}

// InitSchema applies the core schema. With an empty path it uses the copy
// embedded in the binary; a path overrides it.
func (s *Store) InitSchema(ctx context.Context, explicitPath string) error {
	sqlText, err := loadSQL(explicitPath, schema.Core)
	if err != nil {
		return fmt.Errorf("read schema file: %w", err)
	}
	return s.execStatements(ctx, sqlText, "apply schema statement")
}

func loadSQL(explicitPath string, embedded string) (string, error) {
	if explicitPath == "" {
		return embedded, nil
	}
	data, err := os.ReadFile(explicitPath)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func (s *Store) execStatements(ctx context.Context, sqlText string, errContext string) error {
	statements, err := splitSQLStatements(sqlText)
	if err != nil {
		return err
	}
	for _, statement := range statements {
		if _, err := s.pool.Exec(ctx, statement); err != nil {
			return fmt.Errorf("%s: %w", errContext, err)
		}
	}
	return nil
}

type queryRower interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func (s *Store) CreateItem(ctx context.Context, input CreateItemInput) (*Item, error) {
	if input.SupersedesItemID == nil {
		return insertItem(ctx, s.pool, input)
	}
	return s.createItemSuperseding(ctx, input, *input.SupersedesItemID)
}

// SupersedeTargetError means the target is missing or belongs to another project.
// Its detailed message is for the CLI. Project-scoped callers should hide it.
type SupersedeTargetError struct {
	message string
}

func (e *SupersedeTargetError) Error() string { return e.message }

// ErrItemNotFound means an item ID does not exist in the given project. An ID
// from another project gets the same error, so callers cannot tell them apart.
var ErrItemNotFound = errors.New("item not found in this project")

func (s *Store) createItemSuperseding(ctx context.Context, input CreateItemInput, targetID int64) (*Item, error) {
	if targetID <= 0 {
		return nil, fmt.Errorf("supersedes item id must be positive, got %d", targetID)
	}

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, fmt.Errorf("begin supersede transaction: %w", err)
	}
	defer tx.Rollback(ctx)

	var targetProject string
	var targetStatus string
	err = tx.QueryRow(ctx, `
		SELECT project_key, status
		FROM ops_memory.memory_items
		WHERE id = $1
		FOR UPDATE
	`, targetID).Scan(&targetProject, &targetStatus)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, &SupersedeTargetError{message: fmt.Sprintf("supersede target item %d does not exist", targetID)}
		}
		return nil, fmt.Errorf("lookup supersede target item %d: %w", targetID, err)
	}

	if targetProject != input.ProjectKey {
		return nil, &SupersedeTargetError{message: fmt.Sprintf("cannot supersede item %d: belongs to project %q, not %q", targetID, targetProject, input.ProjectKey)}
	}
	if targetStatus == "superseded" {
		return nil, fmt.Errorf("cannot supersede item %d: target item is already superseded", targetID)
	}
	if targetStatus == "archived" {
		return nil, fmt.Errorf("cannot supersede item %d: target item is archived", targetID)
	}

	item, err := insertItem(ctx, tx, input)
	if err != nil {
		return nil, fmt.Errorf("insert superseding item: %w", err)
	}

	if s.supersedeTestHook != nil {
		if err := s.supersedeTestHook("after_insert"); err != nil {
			return nil, err
		}
	}

	if _, err := updateItemStatus(ctx, tx, input.ProjectKey, targetID, "superseded"); err != nil {
		return nil, fmt.Errorf("mark target item %d superseded: %w", targetID, err)
	}

	if s.supersedeTestHook != nil {
		if err := s.supersedeTestHook("after_update"); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit supersede transaction: %w", err)
	}

	return item, nil
}

func insertItem(ctx context.Context, q queryRower, input CreateItemInput) (*Item, error) {
	metadata := input.Metadata
	if len(metadata) == 0 {
		metadata = json.RawMessage(`{}`)
	}
	status := input.Status
	if status == "" {
		status = "open"
	}
	sourceKind := input.SourceKind
	if sourceKind == "" {
		sourceKind = "manual"
	}
	createdBy := input.CreatedBy
	if createdBy == "" {
		createdBy = "memoryctl"
	}

	row := q.QueryRow(ctx, `
		INSERT INTO ops_memory.memory_items (
			project_key, item_type, status, title, slug, summary, body_md,
			platform, area, priority, confidence, tags, branch, head_sha,
			source_kind, created_by, assigned_to, supersedes_item_id,
			checkpointed_at, metadata
		)
		VALUES (
			$1, $2, $3, $4, NULLIF($5, ''), NULLIF($6, ''), $7,
			NULLIF($8, ''), NULLIF($9, ''), $10, NULLIF($11, ''), $12,
			NULLIF($13, ''), NULLIF($14, ''), $15, $16, NULLIF($17, ''),
			$18, $19, $20
		)
		RETURNING id, project_key, item_type, status, title,
			COALESCE(slug, ''), COALESCE(summary, ''), body_md,
			COALESCE(platform, ''), COALESCE(area, ''), priority,
			COALESCE(confidence, ''), tags, COALESCE(branch, ''),
			COALESCE(head_sha, ''), source_kind, created_by,
			COALESCE(assigned_to, ''), supersedes_item_id, checkpointed_at,
			metadata, created_at, updated_at, resolved_at, archived_at
	`, input.ProjectKey, input.ItemType, status, input.Title, input.Slug,
		input.Summary, input.BodyMD, input.Platform, input.Area, input.Priority,
		input.Confidence, normalizeTags(input.Tags), input.Branch, input.HeadSHA,
		sourceKind, createdBy, input.AssignedTo, input.SupersedesItemID,
		input.CheckpointedAt, []byte(metadata))

	item, err := scanItem(row)
	if err != nil {
		return nil, err
	}

	return item, nil

}

func (s *Store) UpdateItemStatus(ctx context.Context, projectKey string, id int64, status string) (*Item, error) {
	item, err := updateItemStatus(ctx, s.pool, projectKey, id, status)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrItemNotFound
	}
	return item, err
}

func updateItemStatus(ctx context.Context, q queryRower, projectKey string, id int64, status string) (*Item, error) {
	row := q.QueryRow(ctx, `
		UPDATE ops_memory.memory_items
		SET
			status = $3,
			resolved_at = CASE WHEN $3 IN ('resolved', 'verified', 'superseded') THEN NOW() ELSE resolved_at END,
			archived_at = CASE WHEN $3 = 'archived' THEN NOW() ELSE archived_at END
		WHERE id = $1
		  AND project_key = $2
		RETURNING id, project_key, item_type, status, title,
			COALESCE(slug, ''), COALESCE(summary, ''), body_md,
			COALESCE(platform, ''), COALESCE(area, ''), priority,
			COALESCE(confidence, ''), tags, COALESCE(branch, ''),
			COALESCE(head_sha, ''), source_kind, created_by,
			COALESCE(assigned_to, ''), supersedes_item_id, checkpointed_at,
			metadata, created_at, updated_at, resolved_at, archived_at
	`, id, projectKey, status)

	item, err := scanItem(row)
	if err != nil {
		return nil, err
	}

	return item, nil

}

func (s *Store) ListItems(ctx context.Context, filter ListItemsFilter) ([]Item, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 20
	}

	rows, err := s.pool.Query(ctx, `
		SELECT id, project_key, item_type, status, title,
			COALESCE(slug, ''), COALESCE(summary, ''), body_md,
			COALESCE(platform, ''), COALESCE(area, ''), priority,
			COALESCE(confidence, ''), tags, COALESCE(branch, ''),
			COALESCE(head_sha, ''), source_kind, created_by,
			COALESCE(assigned_to, ''), supersedes_item_id, checkpointed_at,
			metadata, created_at, updated_at, resolved_at, archived_at
		FROM ops_memory.memory_items
		WHERE project_key = $1
		  AND ($2::text = '' OR item_type = $2)
		  AND ($3::text = '' OR status = $3)
		  AND ($4::text = '' OR platform = $4)
		  AND ($5::text = '' OR area = $5)
		ORDER BY updated_at DESC, id DESC
		LIMIT $6 OFFSET $7
	`, filter.ProjectKey, filter.ItemType, filter.Status, filter.Platform, filter.Area, limit, filter.Offset)
	if err != nil {
		return nil, fmt.Errorf("list items: %w", err)
	}
	defer rows.Close()

	items, err := scanItems(rows)
	if err != nil {
		return nil, err
	}

	return items, nil

}

func (s *Store) SearchItems(ctx context.Context, filter SearchFilter) ([]Item, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 10
	}

	rows, err := s.pool.Query(ctx, `
		SELECT id, project_key, item_type, status, title,
			COALESCE(slug, ''), COALESCE(summary, ''), body_md,
			COALESCE(platform, ''), COALESCE(area, ''), priority,
			COALESCE(confidence, ''), tags, COALESCE(branch, ''),
			COALESCE(head_sha, ''), source_kind, created_by,
			COALESCE(assigned_to, ''), supersedes_item_id, checkpointed_at,
			metadata, created_at, updated_at, resolved_at, archived_at
		FROM ops_memory.memory_items
		WHERE project_key = $1
		  AND search_document @@ plainto_tsquery('simple', $2)
		  AND ($3::text = '' OR item_type = $3)
		  AND ($4::text = '' OR status = $4)
		ORDER BY ts_rank(search_document, plainto_tsquery('simple', $2)) DESC,
			updated_at DESC, id DESC
		LIMIT $5
	`, filter.ProjectKey, filter.Query, filter.ItemType, filter.Status, limit)
	if err != nil {
		return nil, fmt.Errorf("search items: %w", err)
	}
	defer rows.Close()

	items, err := scanItems(rows)
	if err != nil {
		return nil, err
	}

	return items, nil

}

func (s *Store) ListLatestCheckpoints(ctx context.Context, projectKey string, limit int) ([]Item, error) {
	if limit <= 0 {
		limit = 10
	}

	rows, err := s.pool.Query(ctx, `
		SELECT id, project_key, item_type, status, title,
			COALESCE(slug, ''), COALESCE(summary, ''), body_md,
			COALESCE(platform, ''), COALESCE(area, ''), priority,
			COALESCE(confidence, ''), tags, COALESCE(branch, ''),
			COALESCE(head_sha, ''), source_kind, created_by,
			COALESCE(assigned_to, ''), supersedes_item_id, checkpointed_at,
			metadata, created_at, updated_at, resolved_at, archived_at
		FROM ops_memory.memory_items
		WHERE project_key = $1
		  AND item_type = 'checkpoint'
		ORDER BY COALESCE(checkpointed_at, created_at) DESC, id DESC
		LIMIT $2
	`, projectKey, limit)
	if err != nil {
		return nil, fmt.Errorf("list checkpoints: %w", err)
	}
	defer rows.Close()

	items, err := scanItems(rows)
	if err != nil {
		return nil, err
	}

	return items, nil

}

func (s *Store) CountItemsBySourceKind(ctx context.Context, projectKey string, sourceKind string) (int64, error) {
	var count int64
	err := s.pool.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM ops_memory.memory_items
		WHERE project_key = $1
		  AND source_kind = $2
	`, projectKey, sourceKind).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("count items by source kind: %w", err)
	}
	return count, nil

}

func (s *Store) PurgeItemsBySourceKind(ctx context.Context, projectKey string, sourceKind string) (int64, error) {
	var count int64
	err := s.pool.QueryRow(ctx, `
		WITH deleted AS (
			DELETE FROM ops_memory.memory_items
			WHERE project_key = $1
			  AND source_kind = $2
			RETURNING id
		)
		SELECT COUNT(*) FROM deleted
	`, projectKey, sourceKind).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("purge items by source kind: %w", err)
	}
	return count, nil

}

type RenameProjectKeyResult struct {
	Items  int64 `json:"items"`
	Links  int64 `json:"links"`
	Events int64 `json:"events"`
	Refs   int64 `json:"refs"`
	Chunks int64 `json:"chunks"`
}

func (s *Store) RenameProjectKey(ctx context.Context, fromProjectKey string, toProjectKey string) (*RenameProjectKeyResult, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin rename project transaction: %w", err)
	}
	defer tx.Rollback(ctx)

	result := &RenameProjectKeyResult{}
	updates := []struct {
		query  string
		target *int64
	}{
		{`UPDATE ops_memory.memory_links SET project_key = $2 WHERE project_key = $1`, &result.Links},
		{`UPDATE ops_memory.memory_events SET project_key = $2 WHERE project_key = $1`, &result.Events},
		{`UPDATE ops_memory.memory_refs SET project_key = $2 WHERE project_key = $1`, &result.Refs},
		{`UPDATE ops_memory.memory_chunks SET project_key = $2 WHERE project_key = $1`, &result.Chunks},
		{`UPDATE ops_memory.memory_items SET project_key = $2 WHERE project_key = $1`, &result.Items},
	}

	for _, update := range updates {
		commandTag, err := tx.Exec(ctx, update.query, fromProjectKey, toProjectKey)
		if err != nil {
			return nil, fmt.Errorf("rename project key: %w", err)
		}
		*update.target = commandTag.RowsAffected()
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit rename project transaction: %w", err)
	}

	return result, nil

}

func (s *Store) CreateLink(ctx context.Context, input CreateLinkInput) (*Link, error) {
	metadata := input.Metadata
	if len(metadata) == 0 {
		metadata = json.RawMessage(`{}`)
	}
	createdBy := input.CreatedBy
	if createdBy == "" {
		createdBy = "memoryctl"
	}

	// Both items must belong to the link's project: inserting nothing makes
	// the scan fail with pgx.ErrNoRows.
	row := s.pool.QueryRow(ctx, `
		INSERT INTO ops_memory.memory_links (
			project_key, from_item_id, to_item_id, link_type, metadata, created_by
		)
		SELECT $1::text, $2::bigint, $3::bigint, $4::text, $5::jsonb, $6::text
		WHERE EXISTS (SELECT 1 FROM ops_memory.memory_items WHERE id = $2 AND project_key = $1)
		  AND EXISTS (SELECT 1 FROM ops_memory.memory_items WHERE id = $3 AND project_key = $1)
		RETURNING id, project_key, from_item_id, to_item_id, link_type, metadata, created_by, created_at
	`, input.ProjectKey, input.FromItemID, input.ToItemID, input.LinkType, []byte(metadata), createdBy)

	var link Link
	var metadataBytes []byte
	if err := row.Scan(
		&link.ID,
		&link.ProjectKey,
		&link.FromItemID,
		&link.ToItemID,
		&link.LinkType,
		&metadataBytes,
		&link.CreatedBy,
		&link.CreatedAt,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("create link: %w", ErrItemNotFound)
		}
		return nil, fmt.Errorf("create link: %w", err)
	}
	link.Metadata = json.RawMessage(metadataBytes)

	return &link, nil

}

func (s *Store) CreateRef(ctx context.Context, input CreateRefInput) (*Ref, error) {
	metadata := input.Metadata
	if len(metadata) == 0 {
		metadata = json.RawMessage(`{}`)
	}

	row := s.pool.QueryRow(ctx, `
		INSERT INTO ops_memory.memory_refs (
			project_key, item_id, ref_kind, label, repo_path, symbol_name,
			commit_sha, line_start, line_end, external_url, metadata
		)
		SELECT
			$1::text, $2::bigint, $3::text, NULLIF($4::text, ''), NULLIF($5::text, ''), NULLIF($6::text, ''),
			NULLIF($7::text, ''), $8::integer, $9::integer, NULLIF($10::text, ''), $11::jsonb
		WHERE EXISTS (SELECT 1 FROM ops_memory.memory_items WHERE id = $2 AND project_key = $1)
		RETURNING id, project_key, item_id, ref_kind,
			COALESCE(label, ''), COALESCE(repo_path, ''), COALESCE(symbol_name, ''),
			COALESCE(commit_sha, ''), line_start, line_end,
			COALESCE(external_url, ''), metadata, created_at
	`, input.ProjectKey, input.ItemID, input.RefKind, input.Label, input.RepoPath,
		input.SymbolName, input.CommitSHA, input.LineStart, input.LineEnd,
		input.ExternalURL, []byte(metadata))

	var ref Ref
	var lineStart pgtype.Int4
	var lineEnd pgtype.Int4
	var metadataBytes []byte
	if err := row.Scan(
		&ref.ID,
		&ref.ProjectKey,
		&ref.ItemID,
		&ref.RefKind,
		&ref.Label,
		&ref.RepoPath,
		&ref.SymbolName,
		&ref.CommitSHA,
		&lineStart,
		&lineEnd,
		&ref.ExternalURL,
		&metadataBytes,
		&ref.CreatedAt,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("create ref: %w", ErrItemNotFound)
		}
		return nil, fmt.Errorf("create ref: %w", err)
	}
	if lineStart.Valid {
		value := lineStart.Int32
		ref.LineStart = &value
	}
	if lineEnd.Valid {
		value := lineEnd.Int32
		ref.LineEnd = &value
	}
	ref.Metadata = json.RawMessage(metadataBytes)

	return &ref, nil

}

func splitSQLStatements(sqlText string) ([]string, error) {
	var statements []string
	var current bytes.Buffer

	inSingleQuote := false
	inDoubleQuote := false
	lineComment := false
	blockCommentDepth := 0
	dollarTag := ""

	for i := 0; i < len(sqlText); i++ {
		ch := sqlText[i]
		var next byte
		if i+1 < len(sqlText) {
			next = sqlText[i+1]
		}

		if lineComment {
			current.WriteByte(ch)
			if ch == '\n' {
				lineComment = false
			}
			continue
		}

		if blockCommentDepth > 0 {
			current.WriteByte(ch)
			if ch == '/' && next == '*' {
				blockCommentDepth++
				current.WriteByte(next)
				i++
				continue
			}
			if ch == '*' && next == '/' {
				blockCommentDepth--
				current.WriteByte(next)
				i++
			}
			continue
		}

		if dollarTag != "" {
			current.WriteByte(ch)
			if ch == '$' && strings.HasPrefix(sqlText[i:], dollarTag) {
				for j := 1; j < len(dollarTag); j++ {
					current.WriteByte(sqlText[i+j])
				}
				i += len(dollarTag) - 1
				dollarTag = ""
			}
			continue
		}

		if inSingleQuote {
			current.WriteByte(ch)
			if ch == '\'' {
				if next == '\'' {
					current.WriteByte(next)
					i++
				} else {
					inSingleQuote = false
				}
			}
			continue
		}

		if inDoubleQuote {
			current.WriteByte(ch)
			if ch == '"' {
				inDoubleQuote = false
			}
			continue
		}

		if ch == '-' && next == '-' {
			lineComment = true
			current.WriteByte(ch)
			current.WriteByte(next)
			i++
			continue
		}

		if ch == '/' && next == '*' {
			blockCommentDepth = 1
			current.WriteByte(ch)
			current.WriteByte(next)
			i++
			continue
		}

		if ch == '$' {
			tag, ok := parseDollarTag(sqlText[i:])
			if ok {
				dollarTag = tag
				current.WriteString(tag)
				i += len(tag) - 1
				continue
			}
		}

		if ch == '\'' {
			inSingleQuote = true
			current.WriteByte(ch)
			continue
		}

		if ch == '"' {
			inDoubleQuote = true
			current.WriteByte(ch)
			continue
		}

		if ch == ';' {
			statement := strings.TrimSpace(current.String())
			if statement != "" {
				statements = append(statements, statement)
			}
			current.Reset()
			continue
		}

		current.WriteByte(ch)
	}

	if inSingleQuote || inDoubleQuote || dollarTag != "" || blockCommentDepth > 0 {
		return nil, errors.New("unterminated SQL statement in schema file")
	}

	statement := strings.TrimSpace(current.String())
	if statement != "" {
		statements = append(statements, statement)
	}

	return statements, nil

}

func parseDollarTag(input string) (string, bool) {
	if input == "" || input[0] != '$' {
		return "", false
	}
	for i := 1; i < len(input); i++ {
		ch := input[i]
		if ch == '$' {
			return input[:i+1], true
		}
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_' {
			continue
		}
		return "", false
	}
	return "", false

}

func normalizeTags(tags []string) []string {
	if len(tags) == 0 {
		return []string{}
	}

	normalized := make([]string, 0, len(tags))
	seen := make(map[string]struct{}, len(tags))
	for _, tag := range tags {
		tag = strings.TrimSpace(tag)
		if tag == "" {
			continue
		}
		if _, exists := seen[tag]; exists {
			continue
		}
		seen[tag] = struct{}{}
		normalized = append(normalized, tag)
	}
	return normalized

}

type itemScanner interface {
	Scan(dest ...any) error
}

func scanItem(row itemScanner) (*Item, error) {
	var item Item
	var priority pgtype.Int2
	var supersedes pgtype.Int8
	var checkpointed pgtype.Timestamptz
	var resolved pgtype.Timestamptz
	var archived pgtype.Timestamptz
	var metadataBytes []byte

	if err := row.Scan(
		&item.ID,
		&item.ProjectKey,
		&item.ItemType,
		&item.Status,
		&item.Title,
		&item.Slug,
		&item.Summary,
		&item.BodyMD,
		&item.Platform,
		&item.Area,
		&priority,
		&item.Confidence,
		&item.Tags,
		&item.Branch,
		&item.HeadSHA,
		&item.SourceKind,
		&item.CreatedBy,
		&item.AssignedTo,
		&supersedes,
		&checkpointed,
		&metadataBytes,
		&item.CreatedAt,
		&item.UpdatedAt,
		&resolved,
		&archived,
	); err != nil {
		return nil, fmt.Errorf("scan item: %w", err)
	}

	if priority.Valid {
		value := priority.Int16
		item.Priority = &value
	}
	if supersedes.Valid {
		value := supersedes.Int64
		item.SupersedesID = &value
	}
	if checkpointed.Valid {
		value := checkpointed.Time
		item.CheckpointedAt = &value
	}
	if resolved.Valid {
		value := resolved.Time
		item.ResolvedAt = &value
	}
	if archived.Valid {
		value := archived.Time
		item.ArchivedAt = &value
	}
	item.Metadata = json.RawMessage(metadataBytes)
	if len(item.Metadata) == 0 {
		item.Metadata = json.RawMessage(`{}`)
	}

	return &item, nil

}

func scanItems(rows interface {
	Next() bool
	Scan(dest ...any) error
	Err() error
}) ([]Item, error) {
	items := make([]Item, 0)
	for rows.Next() {
		item, err := scanItem(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, *item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate items: %w", err)
	}
	return items, nil

}
