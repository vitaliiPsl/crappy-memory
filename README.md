# Crappy Memory

<div align="center">

  [![Go](https://img.shields.io/badge/Go-1.26.2-00ADD8?style=flat&logo=go&logoColor=white)](https://golang.org)
  [![GoDoc](https://pkg.go.dev/badge/github.com/vitaliipsl/crappy-memory.svg)](https://pkg.go.dev/github.com/vitaliipsl/crappy-memory)
  [![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
</div>

A small long-term memory library for AI agents in Go. Durable entries, pluggable storage, keyword and vector indexes, and hybrid search.

## Motivation

Agents forget everything when a session ends. This library gives them durable memory without tying it to a particular model, agent framework, or database.

## Contents

- [Install](#install)
- [Quick start](#quick-start)
- [Memory](#memory)
- [Storage](#storage)
- [Search](#search)
- [Vector search](#vector-search)
- [Sources](#sources)
- [Ingestion](#ingestion)
- [Consistency](#consistency)
- [Extending](#extending)
- [Examples](#examples)
- [Validation](#validation)
- [License](#license)

## Install

```sh
go get github.com/vitaliipsl/crappy-memory
```

Requires Go 1.26.2.

API documentation: https://pkg.go.dev/github.com/vitaliipsl/crappy-memory

## Quick start

```go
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
    memory.WithIndexer(index, func(_ context.Context, err error) {
        log.Printf("memory indexing: %v", err)
    }),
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
    fmt.Printf("%.2f %s\n", result.Score, result.Entry.Content)
}
```

The index is passed twice: `WithIndexer` keeps it in sync with writes, and `WithRetriever` lets search use it.

## Memory

An entry is one piece of knowledge: content in a scope, with an optional source and JSON metadata, timestamps, and a version. IDs are UUIDv7, so ID order is creation order. Scopes are flat namespaces such as `personal` or `project:website`; they don't nest, and access control belongs to the application.

```go
created, err := memories.Create(ctx, "personal", "Prefers tabs.",
    memory.WithSource("session:42"),
    memory.WithMetadata("category", "preference"),
)

updated, err := memories.Update(ctx, created.ID, created.Version, "Prefers spaces.")

err = memories.Delete(ctx, updated.ID, updated.Version)
```

Updates and deletes take the current version and return `ErrConflict` when it is stale or `ErrNotFound` when the entry is gone. `Get` reads one entry. `List` pages through entries in ID order, filtered by scopes or IDs; pass `page.NextID` as `AfterID` for the next page.

Use `memories.Metadata(entry)` or `sources.Metadata(document)` to edit a snapshot. It supports `Get`, `Create`, `Update`, `Put` (create or replace), and `Delete`. Writes persist immediately and update the snapshot. The original Go value, content version, timestamps, chunks, and indexes stay unchanged. On `ErrConflict`, reload the entry or document and open a fresh snapshot.

## Storage

| Store  | Package          | Persistence                                       |
|--------|------------------|---------------------------------------------------|
| JSON   | `storage/json`   | One JSON file, replaced atomically on every write |
| SQLite | `storage/sqlite` | An `entries` table in a caller-owned `*sql.DB`    |

The store is the source of truth, and indexes are rebuilt from it. The SQLite store borrows its database, so you choose the driver and configure and close it:

```go
db, err := sql.Open("sqlite", "file:memory.db?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
store, err := sqlitestore.New(db)
```

## Search

```go
results, err := memories.Search(ctx, "preferred test style",
    retrieval.WithScopes("personal", "project:website"),
    retrieval.WithLimit(5),
)
```

Search asks the retriever for candidates, loads them from the store in one read, and drops deleted, outdated, or filtered-out entries. Results always carry the stored entry, so a stale index can hide an entry but never return old content.

`index/bm25` is an in-memory keyword index that `bm25.New` builds from `memory.Items`. It matches lowercase words without stemming, so `convention` doesn't match `conventions`.

A `retrieval.Pipeline` combines several retrievers into one with a merger. `retrieval.NewRRF()` provides reciprocal rank fusion. Scores come from the retriever, or from the merger when there are several, so compare them only within one setup.

## Vector search

`index/vector` embeds entries with an `Embedder`, keeps the vectors in a vector `Store`, and works as both indexer and retriever. Hybrid search with Ollama and SQLite:

```go
embedder, err := ollama.New("nomic-embed-text",
    ollama.WithQueryPrefix("search_query: "),
    ollama.WithDocumentPrefix("search_document: "),
)
vectors, err := vectorsqlite.New(db)
semantic, err := vector.New(ctx, memory.Items(ctx, store), vectors, embedder)
rrf, err := retrieval.NewRRF()

search, err := retrieval.NewPipeline(
    retrieval.WithRetrievers(keywords, semantic),
    retrieval.WithMerger(rrf),
)

memories := memory.New(store,
    memory.WithIndexer(keywords, onIndexError),
    memory.WithIndexer(semantic, onIndexError),
    memory.WithRetriever(search),
)
```

Vectors live in memory (`index/vector/storage/inmemory`) or in a SQLite table (`index/vector/storage/sqlite`) that can share the entry store's database; `WithTable` gives each index its own table. Both search exactly, using cosine similarity by default.

`vector.New` reconciles before returning. It drops vectors of items it wasn't given, embeds items that are new, changed, or from another embedding space, and fails if any embedding fails. The Ollama space comes from the model name and prefixes, so changing them re-embeds everything. Truncation is off, so text longer than the model's context fails to embed.

## Sources

Sources store documents and their chunks in one transaction. Content updates reindex only changed passages.

```go
store, err := sourcesqlite.New(db)
keywords, err := bm25.New(source.Items(ctx, store))
chunker, err := recursive.New()

sources := source.New(store, chunker,
    source.WithIndexer(keywords, onIndexError),
    source.WithRetriever(keywords),
)

document, err := sources.Create(ctx, "project:website", content, source.WithMetadata("path", "docs/setup.md"))

document, err = sources.Update(ctx, document.ID, document.Version, edited)

results, err := sources.Search(ctx, "how do I install it", retrieval.WithScopes("project:website"))
// results[0].Chunk.Location: "lines 1-5"
```

Updates and deletes take the current version, as entries do. A chunk's ID comes from its document and text, so an unchanged passage keeps its ID and index entries when the text around it changes, and a stale index can't return an edited passage. The recursive chunker works on any text: it splits at paragraph breaks, then lines, sentences, and words, and packs the pieces up to 2,000 characters. Text that only grows at the end, such as a conversation, keeps its earlier passages. Each update re-chunks with the current chunker.

The SQLite store keeps `documents` and `chunks` tables and can share a database with entries; give chunk vectors their own table with `WithTable`.

## Ingestion

An ingestor turns source passages into memory entries. Leave the `ingested_version` metadata key to `Sources`. It uses that value to process only added passages after a successful run and the full document after a missed one.

```go
model, err := ollama.New("gemma4")
ingestor, err := ingestion.New(memories, model)

sources := source.New(store, chunker,
    source.WithIndexer(passages, onIndexError),
    source.WithRetriever(passages),
    source.WithIngestor(ingestor, onIngestError),
)

err = sources.Reconcile(ctx)
```

The ingestor groups added passages into windows of up to 12,000 characters, including neighboring passages for context. The model returns each fact with the quotes needed to support it. Every quote must match a passage, ignoring case, spacing, and backticks. At least one must come from an added passage. The ingestor searches memory for each fact and asks the model to judge potential duplicates in one call per window.

Each record in an entry's `evidence` metadata holds one document ID and a set of quotes that together support the fact. A fact can have several independent records, even from one document. After learning, the ingestor removes any record that lost a required quote. Deleting a document removes all its records. A derived entry is deleted when it loses its last record. Entries saved without evidence stay untouched.

Create and update persist first and report ingestion failures through the handler. `Reconcile` pauses writes, retries unfinished documents (including those saved without an ingestor), and returns errors directly. Retries can repeat model calls. Memory needs a retriever for deduplication.

With ingestion enabled, `Delete` clears the ingestion marker and removes evidence before deleting the document. If cleanup or deletion fails, `Delete` returns an error. Retry the deletion or reconcile to rebuild the surviving document's knowledge.

## Consistency

- `Memory` and `Sources` write to the store first, then update every index. Index failures go to the indexer's handler and never fail the write; a missed update heals on the entry's next write or the next rebuild.
- Build indexes before constructing `Memory` or `Sources`, while nothing writes to the store.
- Indexes ignore updates older than the version they hold, so concurrent writes to one entry can't leave an old version indexed.
- Use one `Sources` per store. Writes to the same document run in order. Different documents can be processed concurrently. Source error handlers run after locks are released and can call `Reconcile`.
- Databases, embedders, and HTTP clients you pass in stay yours to configure and close.

## Extending

Everything is an interface. If something doesn't fit, replace it.

- **Store** — `memory.Store`
- **Source store** — `source.Store`
- **Chunker** — `source.Chunker`
- **Ingestor** — `source.Ingestor`
- **Model** — `ingestion.Model`
- **Indexer** — `retrieval.Indexer`
- **Retriever** — `retrieval.Retriever`, returning candidate IDs with their indexed version, or 0 if unknown
- **Merger** — `retrieval.Merger`
- **Embedder** — `vector.Embedder`
- **Vector store** — `vector.Store`
- **Similarity** — `vector.Similarity`

## Examples

| Example | Demonstrates |
|---------|--------------|
| [Basic memory](examples/01-basic) | Entry lifecycle, source and metadata, scoped listing, and BM25 recall |
| [SQLite](examples/02-sqlite) | Caller-owned database, persistence across reopening, scoped reads, and deletion |
| [Hybrid search](examples/03-hybrid) | Ollama embeddings, keyword and vector indexes, and RRF merging |
| [Sources](examples/04-sources) | Documents in SQLite, passage search with locations, updates, and deletion |
| [Ingestion](examples/05-ingestion) | Facts learned from a document and from its edit, with their evidence |

Examples use temporary storage. Hybrid search requires local Ollama with `qwen3-embedding:0.6b` installed, and ingestion requires `gemma4`.

```sh
go run ./examples/01-basic
go run ./examples/02-sqlite
go run ./examples/03-hybrid
go run ./examples/04-sources
go run ./examples/05-ingestion
```

## Validation

Consumer validation checks persistence, version conflicts, recall, and deletion with JSON and SQLite. The evaluations measure memory search over 100 entries and 40 queries, source search over 14 documents and 40 queries, and ingestion over nine document scenarios.

```sh
go run ./eval/consumer
go run ./eval/memory
go run ./eval/sources
go run ./eval/ingestion -model gemma4
go test -race ./...
golangci-lint run
```

See the [memory](eval/memory/README.md), [sources](eval/sources/README.md), and [ingestion](eval/ingestion/README.md) evaluation notes for model configuration, metrics, and recorded results.

## License

MIT — see [LICENSE](LICENSE).
