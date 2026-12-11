# Source evaluation

A synthetic corpus of 14 documents and 40 queries. The documents cover project setup, deployment, architecture, incidents, API conventions, a website, a team handbook, and personal notes, in four scopes. The queries cover exact identifiers, paraphrases, passages spread across two documents, and competing documents in the same scope.

Run BM25, or compare it with vector and hybrid search using an installed Ollama model:

```sh
go run ./eval/sources
go run ./eval/sources -model qwen3-embedding:0.6b \
  -query-prefix $'Instruct: Retrieve a document passage that answers the question.\nQuery: '
```

Documents are stored through `Sources` in temporary SQLite storage and split by the recursive chunker. Vectors use an in-memory store. Pipeline settings are the defaults: 100 candidates per retriever and RRF rank constant 60.

## Dataset and options

[testdata/sources.json](testdata/sources.json) contains:

- `documents`: unique `id`, `scope`, and `content` values.
- `queries`: unique `id`, query `text`, optional exact `scopes`, and `relevant` passages, each a `document` ID and a `quote` from that document.

A retrieved chunk is relevant when it belongs to the quoted document and contains the quote. Labels don't depend on chunk IDs, so the same dataset works with any chunker. A chunker that splits a quote across two chunks loses that query's recall, which is how the evaluation measures chunking and search together.

Use `-chunk-size` for the chunker (default 200; the documents are short, so larger chunks would turn most of them into a single chunk), `-dataset` for another corpus, and `-k` for the result limit (default 3). Configure the embedder with `-ollama-url`, `-query-prefix`, and `-document-prefix`. Add `-json` to save a complete report.

## Metrics

Quality metrics are averaged across queries:

- **Recall@k**: quoted passages found divided by all quoted passages.
- **Precision@k**: relevant chunks divided by k, even when fewer results are returned.
- **MRR@k**: reciprocal rank of the first relevant chunk, or zero when none appears within k.

Tests compare BM25 rankings and quality metrics for each query with the saved baseline. Model tests use deterministic embeddings and need no Ollama server.

## Baseline

Recorded at k=3 and chunks of up to 200 characters, with `qwen3-embedding:0.6b` and the query prefix above. Full report: [testdata/baseline.json](testdata/baseline.json).

| Retrieval | Recall@3 | Precision@3 | MRR@3 |
|-----------|---------:|------------:|------:|
| BM25 | 0.912 | 0.317 | 0.900 |
| Qwen vector | 0.950 | 0.333 | 0.938 |
| BM25 + Qwen with RRF | 0.950 | 0.333 | 0.938 |

All modes miss `bootstrap` and `outage-cause`, because the chunker keeps a heading with the paragraph before it instead of the one it introduces. BM25 also misses `allergy` ("allergies" vs "allergic") and half of `writing-style`. Precision@3 can't exceed 0.350.

Hybrid MRR moves between 0.938 and 0.950 across runs. RRF orders tied scores by chunk ID, and chunk IDs change with each run's document IDs.

Review per-query changes before replacing the baseline. These synthetic fixtures are a development baseline, not a held-out benchmark.
