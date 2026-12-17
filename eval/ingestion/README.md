# Ingestion evaluation

Nine scenarios with 53 expected facts. Each scenario writes and deletes documents through `Sources` with the default ingestor, then checks what memory holds. The scenarios cover:

- edits that only make sense with the surrounding passages
- a second document that restates facts in other words
- conversation notes with greetings and filler
- edits that replace a fact, such as a changed command
- a deleted document, one of whose facts another document restates
- a rewording that keeps every fact
- an edit to a passage that an unchanged passage depends on
- an edit that shifts chunk boundaries without changing any fact

Run it with an installed Ollama generation model, and optionally give memory vector search:

```sh
go run ./eval/ingestion -model gemma4
go run ./eval/ingestion -model gemma4 -search vector -embedding-model qwen3-embedding:0.6b \
  -query-prefix $'Instruct: Retrieve a saved memory that states the same fact.\nQuery: '
```

Each scenario uses its own temporary SQLite database for documents and memory. Search defaults to BM25 without an embedding model and hybrid (BM25 and vectors merged with RRF) with one. Use `-search vector` to evaluate deduplication with vectors alone.

## Dataset and options

[testdata/ingestion.json](testdata/ingestion.json) contains scenarios, each with:

- `id` and `scope`.
- `steps`: documents written in order. The first step for a document creates it, later steps update it, and a step with `"delete": true` deletes it.
- `facts`: expected facts after the last step, each with `match` keyword groups and a `quote` found in every document that states the fact.
- `outdated`: facts that a later step replaced or removed, each with `match` keyword groups.

An entry states a fact when its text contains one alternative from every `match` group, ignoring case. For example, `[["refund"], ["within 90 days", "90-day"]]` matches "Refunds are allowed within 90 days" but not "Refunds older than 90 days need approval". Labels were written before any model run; the first run exposed a few labelling mistakes, which were fixed before recording the baseline. Keyword matching can miss an unusual paraphrase, so review the listed entries along with the numbers.

Use `-chunk-size` for the chunker (default 300, so documents split into several chunks and edits change only some of them), `-window-size` for the ingestor, `-scenario` to run one scenario, and `-dataset` for another file. Add `-json` to save a complete report with every remembered entry.

## Metrics

- **Recall**: expected facts that at least one entry states.
- **Precision**: entries that state an expected fact, out of all entries.
- **Duplicates**: entries beyond the first that state the same expected fact.
- **Evidence** measures matches with at least one complete evidence record. Its document must still contain every quote, and one quote must include the fact's expected phrase.
- **Outdated**: entries that still state a fact a later step replaced or removed.
- **Calls**: model calls for extraction and deduplication.

Tests cover matching, scoring, and scenario runs with a scripted model, and need no Ollama server.

## Baseline

Recorded with `gemma4`, chunks of up to 300 characters, and windows of up to 12,000 characters. Earlier runs predate both the removal of exact matching shortcuts and the requirement that every quote in a record remain present. Both vector and hybrid runs used `qwen3-embedding:0.6b` with the query prefix above. Only the vector-only run invalidated evidence before learning.

| Memory search | Recall | Precision | Duplicates | Evidence | Outdated | Calls |
|---------------|-------:|----------:|-----------:|---------:|---------:|------:|
| Vector only (Qwen) | 0.962 | 1.000 | 1 | 1.000 | 0 | 30 |
| BM25 | 0.962 | 1.000 | 1 | 1.000 | 0 | 31 |
| Earlier BM25 | 0.962 | 1.000 | 2 | 1.000 | 1 | 31 |
| Earlier BM25 + Qwen with RRF | 0.962 | 1.000 | 1 | 1.000 | 1 | 31 |

- Rewording and changes to chunk boundaries preserved all expected facts without duplicates.
- `incident` misses the outage duration and cause. The model keeps lasting changes, not events.
- In `context-edit`, only the 60-day period survived. Earlier runs retained the 90-day rule alongside it. A model can still omit a required sentence, leaving the stored quotes intact when the meaning changes.
- In `api`, two entries describe cursor pagination. One also explicitly prohibits page numbers.

Review the remembered entries before replacing the baseline. These synthetic scenarios are a development baseline, not a held-out benchmark.
