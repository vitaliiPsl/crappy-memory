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

func TestIngestorRemembersQuotedFacts(t *testing.T) {
	t.Parallel()

	memories := newFakeMemory()
	model := newFakeModel(`{"facts":[{"content":"Callbacks are idempotent.","quotes":["Callbacks repeat."]},{"content":"Amounts use minor units.","quotes":["Use cents.","Callbacks repeat.","Use cents."]}]}`)

	document := source.Document{ID: "readme", Scope: "project", Version: 3, Metadata: map[string]json.RawMessage{"path": json.RawMessage(`"payments/README.md"`)}}
	chunks := []source.Chunk{
		{ID: "a", Content: "Callbacks repeat."},
		{ID: "b", Position: 1, Content: "Use cents."},
	}

	if err := newIngestor(t, memories, model).Ingest(t.Context(), document, chunks, chunks); err != nil {
		t.Fatal(err)
	}

	assertRemembered(t, memories, []remembered{
		{scope: "project", content: "Callbacks are idempotent.", evidence: quoted("readme", "Callbacks repeat.")},
		{scope: "project", content: "Amounts use minor units.", evidence: quoted("readme", "Use cents.", "Callbacks repeat.")},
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

[1] NEW
Callbacks repeat.

[2] NEW
Use cents.
`
	if len(model.calls) != 1 || model.calls[0].prompt != want || model.calls[0].system == "" || !json.Valid(model.calls[0].schema) {
		t.Fatalf("model calls = %+v, want one extraction with prompt\n%s", model.calls, want)
	}
}

func TestIngestorKeepsOnlyQuotesFoundInThePassages(t *testing.T) {
	t.Parallel()

	memories := newFakeMemory()
	model := newFakeModel(`{"facts":[
		{"content":" ","quotes":["First."]},
		{"content":"Unquoted.","quotes":[]},
		{"content":"Blank quote.","quotes":[" "]},
		{"content":"Paraphrased.","quotes":["The first one."]},
		{"content":"Partly quoted.","quotes":["Invented.","first."]},
		{"content":"Reformatted.","quotes":["deploy with make deploy  FROM MAIN."]}
	]}`)

	chunks := []source.Chunk{{ID: "a", Content: "First."}, {ID: "b", Position: 1, Content: "Deploy with `make deploy`\nfrom main."}}

	if err := newIngestor(t, memories, model).Ingest(t.Context(), source.Document{ID: "notes", Scope: "project", Version: 1}, chunks, chunks); err != nil {
		t.Fatal(err)
	}

	assertRemembered(t, memories, []remembered{
		{scope: "project", content: "Partly quoted.", evidence: quoted("notes", "first.")},
		{scope: "project", content: "Reformatted.", evidence: quoted("notes", "deploy with make deploy  FROM MAIN.")},
	})

	if prompt := model.calls[0].prompt; prompt != "Passages:\n\n[1] NEW\nFirst.\n\n[2] NEW\nDeploy with `make deploy`\nfrom main.\n" {
		t.Fatalf("prompt without metadata = %q", prompt)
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
			{"content":"Refunds are allowed within 90 days of the charge.","quotes":["Payments notes."]},
			{"content":"Callbacks are idempotent.","quotes":["Payments notes."]},
			{"content":"Amounts use minor units.","quotes":["Payments notes."]},
			{"content":"Settlement runs nightly.","quotes":["Payments notes."]},
			{"content":" refunds are allowed within 90 days of the  CHARGE.","quotes":["Payments notes."]}
		]}`,
		`{"duplicates":[{"fact":1,"memory":2},{"fact":2,"memory":5},{"fact":9,"memory":1}]}`,
	)

	chunks := []source.Chunk{{ID: "a", Content: "Payments notes."}}

	if err := newIngestor(t, memories, model).Ingest(t.Context(), source.Document{ID: "notes", Scope: "project", Version: 1}, chunks, chunks); err != nil {
		t.Fatal(err)
	}

	assertRemembered(t, memories, []remembered{
		{scope: "project", content: "Callbacks are idempotent.", evidence: quoted("notes", "Payments notes.")},
		{scope: "project", content: "Amounts use minor units.", evidence: quoted("notes", "Payments notes.")},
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

func TestIngestorShowsNeighboursAsContextWithinTheWindowSize(t *testing.T) {
	t.Parallel()

	memories := newFakeMemory()
	model := newFakeModel(
		`{"facts":[{"content":"From the second chunk.","quotes":["bbbb"]},{"content":"Only from context.","quotes":["cccc"]}]}`,
		`{"facts":[{"content":"From the third chunk and its context.","quotes":["cccc","bbbb"]}]}`,
	)

	chunks := []source.Chunk{
		{ID: "a", Content: "aaaa"},
		{ID: "b", Position: 1, Content: "bbbb"},
		{ID: "c", Position: 2, Content: "cccc"},
		{ID: "d", Position: 3, Content: "dddd"},
	}

	if err := newIngestor(t, memories, model, ingestion.WithWindowSize(12)).Ingest(t.Context(), source.Document{ID: "notes", Scope: "project", Version: 2}, chunks, chunks); err != nil {
		t.Fatal(err)
	}

	assertRemembered(t, memories, []remembered{
		{scope: "project", content: "From the second chunk.", evidence: quoted("notes", "bbbb")},
		{scope: "project", content: "From the third chunk and its context.", evidence: quoted("notes", "cccc", "bbbb")},
	})

	want := []string{
		"Passages:\n\n[1] NEW\naaaa\n\n[2] NEW\nbbbb\n\n[3] CONTEXT\ncccc\n",
		"Passages:\n\n[1] CONTEXT\nbbbb\n\n[2] NEW\ncccc\n\n[3] NEW\ndddd\n",
	}
	if got := prompted(model); !slices.Equal(got, want) {
		t.Fatalf("extraction prompts = %q, want %q", got, want)
	}
}

func TestIngestorPacksNearbyAddedChunksThatFitIntoOneWindow(t *testing.T) {
	t.Parallel()

	var chunks []source.Chunk
	for position, content := range []string{"zero", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine"} {
		chunks = append(chunks, source.Chunk{ID: content, Position: position, Content: content})
	}

	added := []source.Chunk{chunks[2], chunks[5], chunks[9]}

	for _, test := range []struct {
		name    string
		options []ingestion.Option
		want    []string
	}{
		{
			name: "fits",
			want: []string{
				"Passages:\n\n[1] CONTEXT\none\n\n[2] NEW\ntwo\n\n[3] CONTEXT\nthree\n\n[4] CONTEXT\nfour\n\n[5] NEW\nfive\n\n[6] CONTEXT\nsix\n",
				"Passages:\n\n[1] CONTEXT\neight\n\n[2] NEW\nnine\n",
			},
		},
		{
			name:    "overflows",
			options: []ingestion.Option{ingestion.WithWindowSize(21)},
			want: []string{
				"Passages:\n\n[1] CONTEXT\none\n\n[2] NEW\ntwo\n\n[3] CONTEXT\nthree\n",
				"Passages:\n\n[1] CONTEXT\nfour\n\n[2] NEW\nfive\n\n[3] CONTEXT\nsix\n",
				"Passages:\n\n[1] CONTEXT\neight\n\n[2] NEW\nnine\n",
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			model := newFakeModel(`{"facts":[]}`, `{"facts":[]}`, `{"facts":[]}`)

			if err := newIngestor(t, newFakeMemory(), model, test.options...).Ingest(t.Context(), source.Document{ID: "notes", Scope: "project", Version: 2}, chunks, added); err != nil {
				t.Fatal(err)
			}

			if got := prompted(model); !slices.Equal(got, test.want) {
				t.Fatalf("extraction prompts = %q, want %q", got, test.want)
			}
		})
	}
}

func TestIngestorStopsAtTheFirstFailure(t *testing.T) {
	t.Parallel()

	failure := errors.New("unavailable")
	chunks := []source.Chunk{{ID: "a", Content: "First."}, {ID: "b", Position: 1, Content: "Second."}}
	document := source.Document{ID: "notes", Scope: "project", Version: 1}
	extracted := `{"facts":[{"content":"A fact.","quotes":["First."]}]}`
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

			err := newIngestor(t, memories, model, ingestion.WithWindowSize(1)).Ingest(t.Context(), document, chunks, chunks)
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
	scope, content string
	evidence       []ingestion.Evidence
}

func assertRemembered(t *testing.T, memories *fakeMemory, want []remembered) {
	t.Helper()

	got := make([]remembered, len(memories.entries))
	for position, entry := range memories.entries {
		var evidence []ingestion.Evidence
		if err := json.Unmarshal(entry.Metadata[ingestion.EvidenceKey], &evidence); err != nil {
			t.Fatal(err)
		}

		got[position] = remembered{scope: entry.Scope, content: entry.Content, evidence: evidence}
	}

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("remembered = %+v, want %+v", got, want)
	}
}

func quoted(documentID string, quotes ...string) []ingestion.Evidence {
	return []ingestion.Evidence{{DocumentID: documentID, Quotes: quotes}}
}

func prompted(model *fakeModel) []string {
	prompts := make([]string, len(model.calls))
	for position, call := range model.calls {
		prompts[position] = call.prompt
	}

	return prompts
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
