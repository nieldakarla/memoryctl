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
	if got, want := client.toolNames(), []string{"context", "search"}; !slices.Equal(got, want) {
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
