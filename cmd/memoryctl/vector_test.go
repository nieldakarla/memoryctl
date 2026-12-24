package main

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// requireVectorDB creates a database for this test only: vector-init changes
// the schema, so running it in the shared test database would affect every
// other test (and the developer's own data, if they point the tests at it).
func requireVectorDB(t *testing.T) (testDB, *pgx.Conn) {
	t.Helper()
	baseURL := os.Getenv("MEMORYCTL_TEST_DATABASE_URL")
	if baseURL == "" {
		t.Skip("set MEMORYCTL_TEST_DATABASE_URL to run PostgreSQL integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)

	admin, err := pgx.Connect(ctx, baseURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { admin.Close(context.Background()) })

	var available bool
	if err := admin.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_available_extensions WHERE name = 'vector')`).Scan(&available); err != nil {
		t.Fatalf("check pgvector: %v", err)
	}
	if !available {
		t.Skip("pgvector is not available on the test server")
	}

	name := fmt.Sprintf("memoryctl_test_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("create test database: %v", err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("drop test database: %v", err)
		}
	})

	parsed, err := url.Parse(baseURL)
	if err != nil {
		t.Fatalf("parse MEMORYCTL_TEST_DATABASE_URL: %v", err)
	}
	parsed.Path = "/" + name
	conn, err := pgx.Connect(ctx, parsed.String())
	if err != nil {
		t.Fatalf("connect to test database: %v", err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })

	db := testDB{t: t, env: []string{"MEMORY_DATABASE_URL=" + parsed.String()}}
	db.ok("init")
	db.ok("vector-init")
	return db, conn
}

// fakeEmbedder returns a shell command that answers for a single text with a
// constant vector of the given size.
func fakeEmbedder(dimensions int) string {
	vector := strings.TrimSuffix(strings.Repeat("1,", dimensions), ",")
	return fmt.Sprintf(`cat >/dev/null; echo '{"vectors":[[%s]]}'`, vector)
}

func TestIntegrationEmbedSyncAfterVectorInit(t *testing.T) {
	db, conn := requireVectorDB(t)
	project := uniqueProject(t)
	item := db.create("note", "--project", project, "--title", "Log format", "--body", "Structured JSON logs.")
	db.ok("chunk-items", "--project", project)

	// The steps re-embed the same chunk, as when switching models.
	steps := []struct {
		name       string
		args       []string
		dimensions int
		wantColumn bool
	}{
		{"matching size fills the column", []string{"--provider", "hash"}, 1536, true},
		{"other size clears the old vector", []string{"--provider", "command", "--command", fakeEmbedder(384)}, 384, false},
		{"matching size fills it again", []string{"--provider", "command", "--command", fakeEmbedder(1536)}, 1536, true},
	}
	for _, step := range steps {
		db.ok(append([]string{"embed-sync", "--project", project, "--missing-only=false"}, step.args...)...)

		var dimensions int
		var columnDimensions *int
		err := conn.QueryRow(context.Background(), `
			SELECT embedding_dimensions, vector_dims(embedding)
			FROM ops_memory.memory_chunks
			WHERE project_key = $1
		`, project).Scan(&dimensions, &columnDimensions)
		if err != nil {
			t.Fatalf("%s: read chunk: %v", step.name, err)
		}
		if dimensions != step.dimensions {
			t.Errorf("%s: embedding_dimensions = %d, want %d", step.name, dimensions, step.dimensions)
		}
		if (columnDimensions != nil) != step.wantColumn {
			t.Errorf("%s: embedding column set = %v, want %v", step.name, columnDimensions != nil, step.wantColumn)
		}

		var out struct {
			Hits []struct {
				ItemID int64   `json:"item_id"`
				Score  float64 `json:"score"`
			} `json:"hits"`
		}
		decodeJSON(t, db.ok(append([]string{"semantic-search", "--project", project, "--query", "structured logs"}, step.args...)...), &out)
		if len(out.Hits) != 1 || out.Hits[0].ItemID != item.ID || out.Hits[0].Score <= 0 {
			t.Errorf("%s: semantic-search hits: %+v", step.name, out.Hits)
		}
	}
}
