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
go run ./eval/ingestion -model gemma4 -embedding-model qwen3-embedding:0.6b \
  -query-prefix $'Instruct: Retrieve a saved memory that states the same fact.\nQuery: '
```

Each scenario uses its own temporary SQLite database for documents and memory. Memory search is BM25, or BM25 and vectors merged with RRF when an embedding model is given. Deduplication depends on that search: BM25 can miss a restated fact that shares few words with the original.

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
- **Evidence**: matches with a quote that a current document still contains and that contains the fact's quote. Quotes from a deleted document, or ones an edit removed, do not count.
- **Outdated**: entries that still state a fact a later step replaced or removed.
- **Calls**: model calls for extraction and deduplication.

Tests cover matching, scoring, and scenario runs with a scripted model, and need no Ollama server.

## Baseline

Recorded with `gemma4`, chunks of up to 300 characters, and windows of up to 12,000 characters. The second row adds `qwen3-embedding:0.6b` with the query prefix above.

This baseline predates removal of exact matching shortcuts. Current runs may make additional model calls to judge duplicates.

| Memory search | Recall | Precision | Duplicates | Evidence | Outdated | Calls |
|---------------|-------:|----------:|-----------:|---------:|---------:|------:|
| BM25 | 0.962 | 1.000 | 2 | 1.000 | 1 | 31 |
| BM25 + Qwen with RRF | 0.962 | 1.000 | 1 | 1.000 | 1 | 31 |

- Edits and deletes drop the quotes they remove, and entries left without quotes are deleted, so replaced, removed, and deleted facts leave memory. A reworded fact keeps its entry and moves to the new quote.
- `incident` misses the outage duration and cause. The model keeps lasting changes, not events.
- Quotes survive edits that move chunk boundaries, so every match quotes a current document.
- In `context-edit`, the model writes "90-day" into the period-start fact from the sentence before but quotes only the period sentence, which the edit keeps. That entry is the one outdated entry and one of the duplicates, next to its 60-day version. The model writes the CFO rule as "outside the standard period", so the edit leaves it true.
- The duplicates restate a fact with an added detail or a new number, which the judge keeps as new. Vector search finds the restated cursor rule in `api`, so the judge drops it.

Review the remembered entries before replacing the baseline. These synthetic scenarios are a development baseline, not a held-out benchmark.
