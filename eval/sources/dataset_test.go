package main

import (
	"encoding/json"
	"testing"
)

func TestBundledDataset(t *testing.T) {
	t.Parallel()

	corpus, err := loadDataset(defaultDataset)
	if err != nil {
		t.Fatal(err)
	}

	if len(corpus.Documents) != 14 || len(corpus.Queries) != 40 {
		t.Fatalf("unexpected corpus size: %d documents, %d queries", len(corpus.Documents), len(corpus.Queries))
	}
}

func TestLoadDatasetRejectsInvalidJudgments(t *testing.T) {
	t.Parallel()

	note := document{ID: "a", Scope: "personal", Content: "a short note"}
	relevant := []passage{{Document: "a", Quote: "short note"}}

	for _, test := range []struct {
		name   string
		corpus dataset
	}{
		{name: "empty"},
		{name: "duplicate documents", corpus: dataset{
			Documents: []document{note, note},
			Queries:   []query{{ID: "q", Text: "note", Relevant: relevant}},
		}},
		{name: "blank content", corpus: dataset{
			Documents: []document{{ID: "a", Scope: "personal", Content: " "}},
			Queries:   []query{{ID: "q", Text: "note", Relevant: relevant}},
		}},
		{name: "unknown document", corpus: dataset{
			Documents: []document{note},
			Queries:   []query{{ID: "q", Text: "note", Relevant: []passage{{Document: "missing", Quote: "short note"}}}},
		}},
		{name: "quote outside document", corpus: dataset{
			Documents: []document{note},
			Queries:   []query{{ID: "q", Text: "note", Relevant: []passage{{Document: "a", Quote: "long note"}}}},
		}},
		{name: "duplicate relevance", corpus: dataset{
			Documents: []document{note},
			Queries:   []query{{ID: "q", Text: "note", Relevant: append(relevant, relevant...)}},
		}},
		{name: "scope excludes relevance", corpus: dataset{
			Documents: []document{note},
			Queries:   []query{{ID: "q", Text: "note", Scopes: []string{"project:atlas"}, Relevant: relevant}},
		}},
		{name: "duplicate queries", corpus: dataset{
			Documents: []document{note},
			Queries:   []query{{ID: "q", Text: "note", Relevant: relevant}, {ID: "q", Text: "note", Relevant: relevant}},
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			data, err := json.Marshal(test.corpus)
			if err != nil {
				t.Fatal(err)
			}

			if _, err := loadDataset(data); err == nil {
				t.Fatal("invalid dataset accepted")
			}
		})
	}
}
