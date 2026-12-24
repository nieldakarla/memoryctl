package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	projectmemory "github.com/nunseik/memoryctl/internal/memory"
)

// version is set at release build time with -ldflags "-X main.version=...".
var version = "dev"

func versionString() string {
	if version != "dev" {
		return "memoryctl " + version
	}
	// go install records the module version.
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return "memoryctl " + info.Main.Version
	}
	return "memoryctl dev"
}

func main() {
	log.SetFlags(0)

	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}

	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()

	command := os.Args[1]
	args := os.Args[2:]

	var err error
	switch command {
	case "init":
		err = runInit(ctx, args)
	case "vector-init":
		err = runVectorInit(ctx, args)
	case "context":
		err = runContext(ctx, args)
	case "rename-project":
		err = runRenameProject(ctx, args)
	case "add":
		err = runAdd(ctx, args)
	case "checkpoint":
		err = runQuickAdd(ctx, args, quickAddDefaults{ItemType: "checkpoint", DefaultStatus: "active", DefaultTags: []string{"checkpoint"}, SetCheckpointNow: true})
	case "decision":
		err = runQuickAdd(ctx, args, quickAddDefaults{ItemType: "decision", DefaultStatus: "verified", DefaultTags: []string{"decision"}})
	case "blocker":
		err = runQuickAdd(ctx, args, quickAddDefaults{ItemType: "blocker", DefaultStatus: "blocked", DefaultTags: []string{"blocker"}})
	case "task":
		err = runQuickAdd(ctx, args, quickAddDefaults{ItemType: "task", DefaultStatus: "open", DefaultTags: []string{"task"}})
	case "note":
		err = runQuickAdd(ctx, args, quickAddDefaults{ItemType: "note", DefaultStatus: "active", DefaultTags: []string{"note"}})
	case "list":
		err = runList(ctx, args)
	case "chunk-items":
		err = runChunkItems(ctx, args)
	case "embed-sync":
		err = runEmbedSync(ctx, args)
	case "semantic-search":
		err = runSemanticSearch(ctx, args)
	case "search":
		err = runSearch(ctx, args)
	case "checkpoints":
		err = runCheckpoints(ctx, args)
	case "status":
		err = runStatus(ctx, args)
	case "link":
		err = runLink(ctx, args)
	case "ref":
		err = runRef(ctx, args)
	case "mcp":
		// Runs until the client disconnects, so it sets its own timeouts.
		err = runMCP(context.Background(), args)
	case "import-handoff":
		err = runImportHandoff(ctx, args)
	case "purge-imports":
		err = runPurgeImports(ctx, args)
	case "version", "--version":
		fmt.Println(versionString())
		return
	case "help", "-h", "--help":
		usage()
		return
	default:
		log.Printf("unknown command %q", command)
		usage()
		os.Exit(2)
	}

	if err != nil {
		log.Fatal(err)
	}

}

func usage() {
	fmt.Fprintf(os.Stderr, `memoryctl manages a project-memory store in PostgreSQL.

Usage:
  memoryctl init [--schema path]
  memoryctl vector-init [--vector-file path]
  memoryctl context --project key [--query text]
  memoryctl rename-project --from key --to key --yes
  memoryctl add --project key --type kind --title text [flags]
  memoryctl checkpoint --project key --title text [flags]
  memoryctl decision --project key --title text [flags]
  memoryctl blocker --project key --title text [flags]
  memoryctl task --project key --title text [flags]
  memoryctl note --project key --title text [flags]
  memoryctl list --project key [flags]
  memoryctl chunk-items --project key [flags]
  memoryctl embed-sync --project key [flags]
  memoryctl semantic-search --project key --query text [flags]
  memoryctl search --project key --query text [flags]
  memoryctl checkpoints --project key [--limit n]
  memoryctl status --project key --id n --status value
  memoryctl link --project key --from n --to n --type relation [flags]
  memoryctl ref --project key --item n --kind file|symbol|commit|doc|test|log|issue|url [flags]
  memoryctl mcp --project key
  memoryctl import-handoff --project key --file path/to/handoff.md [--rules rules.json] [flags]
  memoryctl purge-imports --project key [--source-kind handoff_import] --yes

Every command accepts --db url. "memoryctl version" prints the version.

Environment:
  MEMORY_DATABASE_URL          PostgreSQL URL, used when --db is not given (one of the two is required)
  MEMORY_EMBEDDING_COMMAND     command for --provider command (reads JSON on stdin, writes JSON on stdout)
  MEMORY_EMBEDDING_DIMENSIONS  optional: reject vectors of any other dimension

Examples:
  export MEMORY_DATABASE_URL=postgres://memory:memory@localhost:5433/memory
  memoryctl init
  memoryctl context --project acme-api --query "rate limiting"
  memoryctl checkpoint --project acme-api --title "Rate limiter: token bucket in place, load test blocked"
  memoryctl decision --project acme-api --title "Use a token bucket per API key" --body "Fixed windows let clients burst at window edges."
  memoryctl blocker --project acme-api --title "Staging Redis is shared with another team"
  memoryctl task --project acme-api --title "Add a 429 response test for the bulk endpoint"
  memoryctl add --project acme-api --type note --title "Load test numbers" --tags perf,redis --area rate-limiting
  memoryctl search --project acme-api --query "token bucket"
  memoryctl chunk-items --project acme-api
  memoryctl embed-sync --project acme-api --provider hash
  memoryctl semantic-search --project acme-api --query "burst traffic" --provider hash
  memoryctl status --project acme-api --id 12 --status resolved
  memoryctl import-handoff --project acme-api --file docs/HANDOFF.md --dry-run
  memoryctl purge-imports --project acme-api --yes
  memoryctl rename-project --from acme --to acme-api --yes
`)
}

// databaseURL is set by the --db flag that every command accepts. When empty,
// the store falls back to MEMORY_DATABASE_URL.
var databaseURL string

func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.StringVar(&databaseURL, "db", "", "PostgreSQL connection URL (overrides MEMORY_DATABASE_URL)")
	return fs
}

func openStore(ctx context.Context) (*projectmemory.Store, error) {
	return projectmemory.NewStore(ctx, projectmemory.Config{DatabaseURL: databaseURL})
}

func runInit(ctx context.Context, args []string) error {
	fs := newFlagSet("init")
	schemaPath := fs.String("schema", "", "path to schema file")
	if err := fs.Parse(args); err != nil {
		return err
	}

	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()

	if err := store.InitSchema(ctx, *schemaPath); err != nil {
		return err
	}

	fmt.Println("schema initialized")
	return nil
}

func runVectorInit(ctx context.Context, args []string) error {
	fs := newFlagSet("vector-init")
	vectorFile := fs.String("vector-file", "", "path to vector.sql")
	if err := fs.Parse(args); err != nil {
		return err
	}

	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()

	if err := store.InitVectorSchema(ctx, *vectorFile); err != nil {
		return err
	}

	fmt.Println("vector schema initialized")
	return nil
}

func runRenameProject(ctx context.Context, args []string) error {
	fs := newFlagSet("rename-project")
	fromProject := fs.String("from", "", "current project key")
	toProject := fs.String("to", "", "new project key")
	yes := fs.Bool("yes", false, "confirm project-key rename")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *fromProject == "" || *toProject == "" {
		return errors.New("rename-project requires --from and --to")
	}
	if *fromProject == *toProject {
		return errors.New("rename-project requires different --from and --to values")
	}
	if !*yes {
		return fmt.Errorf("rename-project would migrate records from %q to %q; rerun with --yes", *fromProject, *toProject)
	}

	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()

	result, err := store.RenameProjectKey(ctx, *fromProject, *toProject)
	if err != nil {
		return err
	}

	return printJSON(map[string]any{
		"from_project": *fromProject,
		"to_project":   *toProject,
		"updated":      result,
	})
}

func runAdd(ctx context.Context, args []string) error {
	fs := newFlagSet("add")
	projectKey := fs.String("project", "", "project key")
	itemType := fs.String("type", "", "item type")
	title := fs.String("title", "", "title")
	status := fs.String("status", "open", "status")
	slug := fs.String("slug", "", "slug")
	summary := fs.String("summary", "", "summary")
	body := fs.String("body", "", "body markdown")
	bodyFile := fs.String("body-file", "", "read body markdown from file")
	platform := fs.String("platform", "", "platform")
	area := fs.String("area", "", "area")
	priority := fs.Int("priority", 0, "priority")
	confidence := fs.String("confidence", "", "confidence")
	tags := fs.String("tags", "", "comma-separated tags")
	branch := fs.String("branch", "", "branch")
	headSHA := fs.String("head", "", "git head sha")
	sourceKind := fs.String("source-kind", "manual", "source kind")
	createdBy := fs.String("created-by", "memoryctl", "created by")
	assignedTo := fs.String("assigned-to", "", "assigned to")
	supersedes := fs.Int64("supersedes", 0, "supersedes item id")
	checkpointedAt := fs.String("checkpointed-at", "", "checkpoint time in RFC3339")
	metadata := fs.String("metadata", "{}", "metadata JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if *projectKey == "" || *itemType == "" || *title == "" {
		return errors.New("add requires --project, --type, and --title")
	}

	bodyValue, err := resolveBody(*body, *bodyFile)
	if err != nil {
		return err
	}
	metadataValue, err := parseJSON(*metadata)
	if err != nil {
		return fmt.Errorf("invalid --metadata: %w", err)
	}

	var priorityValue *int16
	if fs.Lookup("priority") != nil && *priority != 0 {
		value := int16(*priority)
		priorityValue = &value
	}

	if *supersedes < 0 {
		return errors.New("--supersedes must be a positive item id")
	}

	var supersedesValue *int64
	if *supersedes > 0 {
		value := *supersedes
		supersedesValue = &value
	}

	var checkpointedAtValue *time.Time
	if strings.TrimSpace(*checkpointedAt) != "" {
		parsed, err := time.Parse(time.RFC3339, *checkpointedAt)
		if err != nil {
			return fmt.Errorf("parse --checkpointed-at: %w", err)
		}
		checkpointedAtValue = &parsed
	}

	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()

	item, err := store.CreateItem(ctx, projectmemory.CreateItemInput{
		ProjectKey:       *projectKey,
		ItemType:         *itemType,
		Status:           *status,
		Title:            *title,
		Slug:             *slug,
		Summary:          *summary,
		BodyMD:           bodyValue,
		Platform:         *platform,
		Area:             *area,
		Priority:         priorityValue,
		Confidence:       *confidence,
		Tags:             parseCSV(*tags),
		Branch:           *branch,
		HeadSHA:          *headSHA,
		SourceKind:       *sourceKind,
		CreatedBy:        *createdBy,
		AssignedTo:       *assignedTo,
		SupersedesItemID: supersedesValue,
		CheckpointedAt:   checkpointedAtValue,
		Metadata:         metadataValue,
	})
	if err != nil {
		return err
	}

	return printJSON(item)
}

func runList(ctx context.Context, args []string) error {
	fs := newFlagSet("list")
	projectKey := fs.String("project", "", "project key")
	itemType := fs.String("type", "", "item type")
	status := fs.String("status", "", "status")
	platform := fs.String("platform", "", "platform")
	area := fs.String("area", "", "area")
	limit := fs.Int("limit", 20, "limit")
	offset := fs.Int("offset", 0, "offset")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *projectKey == "" {
		return errors.New("list requires --project")
	}

	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()

	items, err := store.ListItems(ctx, projectmemory.ListItemsFilter{
		ProjectKey: *projectKey,
		ItemType:   *itemType,
		Status:     *status,
		Platform:   *platform,
		Area:       *area,
		Limit:      *limit,
		Offset:     *offset,
	})
	if err != nil {
		return err
	}

	return printJSON(items)
}

func runSearch(ctx context.Context, args []string) error {
	fs := newFlagSet("search")
	projectKey := fs.String("project", "", "project key")
	query := fs.String("query", "", "query text")
	itemType := fs.String("type", "", "item type")
	status := fs.String("status", "", "status")
	limit := fs.Int("limit", 10, "limit")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *projectKey == "" || strings.TrimSpace(*query) == "" {
		return errors.New("search requires --project and --query")
	}

	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()

	items, err := store.SearchItems(ctx, projectmemory.SearchFilter{
		ProjectKey: *projectKey,
		Query:      *query,
		ItemType:   *itemType,
		Status:     *status,
		Limit:      *limit,
	})
	if err != nil {
		return err
	}

	return printJSON(items)
}

func runChunkItems(ctx context.Context, args []string) error {
	fs := newFlagSet("chunk-items")
	projectKey := fs.String("project", "", "project key")
	itemType := fs.String("type", "", "item type")
	status := fs.String("status", "", "status")
	platform := fs.String("platform", "", "platform")
	area := fs.String("area", "", "area")
	limit := fs.Int("limit", 200, "limit")
	offset := fs.Int("offset", 0, "offset")
	maxChars := fs.Int("max-chars", projectmemory.DefaultChunkMaxChars, "max chars per chunk")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *projectKey == "" {
		return errors.New("chunk-items requires --project")
	}

	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()

	items, err := store.ListItems(ctx, projectmemory.ListItemsFilter{
		ProjectKey: *projectKey,
		ItemType:   *itemType,
		Status:     *status,
		Platform:   *platform,
		Area:       *area,
		Limit:      *limit,
		Offset:     *offset,
	})
	if err != nil {
		return err
	}

	totalChunks := 0
	for _, item := range items {
		chunks := projectmemory.ChunkItem(item, *maxChars)
		if err := store.ReplaceChunksForItem(ctx, item.ProjectKey, item.ID, chunks); err != nil {
			return err
		}
		totalChunks += len(chunks)
	}

	return printJSON(map[string]any{
		"project_key":    *projectKey,
		"items_chunked":  len(items),
		"chunks_written": totalChunks,
		"max_chars":      *maxChars,
	})
}

func runEmbedSync(ctx context.Context, args []string) error {
	fs := newFlagSet("embed-sync")
	projectKey := fs.String("project", "", "project key")
	provider := fs.String("provider", "hash", "embedding provider: hash or command")
	command := fs.String("command", "", "embedding command for provider=command")
	model := fs.String("model", "", "embedding model label")
	limit := fs.Int("limit", 200, "limit")
	offset := fs.Int("offset", 0, "offset")
	missingOnly := fs.Bool("missing-only", true, "embed only chunks without embeddings")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *projectKey == "" {
		return errors.New("embed-sync requires --project")
	}

	embedder, err := projectmemory.NewEmbedder(*provider, *command, *model)
	if err != nil {
		return err
	}

	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()

	chunks, err := store.ListChunks(ctx, *projectKey, *missingOnly, "", *limit, *offset)
	if err != nil {
		return err
	}
	texts := make([]string, 0, len(chunks))
	for _, chunk := range chunks {
		texts = append(texts, chunk.ChunkText)
	}
	vectors, err := embedder.Embed(ctx, texts, projectmemory.EmbeddingPassage)
	if err != nil {
		return err
	}

	updated := 0
	for index, chunk := range chunks {
		metadataValue, err := parseJSON(fmt.Sprintf(`{"embedded_by":%q,"embedded_at":%q}`, embedder.Name(), time.Now().UTC().Format(time.RFC3339)))
		if err != nil {
			return err
		}
		if _, err := store.UpdateChunkEmbedding(ctx, *projectKey, chunk.ID, vectors[index], embedder.Name(), metadataValue); err != nil {
			return err
		}
		updated++
	}

	dimensions := embedder.Dimensions()
	if len(vectors) > 0 {
		dimensions = len(vectors[0]) // actual embedded dimension (command embedders infer it)
	}
	return printJSON(map[string]any{
		"project_key":     *projectKey,
		"provider":        *provider,
		"model":           embedder.Name(),
		"chunks_embedded": updated,
		"dimensions":      dimensions,
		"missing_only":    *missingOnly,
	})
}

func runSemanticSearch(ctx context.Context, args []string) error {
	fs := newFlagSet("semantic-search")
	projectKey := fs.String("project", "", "project key")
	query := fs.String("query", "", "query text")
	provider := fs.String("provider", "hash", "embedding provider: hash or command")
	command := fs.String("command", "", "embedding command for provider=command")
	model := fs.String("model", "", "embedding model label")
	itemType := fs.String("type", "", "item type filter")
	status := fs.String("status", "", "status filter")
	limit := fs.Int("limit", 10, "limit")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *projectKey == "" || strings.TrimSpace(*query) == "" {
		return errors.New("semantic-search requires --project and --query")
	}

	embedder, err := projectmemory.NewEmbedder(*provider, *command, *model)
	if err != nil {
		return err
	}
	vectors, err := embedder.Embed(ctx, []string{*query}, projectmemory.EmbeddingQuery)
	if err != nil {
		return err
	}

	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()

	hits, err := store.SemanticSearch(ctx, *projectKey, vectors[0], *limit, *itemType, *status)
	if err != nil {
		return err
	}
	for index := range hits {
		hits[index].Chunk.EmbeddingJSON = nil
	}
	return printJSON(map[string]any{
		"project_key": *projectKey,
		"query":       *query,
		"provider":    *provider,
		"model":       embedder.Name(),
		"hits":        hits,
	})
}

func runCheckpoints(ctx context.Context, args []string) error {
	fs := newFlagSet("checkpoints")
	projectKey := fs.String("project", "", "project key")
	limit := fs.Int("limit", 10, "limit")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *projectKey == "" {
		return errors.New("checkpoints requires --project")
	}

	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()

	items, err := store.ListLatestCheckpoints(ctx, *projectKey, *limit)
	if err != nil {
		return err
	}

	return printJSON(items)
}

func runStatus(ctx context.Context, args []string) error {
	fs := newFlagSet("status")
	projectKey := fs.String("project", "", "project key")
	id := fs.Int64("id", 0, "item id")
	status := fs.String("status", "", "new status")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *projectKey == "" || *id <= 0 || *status == "" {
		return errors.New("status requires --project, --id, and --status")
	}

	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()

	item, err := store.UpdateItemStatus(ctx, *projectKey, *id, *status)
	if err != nil {
		return err
	}

	return printJSON(item)
}

func runLink(ctx context.Context, args []string) error {
	fs := newFlagSet("link")
	projectKey := fs.String("project", "", "project key")
	fromID := fs.Int64("from", 0, "from item id")
	toID := fs.Int64("to", 0, "to item id")
	linkType := fs.String("type", "", "link type")
	createdBy := fs.String("created-by", "memoryctl", "created by")
	metadata := fs.String("metadata", "{}", "metadata JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *projectKey == "" || *fromID <= 0 || *toID <= 0 || *linkType == "" {
		return errors.New("link requires --project, --from, --to, and --type")
	}

	metadataValue, err := parseJSON(*metadata)
	if err != nil {
		return fmt.Errorf("invalid --metadata: %w", err)
	}

	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()

	link, err := store.CreateLink(ctx, projectmemory.CreateLinkInput{
		ProjectKey: *projectKey,
		FromItemID: *fromID,
		ToItemID:   *toID,
		LinkType:   *linkType,
		Metadata:   metadataValue,
		CreatedBy:  *createdBy,
	})
	if err != nil {
		return err
	}

	return printJSON(link)
}

func runRef(ctx context.Context, args []string) error {
	fs := newFlagSet("ref")
	projectKey := fs.String("project", "", "project key")
	itemID := fs.Int64("item", 0, "item id")
	refKind := fs.String("kind", "", "reference kind")
	label := fs.String("label", "", "label")
	repoPath := fs.String("path", "", "repo path")
	symbol := fs.String("symbol", "", "symbol name")
	commitSHA := fs.String("commit", "", "commit sha")
	lineStart := fs.String("line-start", "", "line start")
	lineEnd := fs.String("line-end", "", "line end")
	externalURL := fs.String("url", "", "external URL")
	metadata := fs.String("metadata", "{}", "metadata JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *projectKey == "" || *itemID <= 0 || *refKind == "" {
		return errors.New("ref requires --project, --item, and --kind")
	}

	metadataValue, err := parseJSON(*metadata)
	if err != nil {
		return fmt.Errorf("invalid --metadata: %w", err)
	}

	lineStartValue, err := parseOptionalInt32(*lineStart)
	if err != nil {
		return fmt.Errorf("invalid --line-start: %w", err)
	}
	lineEndValue, err := parseOptionalInt32(*lineEnd)
	if err != nil {
		return fmt.Errorf("invalid --line-end: %w", err)
	}

	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()

	ref, err := store.CreateRef(ctx, projectmemory.CreateRefInput{
		ProjectKey:  *projectKey,
		ItemID:      *itemID,
		RefKind:     *refKind,
		Label:       *label,
		RepoPath:    *repoPath,
		SymbolName:  *symbol,
		CommitSHA:   *commitSHA,
		LineStart:   lineStartValue,
		LineEnd:     lineEndValue,
		ExternalURL: *externalURL,
		Metadata:    metadataValue,
	})
	if err != nil {
		return err
	}

	return printJSON(ref)
}

type quickAddDefaults struct {
	ItemType         string
	DefaultStatus    string
	DefaultTags      []string
	SetCheckpointNow bool
}

func runQuickAdd(ctx context.Context, args []string, defaults quickAddDefaults) error {
	fs := newFlagSet(defaults.ItemType)
	projectKey := fs.String("project", "", "project key")
	title := fs.String("title", "", "title")
	status := fs.String("status", defaults.DefaultStatus, "status")
	summary := fs.String("summary", "", "summary")
	body := fs.String("body", "", "body markdown")
	bodyFile := fs.String("body-file", "", "read body markdown from file")
	platform := fs.String("platform", "", "platform")
	area := fs.String("area", "", "area")
	tags := fs.String("tags", "", "comma-separated tags")
	branch := fs.String("branch", "", "branch")
	headSHA := fs.String("head", "", "git head sha")
	createdBy := fs.String("created-by", "memoryctl", "created by")
	assignedTo := fs.String("assigned-to", "", "assigned to")
	metadata := fs.String("metadata", "{}", "metadata JSON")
	checkpointedAt := fs.String("checkpointed-at", "", "checkpoint time in RFC3339")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if *projectKey == "" || *title == "" {
		return fmt.Errorf("%s requires --project and --title", defaults.ItemType)
	}

	bodyValue, err := resolveBody(*body, *bodyFile)
	if err != nil {
		return err
	}
	metadataValue, err := parseJSON(*metadata)
	if err != nil {
		return fmt.Errorf("invalid --metadata: %w", err)
	}

	var checkpointedAtValue *time.Time
	if strings.TrimSpace(*checkpointedAt) != "" {
		parsed, err := time.Parse(time.RFC3339, *checkpointedAt)
		if err != nil {
			return fmt.Errorf("parse --checkpointed-at: %w", err)
		}
		checkpointedAtValue = &parsed
	} else if defaults.SetCheckpointNow {
		now := time.Now().UTC()
		checkpointedAtValue = &now
	}

	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()

	item, err := store.CreateItem(ctx, projectmemory.CreateItemInput{
		ProjectKey:     *projectKey,
		ItemType:       defaults.ItemType,
		Status:         *status,
		Title:          *title,
		Summary:        *summary,
		BodyMD:         bodyValue,
		Platform:       *platform,
		Area:           *area,
		Tags:           mergeCSVTags(defaults.DefaultTags, *tags),
		Branch:         *branch,
		HeadSHA:        *headSHA,
		SourceKind:     "manual",
		CreatedBy:      *createdBy,
		AssignedTo:     *assignedTo,
		CheckpointedAt: checkpointedAtValue,
		Metadata:       metadataValue,
	})
	if err != nil {
		return err
	}

	return printJSON(item)
}

func runPurgeImports(ctx context.Context, args []string) error {
	fs := newFlagSet("purge-imports")
	projectKey := fs.String("project", "", "project key")
	sourceKind := fs.String("source-kind", "handoff_import", "source kind to purge")
	yes := fs.Bool("yes", false, "confirm destructive purge")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *projectKey == "" {
		return errors.New("purge-imports requires --project")
	}

	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()

	count, err := store.CountItemsBySourceKind(ctx, *projectKey, *sourceKind)
	if err != nil {
		return err
	}
	if !*yes {
		return fmt.Errorf("purge-imports would delete %d items for project=%q source-kind=%q; rerun with --yes", count, *projectKey, *sourceKind)
	}

	deleted, err := store.PurgeItemsBySourceKind(ctx, *projectKey, *sourceKind)
	if err != nil {
		return err
	}

	return printJSON(map[string]any{
		"project_key": *projectKey,
		"source_kind": *sourceKind,
		"deleted":     deleted,
	})
}

func resolveBody(body string, bodyFile string) (string, error) {
	if strings.TrimSpace(bodyFile) == "" {
		return body, nil
	}
	content, err := os.ReadFile(bodyFile)
	if err != nil {
		return "", fmt.Errorf("read --body-file: %w", err)
	}
	return string(content), nil
}

func parseCSV(input string) []string {
	if strings.TrimSpace(input) == "" {
		return nil
	}
	parts := strings.Split(input, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		out = append(out, part)
	}
	return out
}

func mergeCSVTags(defaults []string, extra string) []string {
	merged := append([]string{}, defaults...)
	merged = append(merged, parseCSV(extra)...)
	return merged
}

func parseJSON(input string) (json.RawMessage, error) {
	input = strings.TrimSpace(input)
	if input == "" {
		input = "{}"
	}
	var tmp any
	if err := json.Unmarshal([]byte(input), &tmp); err != nil {
		return nil, err
	}
	return json.RawMessage(input), nil
}

func parseOptionalInt32(input string) (*int32, error) {
	input = strings.TrimSpace(input)
	if input == "" {
		return nil, nil
	}
	value, err := strconv.ParseInt(input, 10, 32)
	if err != nil {
		return nil, err
	}
	result := int32(value)
	return &result, nil
}

func printJSON(value any) error {
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return fmt.Errorf("encode output: %w", err)
	}
	fmt.Println(string(encoded))
	return nil
}
