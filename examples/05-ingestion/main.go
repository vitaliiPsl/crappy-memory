package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"

	"github.com/vitaliipsl/crappy-memory/index/bm25"
	"github.com/vitaliipsl/crappy-memory/ingestion"
	"github.com/vitaliipsl/crappy-memory/ingestion/ollama"
	"github.com/vitaliipsl/crappy-memory/memory"
	"github.com/vitaliipsl/crappy-memory/source"
	"github.com/vitaliipsl/crappy-memory/source/chunking/recursive"
	sourcesqlite "github.com/vitaliipsl/crappy-memory/source/storage/sqlite"
	sqlitestore "github.com/vitaliipsl/crappy-memory/storage/sqlite"
)

const (
	scope = "project:payments"

	readme = `# Payments service

Settlement callbacks from the payment provider can arrive more than once. Every callback is processed with an idempotency key derived from the provider's event ID, so a duplicate never settles twice.

Refunds are allowed within 90 days of the original charge. Older refunds go through the finance team.

Thanks for reading, and feel free to reach out with questions.
`

	currency = `
## Currency

Amounts are stored in minor units, such as cents, and never as floating-point numbers.
`
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	directory, err := os.MkdirTemp("", "memory-ingestion-example-*")
	if err != nil {
		return err
	}

	defer func() { _ = os.RemoveAll(directory) }()

	ctx := context.Background()

	db, err := sql.Open("sqlite", filepath.Join(directory, "context.db"))
	if err != nil {
		return err
	}

	defer func() { _ = db.Close() }()

	db.SetMaxOpenConns(1)

	entryStore, err := sqlitestore.New(db)
	if err != nil {
		return err
	}

	knowledge, err := bm25.New(memory.Items(ctx, entryStore))
	if err != nil {
		return err
	}

	memories := memory.New(entryStore,
		memory.WithIndexer(knowledge, onIndexError),
		memory.WithRetriever(knowledge),
	)

	model, err := ollama.New("gemma4")
	if err != nil {
		return err
	}

	ingestor, err := ingestion.New(memories, model)
	if err != nil {
		return err
	}

	sourceStore, err := sourcesqlite.New(db)
	if err != nil {
		return err
	}

	passages, err := bm25.New(source.Items(ctx, sourceStore))
	if err != nil {
		return err
	}

	chunker, err := recursive.New(recursive.WithSize(300))
	if err != nil {
		return err
	}

	sources := source.New(sourceStore, chunker,
		source.WithIndexer(passages, onIndexError),
		source.WithRetriever(passages),
		source.WithIngestor(ingestor, onIngestError),
	)

	document, err := sources.Create(ctx, scope, readme, source.WithMetadata("path", "payments/README.md"))
	if err != nil {
		return err
	}

	seen := make(map[string]bool)

	fmt.Println("Learned from the new document:")

	if err := printNew(ctx, memories, seen); err != nil {
		return err
	}

	if _, err := sources.Update(ctx, document.ID, document.Version, readme+currency); err != nil {
		return err
	}

	fmt.Println("Learned from the edit:")

	return printNew(ctx, memories, seen)
}

func printNew(ctx context.Context, memories *memory.Memory, seen map[string]bool) error {
	page, err := memories.List(ctx, memory.Filter{Scopes: []string{scope}})
	if err != nil {
		return err
	}

	for _, entry := range page.Entries {
		if seen[entry.ID] {
			continue
		}

		seen[entry.ID] = true
		fmt.Printf("  %s\n    evidence: %s\n", entry.Content, entry.Metadata[ingestion.EvidenceKey])
	}

	return nil
}

func onIndexError(_ context.Context, err error) {
	log.Printf("indexing: %v", err)
}

func onIngestError(_ context.Context, err error) {
	log.Printf("ingestion: %v", err)
}
