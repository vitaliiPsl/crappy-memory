# Memory evaluation

A synthetic corpus of 100 entries and 40 queries covering exact identifiers, paraphrases, multiple relevant entries, historical instructions, and competing memories across scopes.

Run BM25, or compare it with vector and hybrid search using an installed Ollama model:

```sh
go run ./eval/memory
go run ./eval/memory -model qwen3-embedding:0.6b \
  -query-prefix $'Instruct: Retrieve a saved memory that answers the question.\nQuery: '
```

Evaluation uses temporary JSON storage, an in-memory vector store, and default pipeline settings: 100 candidates per retriever and RRF rank constant 60.

## Dataset and options

[testdata/retrieval.json](testdata/retrieval.json) contains:

- `entries`: unique `id`, `scope`, and `content` values.
- `queries`: unique `id`, query `text`, optional exact `scopes`, and `relevant` entry IDs.

An entry is relevant when it directly answers the question or a material part of it. Labels were authored before the model comparison and are not sent to the embedder.

Use `-dataset` for another corpus and `-k` for the result limit (default 3). Configure the embedder with `-ollama-url`, `-query-prefix`, and `-document-prefix`. Add `-json` to save a complete report with the dataset fingerprint and per-query results.

## Metrics

Quality metrics are averaged across queries:

- **Recall@k**: relevant entries found divided by all labeled relevant entries.
- **Precision@k**: relevant entries found divided by k, even when fewer results are returned.
- **MRR@k**: reciprocal rank of the first relevant result, or zero when none appears within k.

Tests compare BM25 rankings and quality metrics for each query with the saved baseline. Model tests use deterministic embeddings and need no Ollama server.

## Baseline

Recorded at k=3 with `qwen3-embedding:0.6b` and the query prefix above. Full report: [testdata/baseline.json](testdata/baseline.json).

| Retrieval | Recall@3 | Precision@3 | MRR@3 |
|-----------|---------:|------------:|------:|
| BM25 | 0.796 | 0.333 | 0.779 |
| Qwen vector | 0.942 | 0.392 | 0.879 |
| BM25 + Qwen with RRF | 0.867 | 0.367 | 0.850 |

Vector search leads. Hybrid beats BM25 but loses some matches only vector search finds. Precision@3 can't exceed 0.417 because most queries have one relevant entry.

Review per-query changes before replacing the baseline. These synthetic fixtures are a development baseline, not a held-out benchmark.
