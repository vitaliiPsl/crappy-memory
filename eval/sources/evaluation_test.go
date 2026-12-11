package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"slices"
	"testing"

	"github.com/vitaliipsl/crappy-memory/source"
)

func TestScore(t *testing.T) {
	t.Parallel()

	install := passage{Document: "setup", Quote: "make install"}
	port := passage{Document: "setup", Quote: "port 8080"}

	for _, test := range []struct {
		name       string
		relevant   []passage
		retrieved  []source.Chunk
		limit      int
		recall     float64
		precision  float64
		reciprocal float64
	}{
		{name: "no matches", relevant: []passage{install}, retrieved: []source.Chunk{{DocumentID: "setup", Content: "run tests"}}, limit: 3},
		{name: "empty results", relevant: []passage{install}, limit: 3},
		{name: "quote in another document", relevant: []passage{install}, retrieved: []source.Chunk{{DocumentID: "release", Content: "make install"}}, limit: 3},
		{name: "partial recall", relevant: []passage{install, port}, retrieved: []source.Chunk{{DocumentID: "setup", Content: "Run make install."}}, limit: 3, recall: 0.5, precision: 1.0 / 3, reciprocal: 1},
		{name: "one chunk holds both quotes", relevant: []passage{install, port}, retrieved: []source.Chunk{{DocumentID: "setup", Content: "Run make install, then open port 8080."}}, limit: 3, recall: 1, precision: 1.0 / 3, reciprocal: 1},
		{name: "late first match", relevant: []passage{install}, retrieved: []source.Chunk{{DocumentID: "setup", Content: "run tests"}, {DocumentID: "setup", Content: "make install"}}, limit: 3, recall: 1, precision: 1.0 / 3, reciprocal: 0.5},
		{name: "outside cutoff", relevant: []passage{install}, retrieved: []source.Chunk{{DocumentID: "setup", Content: "run tests"}, {DocumentID: "setup", Content: "make install"}}, limit: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			recall, precision, reciprocal := score(test.relevant, test.retrieved, test.limit)
			if recall != test.recall || precision != test.precision || reciprocal != test.reciprocal {
				t.Fatalf("score = (%v, %v, %v), want (%v, %v, %v)", recall, precision, reciprocal, test.recall, test.precision, test.reciprocal)
			}
		})
	}
}

func TestEvaluateDatasetComposesThreeRetrievalModes(t *testing.T) {
	t.Parallel()

	corpus := dataset{
		Documents: []document{
			{ID: "a", Scope: "project", Content: "alpha notes"},
			{ID: "b", Scope: "project", Content: "beta notes"},
			{ID: "c", Scope: "other", Content: "alpha notes"},
		},
		Queries: []query{{ID: "q", Text: "alpha", Scopes: []string{"project"}, Relevant: []passage{{Document: "a", Quote: "alpha"}}}},
	}

	embedder := newFixtureEmbedder(map[string][]float32{
		"alpha notes": {1, 0},
		"beta notes":  {0, 1},
		"alpha":       {1, 0},
	})

	reports, err := evaluateDataset(t.Context(), corpus, embedder, 200, 1)
	if err != nil {
		t.Fatal(err)
	}

	if len(reports) != 3 {
		t.Fatalf("expected three retrieval modes, got %d", len(reports))
	}

	for position, mode := range []string{"bm25", "vector", "hybrid"} {
		report := reports[position]
		if report.Mode != mode || report.Recall != 1 || report.Precision != 1 || report.MRR != 1 || !slices.Equal(report.Queries[0].Retrieved, []string{"a:line 1"}) {
			t.Fatalf("unexpected %s report: %+v", mode, report)
		}
	}

	if embedder.calls != 5 {
		t.Fatalf("expected three chunk embeddings and two query embeddings, got %d", embedder.calls)
	}
}

func TestBundledBM25Baseline(t *testing.T) {
	t.Parallel()

	corpus, err := loadDataset(defaultDataset)
	if err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile("testdata/baseline.json")
	if err != nil {
		t.Fatal(err)
	}

	var baseline report
	if err := json.Unmarshal(data, &baseline); err != nil {
		t.Fatal(err)
	}

	if baseline.DatasetSHA256 != fmt.Sprintf("%x", sha256.Sum256(defaultDataset)) {
		t.Fatal("dataset changed without recording a new baseline")
	}

	reports, err := evaluateDataset(t.Context(), corpus, nil, baseline.ChunkSize, baseline.K)
	if err != nil {
		t.Fatal(err)
	}

	if len(reports) != 1 || reports[0].Mode != "bm25" {
		t.Fatalf("unexpected baseline reports: %+v", reports)
	}

	report := reports[0]

	expected := baseline.Evaluations[0]
	if expected.Mode != "bm25" || len(report.Queries) != len(expected.Queries) {
		t.Fatal("baseline must contain BM25 results for every query")
	}

	if math.Abs(report.Recall-expected.Recall) > 1e-9 || math.Abs(report.Precision-expected.Precision) > 1e-9 || math.Abs(report.MRR-expected.MRR) > 1e-9 {
		t.Fatalf("BM25 baseline changed: Recall=%v Precision=%v MRR=%v", report.Recall, report.Precision, report.MRR)
	}

	for position, result := range report.Queries {
		want := expected.Queries[position]
		if result.ID != want.ID || !slices.Equal(result.Retrieved, want.Retrieved) || result.Recall != want.Recall || result.Precision != want.Precision || result.Reciprocal != want.Reciprocal {
			t.Errorf("query %q changed: got %+v, want %+v", result.ID, result, want)
		}
	}
}

type fixtureEmbedder struct {
	vectors map[string][]float32
	calls   int
}

func newFixtureEmbedder(vectors map[string][]float32) *fixtureEmbedder {
	return &fixtureEmbedder{vectors: vectors}
}

func (*fixtureEmbedder) Space() string {
	return "evaluation-fixture"
}

func (e *fixtureEmbedder) EmbedQuery(_ context.Context, text string) ([]float32, error) {
	e.calls++

	values, exists := e.vectors[text]
	if !exists {
		return nil, fmt.Errorf("no fixture embedding for %q", text)
	}

	return values, nil
}

func (e *fixtureEmbedder) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	embeddings := make([][]float32, len(texts))
	for position, text := range texts {
		embedding, err := e.EmbedQuery(ctx, text)
		if err != nil {
			return nil, err
		}

		embeddings[position] = embedding
	}

	return embeddings, nil
}
