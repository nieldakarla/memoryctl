package main

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"slices"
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
	if got, want := client.toolNames(), []string{"context", "record", "search"}; !slices.Equal(got, want) {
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
	if len(result.Tools) != 3 {
		t.Fatalf("tools/list: %d tools, want 3", len(result.Tools))
	}
	for _, tool := range result.Tools {
		hints := tool.Annotations
		if hints == nil || hints.OpenWorldHint == nil || *hints.OpenWorldHint {
			t.Errorf("%s: want openWorldHint false, got %+v", tool.Name, hints)
			continue
		}
		if wantReadOnly := tool.Name != "record"; hints.ReadOnlyHint != wantReadOnly {
			t.Errorf("%s: readOnlyHint %v, want %v", tool.Name, hints.ReadOnlyHint, wantReadOnly)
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
	_, err := client.session.CallTool(client.ctx, &mcp.CallToolParams{
		Name: "record", Arguments: map[string]any{"type": "note", "title": "Forbidden"},
	})
	if err == nil || !strings.Contains(err.Error(), "unknown tool") {
		t.Fatalf("expected unknown tool error for record, got %v", err)
	}
	sameJSON(t, "read-only list", db.ok("list", "--project", project), before)
	client.ok("context", nil)
	sameJSON(t, "read-only search", client.ok("search", map[string]any{"query": "token"}),
		db.ok("search", "--project", project, "--query", "token"))
}
