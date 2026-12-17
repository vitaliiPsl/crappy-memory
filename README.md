# Crappy Memory

[![Go](https://img.shields.io/badge/Go-1.26.2-00ADD8?style=flat&logo=go&logoColor=white)](https://golang.org)
[![GoDoc](https://pkg.go.dev/badge/github.com/vitaliipsl/crappy-memory.svg)](https://pkg.go.dev/github.com/vitaliipsl/crappy-memory)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

A small long-term memory library for AI agents in Go. Durable entries, searchable documents, and optional knowledge extraction.

Agents forget everything when a session ends. This library gives them durable memory without tying it to a particular model, agent framework, or database.

## Features

- **Memory** — Store versioned facts and preferences in scopes such as `personal` or `project:payments`.
- **Sources** — Search documents by passage and trace each result back to its location.
- **Ingestion** — Extract facts, identify duplicates, and remove knowledge that has lost its supporting quotes.
- **Retrieval** — Use BM25, vector similarity, or a combination of both for entries and passages.

## Installation

Install the memory package in a Go module using Go 1.26.2 or later.

```sh
go get github.com/vitaliipsl/crappy-memory/memory
```

## Quick start

Save this as `main.go`. It uses a local `memory.json` file and an in-memory BM25 index. No model or external service is required.

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/vitaliipsl/crappy-memory/index/bm25"
	"github.com/vitaliipsl/crappy-memory/memory"
	"github.com/vitaliipsl/crappy-memory/retrieval"
	jsonstore "github.com/vitaliipsl/crappy-memory/storage/json"
)

func main() {
	ctx := context.Background()

	store, err := jsonstore.New("memory.json")
	if err != nil {
		log.Fatal(err)
	}

	index, err := bm25.New(memory.Items(ctx, store))
	if err != nil {
		log.Fatal(err)
	}

	memories := memory.New(store,
		memory.WithIndexer(index, onIndexError),
		memory.WithRetriever(index),
	)

	_, err = memories.Create(ctx, "personal", "Prefers table-driven tests in Go.")
	if err != nil {
		log.Fatal(err)
	}

	results, err := memories.Search(ctx, "go tests", retrieval.WithScopes("personal"))
	if err != nil {
		log.Fatal(err)
	}

	for _, result := range results {
		fmt.Println(result.Entry.Content)
	}
}

func onIndexError(_ context.Context, err error) {
	log.Printf("indexing failed: %v", err)
}
```

```sh
go run main.go
# Prefers table-driven tests in Go.
```

Each run builds the index from the saved entries. `WithIndexer` keeps it up to date on writes. `WithRetriever` uses it for searches.

## Core concepts

```mermaid
flowchart LR
    Agent -->|Save and recall facts| Memory
    Agent -->|Store and search documents| Sources
    Sources -.->|Changed passages| Ingestion
    Ingestion -->|Facts and evidence| Memory
```

### Memory

A memory entry holds one piece of knowledge, an optional source reference, and JSON metadata. Use `Get` to read an entry by ID or `List` to browse a scope. Pass the current version to `Update` and `Delete`. A stale version returns `ErrConflict`.

Scopes are flat namespaces. An agent can search personal preferences and project conventions together with `retrieval.WithScopes("personal", "project:payments")`. Your application decides which scopes the agent can access.

### Sources

When you save a document, `Sources` splits the text into passages called chunks. SQLite stores the document and its chunks in one transaction. Edits only reindex changed passages.

Use `sources.Search` when the agent needs the original wording. Each result includes the passage text, document ID, and location. The [sources example](examples/04-sources) shows how to search a README before and after an edit.

### Ingestion

Ingestion is optional. Create an ingestor with `ingestion.New(memories, model)` and pass `source.WithIngestor(ingestor, onIngestError)` to `source.New`. The model extracts facts. Configure a retriever on `Memory` to find possible duplicates. See the [complete setup with SQLite and Ollama](examples/05-ingestion).

Suppose your refund policy changes from 90 days to 60. Once ingestion is enabled, edit the policy document and search memory for the current rule.

```go
func updateRefundPolicy(ctx context.Context, sources *source.Sources, memories *memory.Memory) ([]memory.SearchResult, error) {
	const scope = "project:payments"

	document, err := sources.Create(ctx, scope, "Refunds are allowed within 90 days.")
	if err != nil {
		return nil, err
	}

	_, err = sources.Update(ctx, document.ID, document.Version, "Refunds are allowed within 60 days.")
	if err != nil {
		return nil, err
	}

	return memories.Search(ctx, "refunds", retrieval.WithScopes(scope))
}
```

1. The ingestor **invalidates evidence** when a required quote disappears. If the 90-day rule loses its last support, the ingestor deletes that entry before extraction.
2. The model **extracts facts** from new or changed passages with neighboring context. The ingestor checks every returned quote against the text.
3. To **avoid duplicates**, the model compares each new fact with similar memories in the same scope. The ingestor adds evidence to an existing entry or creates a new one.

Each `evidence` record groups the quotes that together support a fact. If a second document still supports the 90-day rule, the entry survives. Entries saved without evidence stay untouched. Quote matching checks that the words are present, but a model can still misinterpret them.

## Retrieval

| Strategy | Useful for | Setup |
|---|---|---|
| BM25 | Commands, identifiers, and exact terms | In-memory keyword index |
| Vector | Questions phrased differently from the stored text | Embedding model and vector store |
| Hybrid | Combining keyword and semantic matches | Both indexes and reciprocal rank fusion (RRF) |

Use `memory.Items(ctx, store)` to index entries or `source.Items(ctx, store)` to index passages. The [hybrid example](examples/03-hybrid) combines BM25 and Ollama embeddings using `retrieval.NewPipeline`. All three strategies use the same search API.

Search resolves ranked candidates against the store and skips deleted or outdated entries. A missed index update can hide a result until you rebuild the index.

## Storage

| Resource | Built-in stores |
|---|---|
| Memory entries | [JSON file](storage/json) or [SQLite](storage/sqlite) |
| Documents and chunks | [SQLite](source/storage/sqlite) |
| Vectors | [In memory](index/vector/storage/inmemory) or [SQLite](index/vector/storage/sqlite) |

The JSON store replaces the whole file on each write. SQLite stores can share a caller-owned `*sql.DB`. Use `WithTable` to give entries and passages separate vector tables. Your application configures and closes the database.

## Consistency and recovery

- Use one `Memory` or `Sources` instance per store. Content writes to the same ID run serially through indexing. Build indexes while writes are paused.
- Edit metadata through `memories.Metadata(entry)` or `sources.Metadata(document)`. Changes persist without changing the content version or reindexing. On `ErrConflict`, reload the resource and open a fresh snapshot.
- The store commits before indexing. Use the `WithIndexer` error handler to detect failures. Rebuild BM25 or reopen the vector index to repair missed updates.
- Share one ingestor. It processes one document at a time per scope, including model calls. Different scopes can run concurrently.
- Source creation and updates can succeed even if ingestion fails. The `WithIngestor` callback receives ingestion errors. Call `sources.Reconcile(ctx)` to pause source writes and retry unfinished documents in full.
- With ingestion enabled, `Sources.Delete` removes evidence before deleting the document. If either step fails, retry deletion or reconcile the surviving document.

## Examples

Run these from the repository root. Each example uses temporary storage.

| Command | Demonstrates |
|---|---|
| [`go run ./examples/01-basic`](examples/01-basic) | Memory CRUD, metadata, and scoped recall |
| [`go run ./examples/02-sqlite`](examples/02-sqlite) | Persistence across database reopens |
| [`go run ./examples/03-hybrid`](examples/03-hybrid) | Hybrid search with Ollama and `qwen3-embedding:0.6b` |
| [`go run ./examples/04-sources`](examples/04-sources) | Passage search and document edits |
| [`go run ./examples/05-ingestion`](examples/05-ingestion) | Learning from edits with Ollama and `gemma4` |

## Evaluations

See the datasets, commands, and recorded results for [memory retrieval](eval/memory/README.md), [source retrieval](eval/sources/README.md), and [ingestion](eval/ingestion/README.md).

Run `go run ./eval/consumer` to check JSON and SQLite behavior, or `make ci` for vet, lint, and race-enabled tests.

## License

[MIT](LICENSE)
