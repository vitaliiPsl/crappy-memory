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

	memories := newFakeMemory()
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

	if got := queried(memories); !slices.Equal(got, []string{"Callbacks are idempotent.", "Amounts use minor units."}) {
		t.Fatalf("known memory queries = %q", got)
	}

	for _, query := range memories.queries {
		if !slices.Equal(query.Scopes, []string{"project"}) || query.Limit != 3 {
			t.Fatalf("known memory query = %+v", query)
		}
	}

	want := `Document metadata: {"path":"payments/README.md"}

Passages:

[1] lines 1-2
Callbacks repeat.

[2] line 4
Use cents.
`
	if len(model.calls) != 1 || model.calls[0].prompt != want || model.calls[0].system == "" || !json.Valid(model.calls[0].schema) {
		t.Fatalf("model calls = %+v, want one extraction with prompt\n%s", model.calls, want)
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

	if prompt := model.calls[0].prompt; prompt != "Passages:\n\n[1]\nFirst.\n\n[2]\nSecond.\n" {
		t.Fatalf("prompt without metadata or locations = %q", prompt)
	}
}

func TestIngestorSkipsFactsMemoryAlreadyHolds(t *testing.T) {
	t.Parallel()

	memories := newFakeMemory()
	memories.known = map[string][]string{
		"Refunds are allowed within 90 days of the charge.": {"Refunds need approval.", "Refunds can be issued up to 90 days after a charge."},
		"Callbacks are idempotent.":                         {"Duplicate callbacks are ignored."},
		"Settlement runs nightly.":                          {"Payouts are weekly.", "settlement  runs NIGHTLY."},
	}

	model := newFakeModel(
		`{"facts":[
			{"content":"Refunds are allowed within 90 days of the charge.","passages":[1]},
			{"content":"Callbacks are idempotent.","passages":[1]},
			{"content":"Amounts use minor units.","passages":[1]},
			{"content":"Settlement runs nightly.","passages":[1]},
			{"content":" refunds are allowed within 90 days of the  CHARGE.","passages":[1]}
		]}`,
		`{"duplicates":[{"fact":1,"memory":2},{"fact":2,"memory":5},{"fact":9,"memory":1}]}`,
	)

	chunks := []source.Chunk{{ID: "a", Content: "Payments notes."}}

	if err := newIngestor(t, memories, model).Ingest(t.Context(), source.Document{ID: "notes", Scope: "project", Version: 1}, chunks); err != nil {
		t.Fatal(err)
	}

	assertRemembered(t, memories, []remembered{
		{scope: "project", content: "Callbacks are idempotent.", source: "notes", evidence: ingestion.Evidence{DocumentVersion: 1, ChunkIDs: []string{"a"}}},
		{scope: "project", content: "Amounts use minor units.", source: "notes", evidence: ingestion.Evidence{DocumentVersion: 1, ChunkIDs: []string{"a"}}},
	})

	want := []string{"Refunds are allowed within 90 days of the charge.", "Callbacks are idempotent.", "Amounts use minor units.", "Settlement runs nightly."}
	if got := queried(memories); !slices.Equal(got, want) {
		t.Fatalf("known memory queries = %q, want %q", got, want)
	}

	comparison := `New facts:

[1] Refunds are allowed within 90 days of the charge.
    Known:
    [1] Refunds need approval.
    [2] Refunds can be issued up to 90 days after a charge.

[2] Callbacks are idempotent.
    Known:
    [1] Duplicate callbacks are ignored.
`
	if len(model.calls) != 2 || model.calls[1].prompt != comparison || model.calls[1].system == model.calls[0].system || !json.Valid(model.calls[1].schema) {
		t.Fatalf("model calls = %+v, want a comparison with prompt\n%s", model.calls, comparison)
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

	prompts := make([]string, len(model.calls))
	for position, call := range model.calls {
		prompts[position] = call.prompt
	}

	if want := []string{"Passages:\n\n[1]\naaaaaa\n\n[2]\nbbbb\n", "Passages:\n\n[1]\ncccccc\n"}; !slices.Equal(prompts, want) {
		t.Fatalf("extraction prompts = %q, want %q", prompts, want)
	}
}

func TestIngestorStopsAtTheFirstFailure(t *testing.T) {
	t.Parallel()

	failure := errors.New("unavailable")
	chunks := []source.Chunk{{ID: "a", Content: "First."}, {ID: "b", Content: "Second."}}
	document := source.Document{ID: "notes", Scope: "project", Version: 1}
	extracted := `{"facts":[{"content":"A fact.","passages":[1]}]}`
	unique := `{"duplicates":[]}`

	for _, test := range []struct {
		name      string
		configure func(*fakeMemory, *fakeModel)
		calls     int
		wantError string
	}{
		{name: "extraction", configure: func(_ *fakeMemory, model *fakeModel) { model.replies[0].err = failure }, calls: 1, wantError: "extract facts: unavailable"},
		{name: "invalid extraction", configure: func(_ *fakeMemory, model *fakeModel) { model.replies[0].content = "not json" }, calls: 1, wantError: "decode extracted facts"},
		{name: "search", configure: func(memories *fakeMemory, _ *fakeModel) { memories.searchErr = failure }, calls: 1, wantError: "search known memories: unavailable"},
		{name: "deduplication", configure: func(_ *fakeMemory, model *fakeModel) { model.replies[1].err = failure }, calls: 2, wantError: "deduplicate facts: unavailable"},
		{name: "invalid deduplication", configure: func(_ *fakeMemory, model *fakeModel) { model.replies[1].content = "not json" }, calls: 2, wantError: "decode duplicate facts"},
		{name: "create", configure: func(memories *fakeMemory, _ *fakeModel) { memories.createErr = failure }, calls: 2, wantError: "remember fact: unavailable"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			memories := newFakeMemory()
			memories.known = map[string][]string{"A fact.": {"Another fact."}}
			model := newFakeModel(extracted, unique, extracted, unique)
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

func queried(memories *fakeMemory) []string {
	texts := make([]string, len(memories.queries))
	for position, query := range memories.queries {
		texts[position] = query.Text
	}

	return texts
}

type fakeMemory struct {
	known     map[string][]string
	queries   []retrieval.Query
	entries   []memory.Entry
	searchErr error
	createErr error
}

func newFakeMemory() *fakeMemory {
	return &fakeMemory{}
}

func (m *fakeMemory) Search(_ context.Context, text string, options ...retrieval.QueryOption) ([]memory.SearchResult, error) {
	m.queries = append(m.queries, retrieval.NewQuery(text, options...))
	if m.searchErr != nil {
		return nil, m.searchErr
	}

	results := make([]memory.SearchResult, len(m.known[text]))
	for position, content := range m.known[text] {
		results[position] = memory.SearchResult{Entry: memory.Entry{Content: content}, Score: 1}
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

type reply struct {
	content string
	err     error
}

type fakeModel struct {
	replies []reply
	calls   []generation
}

func newFakeModel(responses ...string) *fakeModel {
	replies := make([]reply, len(responses))
	for position, response := range responses {
		replies[position] = reply{content: response}
	}

	return &fakeModel{replies: replies}
}

func (m *fakeModel) Generate(_ context.Context, system, prompt string, schema json.RawMessage) (string, error) {
	m.calls = append(m.calls, generation{system: system, prompt: prompt, schema: schema})
	reply := m.replies[len(m.calls)-1]

	return reply.content, reply.err
}
