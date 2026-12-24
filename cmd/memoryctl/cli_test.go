package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The tests run the real CLI: the test binary re-executes itself with
// MEMORYCTL_TEST_RUN_MAIN=1, which makes TestMain call main() instead of the
// tests. That covers flag parsing, exit codes and stdout/stderr as users see them.
//
// Tests that need PostgreSQL run only when MEMORYCTL_TEST_DATABASE_URL is set,
// for example:
//
//	docker compose up -d
//	MEMORYCTL_TEST_DATABASE_URL=postgres://memory:memory@localhost:5433/memory go test ./...
//
// Each test uses its own project key, so they can share a database.

func TestMain(m *testing.M) {
	if os.Getenv("MEMORYCTL_TEST_RUN_MAIN") == "1" {
		var args []string
		if err := json.Unmarshal([]byte(os.Getenv("MEMORYCTL_TEST_ARGS")), &args); err != nil {
			panic(err)
		}
		os.Args = append([]string{"memoryctl"}, args...)
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type cliResult struct {
	stdout   string
	stderr   string
	exitCode int
}

func cliCommand(t *testing.T, env []string, args ...string) *exec.Cmd {
	t.Helper()
	encodedArgs, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(cleanEnv(),
		"MEMORYCTL_TEST_RUN_MAIN=1",
		"MEMORYCTL_TEST_ARGS="+string(encodedArgs),
	)
	cmd.Env = append(cmd.Env, env...)
	return cmd
}

func runCLI(t *testing.T, env []string, args ...string) cliResult {
	t.Helper()
	cmd := cliCommand(t, env, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	result := cliResult{stdout: stdout.String(), stderr: stderr.String()}
	var exitErr *exec.ExitError
	switch {
	case errors.As(err, &exitErr):
		result.exitCode = exitErr.ExitCode()
	case err != nil:
		t.Fatalf("run memoryctl %v: %v", args, err)
	}
	return result
}

// cleanEnv drops the memoryctl variables of the developer's shell, so tests
// never touch a real store by accident.
func cleanEnv() []string {
	var env []string
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "MEMORY_") || strings.HasPrefix(entry, "MEMORYCTL_TEST_RUN_MAIN=") || strings.HasPrefix(entry, "MEMORYCTL_TEST_ARGS=") {
			continue
		}
		env = append(env, entry)
	}
	return env
}

func TestCLIUsage(t *testing.T) {
	for _, args := range [][]string{{"help"}, {"--help"}} {
		result := runCLI(t, nil, args...)
		if result.exitCode != 0 || !strings.Contains(result.stderr, "Usage:") || !strings.Contains(result.stderr, "memoryctl mcp --project") {
			t.Errorf("%v: exit %d, stderr %q", args, result.exitCode, result.stderr)
		}
	}

	result := runCLI(t, nil, "version")
	if result.exitCode != 0 || !strings.HasPrefix(result.stdout, "memoryctl ") {
		t.Errorf("version: exit %d, stdout %q", result.exitCode, result.stdout)
	}

	result = runCLI(t, nil)
	if result.exitCode != 2 || !strings.Contains(result.stderr, "Usage:") {
		t.Errorf("no args: exit %d, stderr %q", result.exitCode, result.stderr)
	}

	result = runCLI(t, nil, "frobnicate")
	if result.exitCode != 2 || !strings.Contains(result.stderr, `unknown command "frobnicate"`) {
		t.Errorf("unknown command: exit %d, stderr %q", result.exitCode, result.stderr)
	}
}

func TestCLIRequiresDatabaseURL(t *testing.T) {
	result := runCLI(t, nil, "context", "--project", "demo")
	if result.exitCode != 1 || !strings.Contains(result.stderr, "pass --db or set MEMORY_DATABASE_URL") {
		t.Fatalf("exit %d, stderr %q", result.exitCode, result.stderr)
	}

	// DATABASE_URL is deliberately ignored.
	result = runCLI(t, []string{"DATABASE_URL=postgres://app@localhost/app"}, "context", "--project", "demo")
	if result.exitCode != 1 || !strings.Contains(result.stderr, "pass --db or set MEMORY_DATABASE_URL") {
		t.Fatalf("with DATABASE_URL: exit %d, stderr %q", result.exitCode, result.stderr)
	}
}

func TestCLIValidatesFlagsBeforeConnecting(t *testing.T) {
	// No database is configured, so each of these must fail on its own
	// validation, not on the connection.
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"decision", "--project", "demo"}, "decision requires --project and --title"},
		{[]string{"add", "--project", "demo", "--title", "x"}, "add requires --project, --type, and --title"},
		{[]string{"add", "--project", "demo", "--type", "decision", "--title", "x", "--supersedes", "-1"}, "--supersedes must be a positive item id"},
		{[]string{"search", "--project", "demo"}, "search requires --project and --query"},
		{[]string{"mcp"}, "mcp requires --project"},
		{[]string{"status", "--project", "demo", "--id", "1"}, "status requires --project, --id, and --status"},
		{[]string{"rename-project", "--from", "a", "--to", "b"}, "rerun with --yes"},
		{[]string{"rename-project", "--from", "a", "--to", "a", "--yes"}, "different --from and --to"},
		{[]string{"checkpoint", "--project", "demo", "--title", "x", "--metadata", "{"}, "invalid --metadata"},
		{[]string{"decision", "--project", "demo", "--title", "x", "--bogus"}, "flag provided but not defined: -bogus"},
	}
	for _, tc := range cases {
		result := runCLI(t, nil, tc.args...)
		if result.exitCode == 0 || !strings.Contains(result.stderr, tc.want) {
			t.Errorf("%v: exit %d, stderr %q, want it to contain %q", tc.args, result.exitCode, result.stderr, tc.want)
		}
	}
}

func TestCLIImportHandoffDryRunNeedsNoDatabase(t *testing.T) {
	dir := t.TempDir()
	handoff := filepath.Join(dir, "HANDOFF.md")
	writeFile(t, handoff, "# Handoff\n\nWhere we are.\n\n## Decisions\n\nUse a token bucket.\n\n## Risks\n\nRedis is shared.\n")
	rules := filepath.Join(dir, "rules.json")
	writeFile(t, rules, `{"sections":[{"match":["risk"],"type":"issue","status":"watching"}],"content":[{"match":["redis"],"tags":["redis"]}]}`)

	result := runCLI(t, nil, "import-handoff", "--project", "demo", "--file", handoff, "--rules", rules, "--dry-run")
	if result.exitCode != 0 {
		t.Fatalf("exit %d, stderr %q", result.exitCode, result.stderr)
	}
	var preview struct {
		Checkpoint struct{ ItemType, Title string } `json:"checkpoint"`
		Items      []struct {
			Title    string   `json:"title"`
			ItemType string   `json:"item_type"`
			Status   string   `json:"status"`
			Tags     []string `json:"tags"`
		} `json:"items"`
	}
	decodeJSON(t, result.stdout, &preview)
	if preview.Checkpoint.Title != "Import handoff: Handoff" {
		t.Errorf("checkpoint title %q", preview.Checkpoint.Title)
	}
	// The rules file replaces the built-in rules, so "Decisions" is a note.
	if len(preview.Items) != 2 ||
		preview.Items[0].ItemType != "note" ||
		preview.Items[1].ItemType != "issue" || preview.Items[1].Status != "watching" ||
		!strings.Contains(strings.Join(preview.Items[1].Tags, ","), "redis") {
		t.Errorf("unexpected items: %+v", preview.Items)
	}

	writeFile(t, rules, `{"sections":[{"match":["risk"],"type":"epic","status":"open"}]}`)
	result = runCLI(t, nil, "import-handoff", "--project", "demo", "--file", handoff, "--rules", rules, "--dry-run")
	if result.exitCode == 0 || !strings.Contains(result.stderr, `type "epic"`) {
		t.Errorf("invalid rules: exit %d, stderr %q", result.exitCode, result.stderr)
	}
}

// --- PostgreSQL integration -------------------------------------------------

type testDB struct {
	t   *testing.T
	env []string
}

func requireDB(t *testing.T) testDB {
	t.Helper()
	url := os.Getenv("MEMORYCTL_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set MEMORYCTL_TEST_DATABASE_URL to run PostgreSQL integration tests")
	}
	db := testDB{t: t, env: []string{"MEMORY_DATABASE_URL=" + url}}
	db.ok("init")
	return db
}

func (db testDB) ok(args ...string) string {
	db.t.Helper()
	result := runCLI(db.t, db.env, args...)
	if result.exitCode != 0 {
		db.t.Fatalf("memoryctl %v: exit %d\nstderr: %s", args, result.exitCode, result.stderr)
	}
	return result.stdout
}

type itemJSON struct {
	ID           int64    `json:"id"`
	ProjectKey   string   `json:"project_key"`
	ItemType     string   `json:"item_type"`
	Status       string   `json:"status"`
	Title        string   `json:"title"`
	Tags         []string `json:"tags"`
	SupersedesID *int64   `json:"supersedes_item_id,omitempty"`
}

func (db testDB) create(kind string, args ...string) itemJSON {
	db.t.Helper()
	var item itemJSON
	decodeJSON(db.t, db.ok(append([]string{kind}, args...)...), &item)
	if item.ID == 0 {
		db.t.Fatalf("%s returned no id", kind)
	}
	return item
}

func uniqueProject(t *testing.T) string {
	return fmt.Sprintf("test-%s-%d", strings.ToLower(t.Name()), time.Now().UnixNano())
}

func TestIntegrationInitIsIdempotent(t *testing.T) {
	db := requireDB(t)
	if out := db.ok("init"); strings.TrimSpace(out) != "schema initialized" {
		t.Fatalf("second init: %q", out)
	}
}

func TestIntegrationDBFlagOverridesEnv(t *testing.T) {
	url := os.Getenv("MEMORYCTL_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set MEMORYCTL_TEST_DATABASE_URL to run PostgreSQL integration tests")
	}
	env := []string{"MEMORY_DATABASE_URL=postgres://nobody@127.0.0.1:1/none?connect_timeout=2"}
	result := runCLI(t, env, "checkpoints", "--project", uniqueProject(t), "--db", url)
	if result.exitCode != 0 {
		t.Fatalf("--db should win over MEMORY_DATABASE_URL: exit %d, stderr %q", result.exitCode, result.stderr)
	}
}

func TestIntegrationContextWorkflow(t *testing.T) {
	db := requireDB(t)
	project := uniqueProject(t)
	p := []string{"--project", project}

	checkpoint := db.create("checkpoint", append(p, "--title", "Rate limiter: token bucket in place")...)
	decision := db.create("decision", append(p, "--title", "Use a token bucket per API key", "--body", "Fixed windows burst at edges.")...)
	blocker := db.create("blocker", append(p, "--title", "Staging Redis is shared")...)
	task := db.create("task", append(p, "--title", "Add a 429 test for the bulk endpoint")...)
	otherDecision := db.create("decision", append(p, "--title", "Structured JSON logs")...)
	note := db.create("note", append(p, "--title", "Load test of the token bucket refill rate")...)

	if checkpoint.ItemType != "checkpoint" || checkpoint.Status != "active" ||
		decision.Status != "verified" || blocker.Status != "blocked" || task.Status != "open" {
		t.Fatalf("unexpected defaults: %+v %+v %+v %+v", checkpoint, decision, blocker, task)
	}

	var ctxOut struct {
		Mode             string     `json:"mode"`
		LatestCheckpoint *itemJSON  `json:"latest_checkpoint"`
		OpenBlockers     []itemJSON `json:"open_blockers"`
		RecentDecisions  []itemJSON `json:"recent_decisions"`
		ActiveTasks      []itemJSON `json:"active_tasks"`
		RelevantHits     []itemJSON `json:"relevant_hits"`
	}
	decodeJSON(t, db.ok("context", "--project", project, "--query", "token bucket"), &ctxOut)
	if ctxOut.Mode != "compact" || ctxOut.LatestCheckpoint == nil || ctxOut.LatestCheckpoint.ID != checkpoint.ID {
		t.Fatalf("context checkpoint: %+v", ctxOut)
	}
	if !hasID(ctxOut.OpenBlockers, blocker.ID) || !hasID(ctxOut.RecentDecisions, decision.ID) || !hasID(ctxOut.ActiveTasks, task.ID) {
		t.Fatalf("context lists: %+v", ctxOut)
	}
	// A query narrows the typed lists to matching items and puts other
	// matches in relevant_hits.
	if hasID(ctxOut.RecentDecisions, otherDecision.ID) {
		t.Errorf("decision not matching the query is listed: %+v", ctxOut.RecentDecisions)
	}
	if !hasID(ctxOut.RelevantHits, note.ID) || hasID(ctxOut.RelevantHits, decision.ID) {
		t.Errorf("relevant_hits should hold the note and not repeat the decision: %+v", ctxOut.RelevantHits)
	}

	var hits []itemJSON
	decodeJSON(t, db.ok(append([]string{"search"}, append(p, "--query", "token bucket")...)...), &hits)
	if !hasID(hits, decision.ID) || !hasID(hits, note.ID) || hasID(hits, otherDecision.ID) {
		t.Errorf("search: %+v", hits)
	}

	// Resolving the blocker removes it from context.
	db.ok(append([]string{"status"}, append(p, "--id", fmt.Sprint(blocker.ID), "--status", "resolved")...)...)
	decodeJSON(t, db.ok(append([]string{"context"}, p...)...), &ctxOut)
	if hasID(ctxOut.OpenBlockers, blocker.ID) {
		t.Errorf("resolved blocker still in context: %+v", ctxOut.OpenBlockers)
	}

	// Links and refs are accepted and returned.
	var link struct {
		LinkType string `json:"link_type"`
	}
	decodeJSON(t, db.ok(append([]string{"link"}, append(p, "--from", fmt.Sprint(task.ID), "--to", fmt.Sprint(decision.ID), "--type", "implements")...)...), &link)
	if link.LinkType != "implements" {
		t.Errorf("link: %+v", link)
	}
	var ref struct {
		RefKind  string `json:"ref_kind"`
		RepoPath string `json:"repo_path"`
	}
	decodeJSON(t, db.ok(append([]string{"ref"}, append(p, "--item", fmt.Sprint(decision.ID), "--kind", "file", "--path", "internal/ratelimit/bucket.go")...)...), &ref)
	if ref.RefKind != "file" || ref.RepoPath != "internal/ratelimit/bucket.go" {
		t.Errorf("ref: %+v", ref)
	}

	// The schema rejects values outside its CHECK constraints.
	result := runCLI(t, db.env, append([]string{"status"}, append(p, "--id", fmt.Sprint(task.ID), "--status", "wip")...)...)
	if result.exitCode == 0 {
		t.Errorf("status wip should fail")
	}
}

func TestIntegrationImportPurgeRename(t *testing.T) {
	db := requireDB(t)
	project := uniqueProject(t)
	renamed := project + "-renamed"
	handoff := filepath.Join(t.TempDir(), "HANDOFF.md")
	writeFile(t, handoff, "# Handoff\n\nIntro.\n\n## Decisions\n\nKeep it.\n\n## Next steps\n\n- write tests\n")

	var imported struct {
		Items []itemJSON `json:"items"`
		Links []any      `json:"links"`
	}
	decodeJSON(t, db.ok("import-handoff", "--project", project, "--file", handoff), &imported)
	if len(imported.Items) != 2 || imported.Items[0].ItemType != "decision" || imported.Items[1].ItemType != "task" || len(imported.Links) != 2 {
		t.Fatalf("import: %+v", imported)
	}
	db.create("decision", "--project", project, "--title", "A manual decision")

	result := runCLI(t, db.env, "purge-imports", "--project", project)
	if result.exitCode == 0 || !strings.Contains(result.stderr, "would delete 3 items") {
		t.Fatalf("purge without --yes: exit %d, stderr %q", result.exitCode, result.stderr)
	}
	db.ok("purge-imports", "--project", project, "--yes")

	var items []itemJSON
	decodeJSON(t, db.ok("list", "--project", project), &items)
	if len(items) != 1 || items[0].Title != "A manual decision" {
		t.Fatalf("after purge: %+v", items)
	}

	var renameOut struct {
		Updated struct{ Items int64 } `json:"updated"`
	}
	decodeJSON(t, db.ok("rename-project", "--from", project, "--to", renamed, "--yes"), &renameOut)
	if renameOut.Updated.Items != 1 {
		t.Fatalf("rename: %+v", renameOut)
	}
	decodeJSON(t, db.ok("list", "--project", project), &items)
	if len(items) != 0 {
		t.Errorf("old key still has items: %+v", items)
	}
	decodeJSON(t, db.ok("list", "--project", renamed), &items)
	if len(items) != 1 {
		t.Errorf("new key: %+v", items)
	}
}

func TestIntegrationSemanticSearch(t *testing.T) {
	db := requireDB(t)
	project := uniqueProject(t)
	target := db.create("decision", "--project", project, "--title", "Use a token bucket per API key", "--body", "Token bucket refill smooths burst traffic.")
	db.create("note", "--project", project, "--title", "Log format", "--body", "Structured JSON logs with request ids.")

	db.ok("chunk-items", "--project", project)
	var synced map[string]any
	decodeJSON(t, db.ok("embed-sync", "--project", project, "--provider", "hash"), &synced)

	var out struct {
		Hits []struct {
			ItemID int64   `json:"item_id"`
			Score  float64 `json:"score"`
		} `json:"hits"`
	}
	decodeJSON(t, db.ok("semantic-search", "--project", project, "--query", "token bucket burst", "--provider", "hash", "--limit", "1"), &out)
	if len(out.Hits) != 1 || out.Hits[0].ItemID != target.ID {
		t.Fatalf("semantic-search: %+v (synced %v)", out, synced)
	}
}

func TestIntegrationSupersedesWorkflow(t *testing.T) {
	db := requireDB(t)
	project := uniqueProject(t)

	// 1. Successful atomic replacement.
	oldDecision := db.create("decision", "--project", project, "--title", "Use RabbitMQ for payment events", "--body", "Initial choice.")
	newDecision := db.create("add", "--project", project, "--type", "decision", "--status", "verified",
		"--supersedes", fmt.Sprint(oldDecision.ID), "--title", "Use Kafka for payment events", "--body", "Partitioned log.")
	if newDecision.SupersedesID == nil || *newDecision.SupersedesID != oldDecision.ID {
		t.Fatalf("expected supersedes_item_id=%d, got %v", oldDecision.ID, newDecision.SupersedesID)
	}
	if newDecision.Status != "verified" {
		t.Fatalf("expected new decision status=verified, got %q", newDecision.Status)
	}

	var items []itemJSON
	decodeJSON(t, db.ok("list", "--project", project), &items)
	if len(items) != 2 {
		t.Fatalf("expected 2 items, got %d: %+v", len(items), items)
	}
	oldItem, ok := findItem(items, oldDecision.ID)
	if !ok || oldItem.Status != "superseded" {
		t.Fatalf("expected old item %d to be superseded, got %+v (found=%v)", oldDecision.ID, oldItem, ok)
	}

	var ctxOut struct {
		RecentDecisions []itemJSON `json:"recent_decisions"`
	}
	decodeJSON(t, db.ok("context", "--project", project), &ctxOut)
	if hasID(ctxOut.RecentDecisions, oldDecision.ID) {
		t.Errorf("superseded decision %d still appears in context: %+v", oldDecision.ID, ctxOut.RecentDecisions)
	}
	if !hasID(ctxOut.RecentDecisions, newDecision.ID) {
		t.Errorf("new decision %d missing from context: %+v", newDecision.ID, ctxOut.RecentDecisions)
	}

	// 2. Already superseded target must fail without inserting.
	res := runCLI(t, db.env, "add", "--project", project, "--type", "decision",
		"--supersedes", fmt.Sprint(oldDecision.ID), "--title", "Use NATS instead")
	if res.exitCode == 0 || !strings.Contains(res.stderr, "already superseded") {
		t.Fatalf("expected already superseded error, got exit=%d stderr=%q", res.exitCode, res.stderr)
	}
	decodeJSON(t, db.ok("list", "--project", project), &items)
	if len(items) != 2 {
		t.Fatalf("expected item count to remain 2, got %d", len(items))
	}

	// 3. Missing target must fail without inserting.
	res = runCLI(t, db.env, "add", "--project", project, "--type", "decision",
		"--supersedes", "999999999", "--title", "Replace missing target")
	if res.exitCode == 0 || !strings.Contains(res.stderr, "does not exist") {
		t.Fatalf("expected missing target error, got exit=%d stderr=%q", res.exitCode, res.stderr)
	}
	decodeJSON(t, db.ok("list", "--project", project), &items)
	if len(items) != 2 {
		t.Fatalf("expected item count to remain 2, got %d", len(items))
	}

	// 4. Archived target must fail without inserting.
	archived := db.create("decision", "--project", project, "--title", "Archived decision")
	db.ok("status", "--project", project, "--id", fmt.Sprint(archived.ID), "--status", "archived")
	res = runCLI(t, db.env, "add", "--project", project, "--type", "decision",
		"--supersedes", fmt.Sprint(archived.ID), "--title", "Replace archived target")
	if res.exitCode == 0 || !strings.Contains(res.stderr, "archived") {
		t.Fatalf("expected archived target error, got exit=%d stderr=%q", res.exitCode, res.stderr)
	}
	decodeJSON(t, db.ok("list", "--project", project), &items)
	if len(items) != 3 {
		t.Fatalf("expected item count to remain 3, got %d", len(items))
	}

	// 5. Wrong-project target must fail without modifying either project.
	otherProject := project + "-other"
	otherItem := db.create("decision", "--project", otherProject, "--title", "Decision in another project")
	res = runCLI(t, db.env, "add", "--project", project, "--type", "decision",
		"--supersedes", fmt.Sprint(otherItem.ID), "--title", "Cross-project supersede")
	if res.exitCode == 0 || !strings.Contains(res.stderr, "belongs to project") {
		t.Fatalf("expected cross-project error, got exit=%d stderr=%q", res.exitCode, res.stderr)
	}
	decodeJSON(t, db.ok("list", "--project", project), &items)
	if len(items) != 3 {
		t.Fatalf("expected target project item count to remain 3, got %d", len(items))
	}
	var otherItems []itemJSON
	decodeJSON(t, db.ok("list", "--project", otherProject), &otherItems)
	if len(otherItems) != 1 || otherItems[0].Status != "verified" {
		t.Fatalf("expected other project item unchanged, got %+v", otherItems)
	}

	// 6. Insert failure inside transaction must roll back and leave target unchanged.
	live := db.create("decision", "--project", project, "--title", "Live decision protected by rollback")
	res = runCLI(t, db.env, "add", "--project", project, "--type", "decision",
		"--supersedes", fmt.Sprint(live.ID), "--status", "invalid-status", "--title", "Should fail insert")
	if res.exitCode == 0 {
		t.Fatalf("expected invalid status insert to fail")
	}
	decodeJSON(t, db.ok("list", "--project", project), &items)
	if len(items) != 4 {
		t.Fatalf("expected item count to remain 4 after rollback, got %d", len(items))
	}
	liveAfter, ok := findItem(items, live.ID)
	if !ok || liveAfter.Status != "verified" {
		t.Fatalf("expected target item %d to remain verified after rollback, got %+v", live.ID, liveAfter)
	}
}

func findItem(items []itemJSON, id int64) (itemJSON, bool) {
	for _, item := range items {
		if item.ID == id {
			return item, true
		}
	}
	return itemJSON{}, false
}

func hasID(items []itemJSON, id int64) bool {
	for _, item := range items {
		if item.ID == id {
			return true
		}
	}
	return false
}

func decodeJSON(t *testing.T, raw string, target any) {
	t.Helper()
	if err := json.Unmarshal([]byte(raw), target); err != nil {
		t.Fatalf("decode JSON: %v\n%s", err, raw)
	}
}

func writeFile(t *testing.T, path string, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
