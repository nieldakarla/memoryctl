package main

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// mcpClient drives a real "memoryctl mcp" process over stdio.
type mcpClient struct {
	t       *testing.T
	ctx     context.Context
	session *mcp.ClientSession
}

// startMCP starts "memoryctl mcp --project project" with any extra flags and
// completes the MCP handshake.
func (db testDB) startMCP(project string, flags ...string) mcpClient {
	db.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	db.t.Cleanup(cancel)

	cmd := cliCommand(db.t, db.env, append([]string{"mcp", "--project", project}, flags...)...)
	cmd.Stderr = os.Stderr
	client := mcp.NewClient(&mcp.Implementation{Name: "memoryctl-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		db.t.Fatalf("connect to memoryctl mcp: %v", err)
	}
	db.t.Cleanup(func() {
		// Close closes the server's stdin and reports a non-zero exit.
		if err := session.Close(); err != nil {
			db.t.Errorf("close memoryctl mcp: %v", err)
		}
	})
	return mcpClient{t: db.t, ctx: ctx, session: session}
}

func (c mcpClient) toolNames() []string {
	c.t.Helper()
	result, err := c.session.ListTools(c.ctx, nil)
	if err != nil {
		c.t.Fatalf("tools/list: %v", err)
	}
	var names []string
	for _, tool := range result.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	return names
}

// call returns the text of a tool result and whether it is a tool error.
func (c mcpClient) call(tool string, args map[string]any) (string, bool) {
	c.t.Helper()
	result, err := c.session.CallTool(c.ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		c.t.Fatalf("tools/call %s: %v", tool, err)
	}
	if len(result.Content) != 1 {
		c.t.Fatalf("tools/call %s: %d content blocks, want 1", tool, len(result.Content))
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		c.t.Fatalf("tools/call %s: content is %T, want text", tool, result.Content[0])
	}
	return text.Text, result.IsError
}

func (c mcpClient) ok(tool string, args map[string]any) string {
	c.t.Helper()
	text, isError := c.call(tool, args)
	if isError {
		c.t.Fatalf("tools/call %s %v: %s", tool, args, text)
	}
	return text
}

func (c mcpClient) fails(tool string, args map[string]any, want string) {
	c.t.Helper()
	text, isError := c.call(tool, args)
	if !isError || !strings.Contains(text, want) {
		c.t.Errorf("tools/call %s %v: error %v, text %q, want an error containing %q", tool, args, isError, text, want)
	}
}

func sameJSON(t *testing.T, label string, got string, want string) {
	t.Helper()
	var gotValue, wantValue any
	if err := json.Unmarshal([]byte(got), &gotValue); err != nil {
		t.Fatalf("%s: decode %q: %v", label, got, err)
	}
	if err := json.Unmarshal([]byte(want), &wantValue); err != nil {
		t.Fatalf("%s: decode %q: %v", label, want, err)
	}
	if !reflect.DeepEqual(gotValue, wantValue) {
		t.Errorf("%s: tool output differs from the CLI\ntool: %s\ncli: %s", label, got, want)
	}
}

func TestIntegrationMCPReadTools(t *testing.T) {
	db := requireDB(t)
	project := uniqueProject(t)
	decision := db.create("decision", "--project", project, "--title", "Use a token bucket per API key")
	db.create("blocker", "--project", project, "--title", "Staging token store is shared")
	db.create("checkpoint", "--project", project, "--title", "Limiter in place")
	db.create("decision", "--project", project+"-other", "--title", "Other token decision")

	client := db.startMCP(project)
	if got, want := client.toolNames(), []string{"context", "link", "record", "ref", "search", "set_status"}; !slices.Equal(got, want) {
		t.Fatalf("tools/list: %v, want %v", got, want)
	}

	// The tools return what the CLI prints.
	cases := []struct {
		tool string
		args map[string]any
		cli  []string
	}{
		{"context", nil, nil},
		{"context", map[string]any{"query": "token"}, []string{"--query", "token"}},
		{"search", map[string]any{"query": "token"}, []string{"--query", "token"}},
		{"search", map[string]any{"query": "token", "type": "decision", "status": "verified"}, []string{"--query", "token", "--type", "decision", "--status", "verified"}},
		{"search", map[string]any{"query": "token", "limit": 1}, []string{"--query", "token", "--limit", "1"}},
		{"search", map[string]any{"query": "nomatch"}, []string{"--query", "nomatch"}},
	}
	for _, tc := range cases {
		cli := db.ok(append([]string{tc.tool, "--project", project}, tc.cli...)...)
		sameJSON(t, tc.tool+" "+strings.Join(tc.cli, " "), client.ok(tc.tool, tc.args), cli)
	}

	var hits []itemJSON
	decodeJSON(t, client.ok("search", map[string]any{"query": "token", "type": "decision"}), &hits)
	if len(hits) != 1 || hits[0].ID != decision.ID {
		t.Errorf("search must find only this project's decision: %+v", hits)
	}

	// Errors are reported to the agent and the server keeps working.
	client.fails("search", map[string]any{"query": "  "}, "requires a query")
	client.fails("search", map[string]any{}, "query")
	client.fails("search", map[string]any{"query": "token", "project": project + "-other"}, "project")
	client.ok("context", nil)
}

// Listing tools does not touch the store, so this needs no database.
func TestMCPToolAnnotations(t *testing.T) {
	ctx := context.Background()
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	server, err := newMCPServer(nil, "project", false).Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	result, err := client.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Tools) != 6 {
		t.Fatalf("tools/list: %d tools, want 6", len(result.Tools))
	}
	for _, tool := range result.Tools {
		hints := tool.Annotations
		if hints == nil || hints.OpenWorldHint == nil || *hints.OpenWorldHint {
			t.Errorf("%s: want openWorldHint false, got %+v", tool.Name, hints)
			continue
		}
		wantReadOnly := tool.Name == "context" || tool.Name == "search"
		if hints.ReadOnlyHint != wantReadOnly {
			t.Errorf("%s: readOnlyHint %v, want %v", tool.Name, hints.ReadOnlyHint, wantReadOnly)
		}
		// Only record and set_status change existing items; link and ref only add.
		wantDestructive := tool.Name == "record" || tool.Name == "set_status"
		if destructive := hints.DestructiveHint == nil || *hints.DestructiveHint; !wantReadOnly && destructive != wantDestructive {
			t.Errorf("%s: destructiveHint %v, want %v", tool.Name, destructive, wantDestructive)
		}
	}
}

func TestIntegrationMCPRecord(t *testing.T) {
	env := requireDB(t).env
	for _, kind := range []string{"decision", "blocker", "task", "note", "checkpoint"} {
		t.Run(kind, func(t *testing.T) {
			db := testDB{t: t, env: env}
			project := uniqueProject(t)
			client := db.startMCP(project)
			title := "Token bucket " + kind
			result := client.ok("record", map[string]any{
				"type": kind, "title": title, "body": "Limit bursts", "tags": "api, burst,api",
				"area": "gateway", "created_by": "codex",
			})
			sameJSON(t, "stored item", db.ok("list", "--project", project), "["+result+"]")
			cli := db.ok(kind, "--project", project, "--title", title, "--body", "Limit bursts",
				"--tags", "api, burst,api", "--area", "gateway", "--created-by", "codex")

			// Compare the full CLI result apart from generated IDs and times.
			var got, want map[string]any
			decodeJSON(t, result, &got)
			decodeJSON(t, cli, &want)
			if (got["checkpointed_at"] != nil) != (kind == "checkpoint") {
				t.Errorf("unexpected checkpoint time for %s: %v", kind, got["checkpointed_at"])
			}
			for _, key := range []string{"id", "created_at", "updated_at", "checkpointed_at"} {
				delete(got, key)
				delete(want, key)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("record returned %s, CLI returned %s", result, cli)
			}
		})
	}
}

func TestIntegrationMCPRecordSupersedes(t *testing.T) {
	db := requireDB(t)
	project := uniqueProject(t)
	client := db.startMCP(project)
	old := db.create("decision", "--project", project, "--title", "Use RabbitMQ")
	other := db.create("decision", "--project", project+"-other", "--title", "Other project")
	before := db.ok("list", "--project", project)
	otherBefore := db.ok("list", "--project", other.ProjectKey)

	client.fails("record", map[string]any{"type": "issue", "title": "Unsupported"}, "type")
	client.fails("record", map[string]any{"type": "note"}, "title")
	client.fails("record", map[string]any{"type": "note", "title": ""}, "title")
	client.fails("record", map[string]any{"type": "note", "title": "Override", "project": other.ProjectKey}, "project")
	replace := func(id int64, title string) map[string]any {
		return map[string]any{"type": "decision", "title": title, "supersedes": id}
	}
	client.fails("record", replace(0, "Zero"), "positive")
	client.fails("record", replace(-1, "Negative"), "positive")
	// A missing target and a target outside this project must look identical.
	foreign, foreignErr := client.call("record", replace(other.ID, "Wrong project"))
	missing, missingErr := client.call("record", replace(999999999, "Missing"))
	if !foreignErr || !missingErr || foreign != missing || foreign != "supersede target not found in this project" {
		t.Fatalf("expected identical project-neutral errors, got foreign %q and missing %q", foreign, missing)
	}
	// PostgreSQL rejects a NUL in text during the insert, after the target is locked.
	client.fails("record", replace(old.ID, "Invalid\x00title"), "insert superseding item")
	sameJSON(t, "failed writes", db.ok("list", "--project", project), before)
	sameJSON(t, "other project", db.ok("list", "--project", other.ProjectKey), otherBefore)

	var replacement itemJSON
	decodeJSON(t, client.ok("record", replace(old.ID, "Use Kafka")), &replacement)
	if replacement.SupersedesID == nil || *replacement.SupersedesID != old.ID || replacement.Status != "verified" {
		t.Fatalf("unexpected replacement: %+v", replacement)
	}
	client.fails("record", replace(old.ID, "Use NATS"), "already superseded")
	var items []itemJSON
	decodeJSON(t, db.ok("list", "--project", project), &items)
	target, ok := findItem(items, old.ID)
	if !ok || target.Status != "superseded" || len(items) != 2 || !hasID(items, replacement.ID) {
		t.Fatalf("expected one replacement and its superseded target, got %+v", items)
	}
}

func TestIntegrationMCPReadOnly(t *testing.T) {
	db := requireDB(t)
	project := uniqueProject(t)
	db.create("note", "--project", project, "--title", "Token limit")
	before := db.ok("list", "--project", project)
	client := db.startMCP(project, "--read-only")
	if got, want := client.toolNames(), []string{"context", "search"}; !slices.Equal(got, want) {
		t.Fatalf("tools/list: %v, want %v", got, want)
	}
	// An unregistered tool returns a protocol error, not a tool result.
	for tool, args := range map[string]map[string]any{
		"record":     {"type": "note", "title": "Forbidden"},
		"set_status": {"id": 1, "status": "archived"},
		"link":       {"from": 1, "to": 2, "type": "relates_to"},
		"ref":        {"item": 1, "kind": "url", "url": "https://example.com"},
	} {
		_, err := client.session.CallTool(client.ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err == nil || !strings.Contains(err.Error(), "unknown tool") {
			t.Fatalf("expected unknown tool error for %s, got %v", tool, err)
		}
	}
	sameJSON(t, "read-only list", db.ok("list", "--project", project), before)
	client.ok("context", nil)
	sameJSON(t, "read-only search", client.ok("search", map[string]any{"query": "token"}),
		db.ok("search", "--project", project, "--query", "token"))
}

// withoutGenerated decodes raw and drops the fields that differ between two
// otherwise identical writes.
func withoutGenerated(t *testing.T, raw string, keys ...string) map[string]any {
	t.Helper()
	var value map[string]any
	decodeJSON(t, raw, &value)
	for _, key := range append([]string{"id", "created_at"}, keys...) {
		delete(value, key)
	}
	return value
}

func TestIntegrationMCPSetStatus(t *testing.T) {
	db := requireDB(t)
	project := uniqueProject(t)
	blocker := db.create("blocker", "--project", project, "--title", "Staging token store is shared")
	twin := db.create("blocker", "--project", project, "--title", "Staging token store is shared")
	other := db.create("blocker", "--project", project+"-other", "--title", "Other project")
	client := db.startMCP(project)

	id := func(item itemJSON) string { return strconv.FormatInt(item.ID, 10) }
	got := withoutGenerated(t, client.ok("set_status", map[string]any{"id": blocker.ID, "status": "resolved"}), "updated_at", "resolved_at")
	want := withoutGenerated(t, db.ok("status", "--project", project, "--id", id(twin), "--status", "resolved"), "updated_at", "resolved_at")
	if got["status"] != "resolved" || !reflect.DeepEqual(got, want) {
		t.Errorf("set_status returned %v, CLI returned %v", got, want)
	}

	otherBefore := db.ok("list", "--project", other.ProjectKey)
	before := db.ok("list", "--project", project)
	client.fails("set_status", map[string]any{"id": blocker.ID, "status": "done"}, `status "done" is not one of`)
	client.fails("set_status", map[string]any{"id": blocker.ID}, "status")
	client.fails("set_status", map[string]any{"id": 0, "status": "archived"}, "positive")
	// A missing item and an item outside this project must look identical.
	foreign, foreignErr := client.call("set_status", map[string]any{"id": other.ID, "status": "archived"})
	missing, missingErr := client.call("set_status", map[string]any{"id": 999999999, "status": "archived"})
	if !foreignErr || !missingErr || foreign != missing || foreign != "item not found in this project" {
		t.Fatalf("expected identical project-neutral errors, got foreign %q and missing %q", foreign, missing)
	}
	sameJSON(t, "failed updates", db.ok("list", "--project", project), before)
	sameJSON(t, "other project", db.ok("list", "--project", other.ProjectKey), otherBefore)
}

func TestIntegrationMCPLink(t *testing.T) {
	db := requireDB(t)
	project := uniqueProject(t)
	task := db.create("task", "--project", project, "--title", "Split the token store")
	blocker := db.create("blocker", "--project", project, "--title", "Staging token store is shared")
	note := db.create("note", "--project", project, "--title", "Token store notes")
	other := db.create("blocker", "--project", project+"-other", "--title", "Other project")
	client := db.startMCP(project)

	got := withoutGenerated(t, client.ok("link", map[string]any{"from": task.ID, "to": blocker.ID, "type": "fixes", "created_by": "codex"}), "from_item_id")
	want := withoutGenerated(t, db.ok("link", "--project", project, "--from", strconv.FormatInt(note.ID, 10),
		"--to", strconv.FormatInt(blocker.ID, 10), "--type", "fixes", "--created-by", "codex"), "from_item_id")
	if !reflect.DeepEqual(got, want) {
		t.Errorf("link returned %v, CLI returned %v", got, want)
	}

	link := func(from, to int64, linkType string) map[string]any {
		return map[string]any{"from": from, "to": to, "type": linkType}
	}
	client.fails("link", link(task.ID, blocker.ID, "depends_on"), `type "depends_on" is not one of`)
	client.fails("link", link(0, blocker.ID, "fixes"), "from must be a positive")
	client.fails("link", link(task.ID, -1, "fixes"), "to must be a positive")
	client.fails("link", link(task.ID, blocker.ID, "fixes"), "duplicate")
	// Either end in another project fails like a missing item.
	for _, args := range []map[string]any{
		link(task.ID, other.ID, "relates_to"),
		link(other.ID, task.ID, "relates_to"),
		link(task.ID, 999999999, "relates_to"),
	} {
		client.fails("link", args, "create link: item not found in this project")
	}
}

func TestIntegrationMCPRef(t *testing.T) {
	db := requireDB(t)
	project := uniqueProject(t)
	decision := db.create("decision", "--project", project, "--title", "Use a token bucket per API key")
	other := db.create("decision", "--project", project+"-other", "--title", "Other project")
	client := db.startMCP(project)

	got := withoutGenerated(t, client.ok("ref", map[string]any{
		"item": decision.ID, "kind": "symbol", "label": "limiter", "path": "internal/limit/bucket.go",
		"symbol": "Bucket.Take", "commit": "abc123", "line_start": 10, "line_end": 42,
	}))
	want := withoutGenerated(t, db.ok("ref", "--project", project, "--item", strconv.FormatInt(decision.ID, 10),
		"--kind", "symbol", "--label", "limiter", "--path", "internal/limit/bucket.go", "--symbol", "Bucket.Take",
		"--commit", "abc123", "--line-start", "10", "--line-end", "42"))
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ref returned %v, CLI returned %v", got, want)
	}
	client.ok("ref", map[string]any{"item": decision.ID, "kind": "url", "url": "https://example.com/rfc"})

	client.fails("ref", map[string]any{"item": decision.ID, "kind": "branch"}, `kind "branch" is not one of`)
	client.fails("ref", map[string]any{"item": 0, "kind": "url"}, "positive")
	client.fails("ref", map[string]any{"item": other.ID, "kind": "url"}, "create ref: item not found in this project")
	client.fails("ref", map[string]any{"item": 999999999, "kind": "url"}, "create ref: item not found in this project")
}
