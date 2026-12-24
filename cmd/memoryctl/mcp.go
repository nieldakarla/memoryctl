package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	projectmemory "github.com/nunseik/memoryctl/internal/memory"
)

// commandTimeout bounds one CLI command, and one tool call of the MCP server.
const commandTimeout = 30 * time.Second

// runMCP serves MCP over stdin/stdout until the client disconnects. Stdout
// carries the protocol, so nothing else may print to it.
func runMCP(ctx context.Context, args []string) error {
	fs := newFlagSet("mcp")
	projectKey := fs.String("project", "", "project key, fixed for every tool call")
	readOnly := fs.Bool("read-only", false, "register only context and search")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*projectKey) == "" {
		return errors.New("mcp requires --project")
	}

	connectCtx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	store, err := openStore(connectCtx)
	if err != nil {
		return err
	}
	defer store.Close()

	return newMCPServer(store, *projectKey, *readOnly).Run(ctx, &mcp.StdioTransport{})
}

func newMCPServer(store *projectmemory.Store, projectKey string, readOnly bool) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{
		Name:    "memoryctl",
		Version: strings.TrimPrefix(versionString(), "memoryctl "),
	}, &mcp.ServerOptions{
		// Replaces the SDK default, which advertises logging. The tools
		// capability is added when tools are registered.
		Capabilities: &mcp.ServerCapabilities{},
	})
	addReadTools(server, store, projectKey)
	if !readOnly {
		addRecordTool(server, store, projectKey)
		addUpdateTools(server, store, projectKey)
	}
	return server
}

type contextToolInput struct {
	Query string `json:"query,omitempty" jsonschema:"topic of the task, in a few words; omit for a general overview"`
}

type searchToolInput struct {
	Query  string `json:"query" jsonschema:"words to look for; an item must contain all of them"`
	Type   string `json:"type,omitempty" jsonschema:"only items of this type, for example decision, blocker, task, note or checkpoint"`
	Status string `json:"status,omitempty" jsonschema:"only items with this status, for example open, active, blocked, verified, resolved or superseded"`
	Limit  int    `json:"limit,omitempty" jsonschema:"maximum number of items (default 10)"`
}

func addReadTools(server *mcp.Server, store *projectmemory.Store, projectKey string) {
	closedWorld := false
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: &closedWorld}

	addTool(server, &mcp.Tool{
		Name: "context",
		Description: "Load a compact summary of this project's memory: latest checkpoint, open blockers, recent decisions " +
			"and active tasks. Call it before starting meaningful work, with the topic as query.",
		Annotations: readOnly,
	}, func(ctx context.Context, input contextToolInput) (any, error) {
		output, err := loadContextOutput(ctx, store, projectKey, strings.TrimSpace(input.Query))
		if err != nil {
			return nil, err
		}
		return compactContextOutput(output), nil
	})

	addTool(server, &mcp.Tool{
		Name: "search",
		Description: "Full-text search of this project's memory, returning full items. Use it to find a specific earlier " +
			"decision, blocker or task. It matches whole words without stemming: search for \"limit\", not \"limiting\".",
		Annotations: readOnly,
	}, func(ctx context.Context, input searchToolInput) (any, error) {
		if strings.TrimSpace(input.Query) == "" {
			return nil, errors.New("search requires a query")
		}
		return store.SearchItems(ctx, projectmemory.SearchFilter{
			ProjectKey: projectKey,
			Query:      input.Query,
			ItemType:   input.Type,
			Status:     input.Status,
			Limit:      input.Limit,
		})
	})
}

type recordToolInput struct {
	Type       string `json:"type" jsonschema:"decision, blocker, task, note or checkpoint"`
	Title      string `json:"title" jsonschema:"short title for the item"`
	Body       string `json:"body,omitempty" jsonschema:"details in Markdown"`
	Tags       string `json:"tags,omitempty" jsonschema:"comma-separated tags in addition to the item type"`
	Area       string `json:"area,omitempty" jsonschema:"workstream, for example api or web"`
	CreatedBy  string `json:"created_by,omitempty" jsonschema:"agent name (default memoryctl)"`
	Supersedes *int64 `json:"supersedes,omitempty" jsonschema:"ID of the item to mark superseded in the same transaction"`
}

func addRecordTool(server *mcp.Server, store *projectmemory.Store, projectKey string) {
	closedWorld := false
	addTool(server, &mcp.Tool{
		Name: "record",
		Description: "Search before creating an item. Record only what a future contributor needs and cannot recover from code or git log: " +
			"decisions with reasons, non-obvious bugs with their cause and prevention (note), blockers with a next action, " +
			"or concrete tasks not tracked elsewhere. When a decision changes, pass its old ID as supersedes to avoid two live decisions. " +
			"After durable progress, write one concise checkpoint with verified state, open blockers and the next step. Refer to items by ID.",
		// DestructiveHint keeps its default (true): supersedes changes an existing item.
		Annotations: &mcp.ToolAnnotations{OpenWorldHint: &closedWorld},
	}, func(ctx context.Context, input recordToolInput) (any, error) {
		item, err := quickAddInput(projectKey, input.Type, input.Title, input.Tags)
		if err != nil {
			return nil, err
		}
		item.BodyMD = input.Body
		item.Area = input.Area
		item.CreatedBy = input.CreatedBy
		item.SupersedesItemID = input.Supersedes
		created, err := store.CreateItem(ctx, item)
		var targetErr *projectmemory.SupersedeTargetError
		if errors.As(err, &targetErr) {
			return nil, errors.New("supersede target not found in this project")
		}
		return created, err
	})
}

type setStatusToolInput struct {
	ID     int64  `json:"id" jsonschema:"ID of the item to update"`
	Status string `json:"status" jsonschema:"new status: open, active, blocked, watching, proposed, resolved, verified, superseded or archived"`
}

type linkToolInput struct {
	From      int64  `json:"from" jsonschema:"ID of the item the link starts from"`
	To        int64  `json:"to" jsonschema:"ID of the item the link points to"`
	Type      string `json:"type" jsonschema:"relates_to, blocks, blocked_by, caused_by, fixes, validates, implements, duplicates, supersedes or spawned_from"`
	CreatedBy string `json:"created_by,omitempty" jsonschema:"agent name (default memoryctl)"`
}

type refToolInput struct {
	Item      int64  `json:"item" jsonschema:"ID of the item the reference belongs to"`
	Kind      string `json:"kind" jsonschema:"file, symbol, commit, doc, test, log, issue or url"`
	Label     string `json:"label,omitempty" jsonschema:"short description of the reference"`
	Path      string `json:"path,omitempty" jsonschema:"path in the repository"`
	Symbol    string `json:"symbol,omitempty" jsonschema:"function, type or other symbol name"`
	Commit    string `json:"commit,omitempty" jsonschema:"commit SHA"`
	LineStart *int32 `json:"line_start,omitempty" jsonschema:"first line in path"`
	LineEnd   *int32 `json:"line_end,omitempty" jsonschema:"last line in path"`
	URL       string `json:"url,omitempty" jsonschema:"external URL"`
}

// Values allowed by the CHECK constraints in schema/schema.sql.
var (
	allowedLinkTypes = []string{"relates_to", "blocks", "blocked_by", "caused_by", "fixes", "validates", "implements", "duplicates", "supersedes", "spawned_from"}
	allowedRefKinds  = []string{"file", "symbol", "commit", "doc", "test", "log", "issue", "url"}
)

func checkAllowed(field, value string, allowed []string) error {
	if !slices.Contains(allowed, value) {
		return fmt.Errorf("%s %q is not one of %s", field, value, strings.Join(allowed, ", "))
	}
	return nil
}

func checkItemID(field string, id int64) error {
	if id <= 0 {
		return fmt.Errorf("%s must be a positive item ID", field)
	}
	return nil
}

func addUpdateTools(server *mcp.Server, store *projectmemory.Store, projectKey string) {
	closedWorld := false
	additive := false

	addTool(server, &mcp.Tool{
		Name: "set_status",
		Description: "Change an item's status. Use it to close a blocker as resolved once it is fixed, mark a task resolved " +
			"when done, or archive an item that no longer applies. To replace a decision, record a new one with supersedes instead.",
		// DestructiveHint keeps its default (true): it changes an existing item.
		Annotations: &mcp.ToolAnnotations{OpenWorldHint: &closedWorld},
	}, func(ctx context.Context, input setStatusToolInput) (any, error) {
		if err := checkItemID("id", input.ID); err != nil {
			return nil, err
		}
		if err := checkAllowed("status", input.Status, allowedStatuses); err != nil {
			return nil, err
		}
		return store.UpdateItemStatus(ctx, projectKey, input.ID, input.Status)
	})

	addTool(server, &mcp.Tool{
		Name: "link",
		Description: "Link two items, for example a task that fixes a blocker or a note on what caused a bug. " +
			"Read the link as: from <type> to.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &additive, OpenWorldHint: &closedWorld},
	}, func(ctx context.Context, input linkToolInput) (any, error) {
		if err := checkItemID("from", input.From); err != nil {
			return nil, err
		}
		if err := checkItemID("to", input.To); err != nil {
			return nil, err
		}
		if err := checkAllowed("type", input.Type, allowedLinkTypes); err != nil {
			return nil, err
		}
		return store.CreateLink(ctx, projectmemory.CreateLinkInput{
			ProjectKey: projectKey,
			FromItemID: input.From,
			ToItemID:   input.To,
			LinkType:   input.Type,
			CreatedBy:  input.CreatedBy,
		})
	})

	addTool(server, &mcp.Tool{
		Name: "ref",
		Description: "Attach a reference to an item: the file, symbol, commit, test, log, issue or URL it is about, " +
			"so a later session can find the code behind a decision or blocker.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &additive, OpenWorldHint: &closedWorld},
	}, func(ctx context.Context, input refToolInput) (any, error) {
		if err := checkItemID("item", input.Item); err != nil {
			return nil, err
		}
		if err := checkAllowed("kind", input.Kind, allowedRefKinds); err != nil {
			return nil, err
		}
		return store.CreateRef(ctx, projectmemory.CreateRefInput{
			ProjectKey:  projectKey,
			ItemID:      input.Item,
			RefKind:     input.Kind,
			Label:       input.Label,
			RepoPath:    input.Path,
			SymbolName:  input.Symbol,
			CommitSHA:   input.Commit,
			LineStart:   input.LineStart,
			LineEnd:     input.LineEnd,
			ExternalURL: input.URL,
		})
	})
}

// addTool registers a tool that returns, as text, the JSON the matching CLI
// command prints. An error from call becomes a tool error the agent can read.
func addTool[In any](server *mcp.Server, tool *mcp.Tool, call func(context.Context, In) (any, error)) {
	mcp.AddTool(server, tool, func(ctx context.Context, _ *mcp.CallToolRequest, input In) (*mcp.CallToolResult, any, error) {
		ctx, cancel := context.WithTimeout(ctx, commandTimeout)
		defer cancel()

		output, err := call(ctx, input)
		if err != nil {
			return nil, nil, err
		}
		encoded, err := json.Marshal(output)
		if err != nil {
			return nil, nil, fmt.Errorf("encode output: %w", err)
		}
		// No structured content: it had to be an object in earlier protocol
		// versions, and search returns an array.
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(encoded)}}}, nil, nil
	})
}
