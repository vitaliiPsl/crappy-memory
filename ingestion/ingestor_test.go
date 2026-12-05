package ingestion_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/vitaliipsl/crappy-memory/ingestion"
	"github.com/vitaliipsl/crappy-memory/memory"
	"github.com/vitaliipsl/crappy-memory/retrieval"
	"github.com/vitaliipsl/crappy-memory/source"
)

func TestIngestorRemembersCitedFacts(t *testing.T) {
	t.Parallel()

	memories := newFakeMemory(memory.Entry{Content: "Refunds need approval."})
	model := newFakeModel(`{"facts":[{"content":"Callbacks are idempotent.","passages":[1]},{"content":"Amounts use minor units.","passages":[2,1,2]}]}`)

	document := source.Document{ID: "readme", Scope: "project", Version: 3, Metadata: map[string]json.RawMessage{"path": json.RawMessage(`"payments/README.md"`)}}
	chunks := []source.Chunk{
		{ID: "a", Location: "lines 1-2", Content: "Callbacks repeat."},
		{ID: "b", Location: "line 4", Content: "Use cents."},
	}

	if err := newIngestor(t, memories, model).Ingest(t.Context(), document, chunks); err != nil {
		t.Fatal(err)
	}

	assertRemembered(t, memories, []remembered{
		{scope: "project", content: "Callbacks are idempotent.", source: "readme", evidence: ingestion.Evidence{DocumentVersion: 3, ChunkIDs: []string{"a"}}},
		{scope: "project", content: "Amounts use minor units.", source: "readme", evidence: ingestion.Evidence{DocumentVersion: 3, ChunkIDs: []string{"b", "a"}}},
	})

	if len(memories.queries) != 1 || memories.queries[0].Text != "Callbacks repeat.\n\nUse cents." || !slices.Equal(memories.queries[0].Scopes, []string{"project"}) || memories.queries[0].Limit != 10 {
		t.Fatalf("related memory queries = %+v", memories.queries)
	}

	want := `Document metadata: {"path":"payments/README.md"}

Known memories:
- Refunds need approval.

Passages:

[1] lines 1-2
Callbacks repeat.

[2] line 4
Use cents.
`
	if len(model.calls) != 1 || model.calls[0].prompt != want || model.calls[0].system == "" || !json.Valid(model.calls[0].schema) {
		t.Fatalf("model calls = %+v, want one call with prompt\n%s", model.calls, want)
	}
}

func TestIngestorDropsFactsWithoutValidCitations(t *testing.T) {
	t.Parallel()

	memories := newFakeMemory()
	model := newFakeModel(`{"facts":[
		{"content":" ","passages":[1]},
		{"content":"Uncited.","passages":[]},
		{"content":"Out of range.","passages":[0,3]},
		{"content":"Partly cited.","passages":[3,1]}
	]}`)

	chunks := []source.Chunk{{ID: "a", Content: "First."}, {ID: "b", Content: "Second."}}

	if err := newIngestor(t, memories, model).Ingest(t.Context(), source.Document{ID: "notes", Scope: "project", Version: 1}, chunks); err != nil {
		t.Fatal(err)
	}

	assertRemembered(t, memories, []remembered{
		{scope: "project", content: "Partly cited.", source: "notes", evidence: ingestion.Evidence{DocumentVersion: 1, ChunkIDs: []string{"a"}}},
	})

	if prompt := model.calls[0].prompt; prompt != "Known memories:\n(none)\n\nPassages:\n\n[1]\nFirst.\n\n[2]\nSecond.\n" {
		t.Fatalf("prompt without metadata, known memories, or locations = %q", prompt)
	}
}

func TestIngestorExtractsFromWindowsOfAdjacentChunks(t *testing.T) {
	t.Parallel()

	memories := newFakeMemory()
	model := newFakeModel(
		`{"facts":[{"content":"From the second chunk.","passages":[2]}]}`,
		`{"facts":[{"content":"From the third chunk.","passages":[1]}]}`,
	)

	chunks := []source.Chunk{{ID: "a", Content: "aaaaaa"}, {ID: "b", Content: "bbbb"}, {ID: "c", Content: "cccccc"}}

	if err := newIngestor(t, memories, model, ingestion.WithWindowSize(10)).Ingest(t.Context(), source.Document{ID: "notes", Scope: "project", Version: 2}, chunks); err != nil {
		t.Fatal(err)
	}

	assertRemembered(t, memories, []remembered{
		{scope: "project", content: "From the second chunk.", source: "notes", evidence: ingestion.Evidence{DocumentVersion: 2, ChunkIDs: []string{"b"}}},
		{scope: "project", content: "From the third chunk.", source: "notes", evidence: ingestion.Evidence{DocumentVersion: 2, ChunkIDs: []string{"c"}}},
	})

	texts := make([]string, len(memories.queries))
	for position, query := range memories.queries {
		texts[position] = query.Text
	}

	if !slices.Equal(texts, []string{"aaaaaa\n\nbbbb", "cccccc"}) {
		t.Fatalf("windows searched = %q", texts)
	}
}

func TestIngestorStopsAtTheFirstFailure(t *testing.T) {
	t.Parallel()

	failure := errors.New("unavailable")
	chunks := []source.Chunk{{ID: "a", Content: "First."}, {ID: "b", Content: "Second."}}
	document := source.Document{ID: "notes", Scope: "project", Version: 1}
	cited := `{"facts":[{"content":"A fact.","passages":[1]}]}`

	for _, test := range []struct {
		name      string
		configure func(*fakeMemory, *fakeModel)
		calls     int
		wantError string
	}{
		{name: "search", configure: func(memories *fakeMemory, _ *fakeModel) { memories.searchErr = failure }, calls: 0, wantError: "search related memories: unavailable"},
		{name: "model", configure: func(_ *fakeMemory, model *fakeModel) { model.err = failure }, calls: 1, wantError: "extract facts: unavailable"},
		{name: "invalid response", configure: func(_ *fakeMemory, model *fakeModel) { model.responses[0] = "not json" }, calls: 1, wantError: "decode extracted facts"},
		{name: "create", configure: func(memories *fakeMemory, _ *fakeModel) { memories.createErr = failure }, calls: 1, wantError: "remember fact: unavailable"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			memories := newFakeMemory()
			model := newFakeModel(cited, cited)
			test.configure(memories, model)

			err := newIngestor(t, memories, model, ingestion.WithWindowSize(1)).Ingest(t.Context(), document, chunks)
			if err == nil || !strings.Contains(err.Error(), test.wantError) || len(model.calls) != test.calls || len(memories.entries) != 0 {
				t.Fatalf("Ingest() error = %v, model calls = %d, remembered = %d", err, len(model.calls), len(memories.entries))
			}
		})
	}
}

func TestNewRejectsNonPositiveWindowSize(t *testing.T) {
	t.Parallel()

	if ingestor, err := ingestion.New(newFakeMemory(), newFakeModel(), ingestion.WithWindowSize(0)); err == nil || ingestor != nil {
		t.Fatalf("New(window size 0) = %v, %v", ingestor, err)
	}
}

func newIngestor(t *testing.T, memories *fakeMemory, model *fakeModel, options ...ingestion.Option) *ingestion.Ingestor {
	t.Helper()

	ingestor, err := ingestion.New(memories, model, options...)
	if err != nil {
		t.Fatal(err)
	}

	return ingestor
}

type remembered struct {
	scope, content, source string
	evidence               ingestion.Evidence
}

func assertRemembered(t *testing.T, memories *fakeMemory, want []remembered) {
	t.Helper()

	got := make([]remembered, len(memories.entries))
	for position, entry := range memories.entries {
		var evidence ingestion.Evidence
		if err := json.Unmarshal(entry.Metadata[ingestion.EvidenceKey], &evidence); err != nil {
			t.Fatal(err)
		}

		got[position] = remembered{scope: entry.Scope, content: entry.Content, source: entry.Source, evidence: evidence}
	}

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("remembered = %+v, want %+v", got, want)
	}
}

type fakeMemory struct {
	related   []memory.Entry
	queries   []retrieval.Query
	entries   []memory.Entry
	searchErr error
	createErr error
}

func newFakeMemory(related ...memory.Entry) *fakeMemory {
	return &fakeMemory{related: related}
}

func (m *fakeMemory) Search(_ context.Context, text string, options ...retrieval.QueryOption) ([]memory.SearchResult, error) {
	m.queries = append(m.queries, retrieval.NewQuery(text, options...))
	if m.searchErr != nil {
		return nil, m.searchErr
	}

	results := make([]memory.SearchResult, len(m.related))
	for position, entry := range m.related {
		results[position] = memory.SearchResult{Entry: entry, Score: 1}
	}

	return results, nil
}

func (m *fakeMemory) Create(_ context.Context, scope, content string, options ...memory.EntryOption) (memory.Entry, error) {
	if m.createErr != nil {
		return memory.Entry{}, m.createErr
	}

	entry := memory.Entry{Scope: scope, Content: content}
	for _, option := range options {
		if err := option(&entry); err != nil {
			return memory.Entry{}, err
		}
	}

	m.entries = append(m.entries, entry)

	return entry, nil
}

type generation struct {
	system, prompt string
	schema         json.RawMessage
}

type fakeModel struct {
	responses []string
	calls     []generation
	err       error
}

func newFakeModel(responses ...string) *fakeModel {
	return &fakeModel{responses: responses}
}

func (m *fakeModel) Generate(_ context.Context, system, prompt string, schema json.RawMessage) (string, error) {
	m.calls = append(m.calls, generation{system: system, prompt: prompt, schema: schema})
	if m.err != nil {
		return "", m.err
	}

	return m.responses[len(m.calls)-1], nil
}
