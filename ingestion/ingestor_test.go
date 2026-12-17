package ingestion_test

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	_ "modernc.org/sqlite"

	"github.com/vitaliipsl/crappy-memory/index/bm25"
	"github.com/vitaliipsl/crappy-memory/ingestion"
	"github.com/vitaliipsl/crappy-memory/memory"
	"github.com/vitaliipsl/crappy-memory/metadata"
	"github.com/vitaliipsl/crappy-memory/retrieval"
	"github.com/vitaliipsl/crappy-memory/source"
	"github.com/vitaliipsl/crappy-memory/source/chunking/recursive"
	sourcesqlite "github.com/vitaliipsl/crappy-memory/source/storage/sqlite"
	memorysqlite "github.com/vitaliipsl/crappy-memory/storage/sqlite"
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
		t.Fatalf("similar memory queries = %q", got)
	}

	for _, query := range memories.queries {
		if !slices.Equal(query.Scopes, []string{"project"}) || query.Limit != 3 {
			t.Fatalf("similar memory query = %+v", query)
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

func TestIngestorSkipsFactsMemoryAlreadyHolds(t *testing.T) {
	t.Parallel()

	memories := newFakeMemory(
		stored(t, "approval", "Refunds need approval."),
		stored(t, "window", "Refunds can be issued up to 90 days after a charge."),
		stored(t, "callbacks", "Duplicate callbacks are ignored."),
		stored(t, "payouts", "Payouts are weekly."),
		stored(t, "settlement", "settlement  runs NIGHTLY."),
	)
	memories.similar = map[string][]string{
		"Refunds are allowed within 90 days of the charge.": {"approval", "window"},
		"Callbacks are idempotent.":                         {"callbacks"},
		"Settlement runs nightly.":                          {"payouts", "settlement"},
	}

	model := newFakeModel(
		`{"facts":[
			{"content":"Refunds are allowed within 90 days of the charge.","quotes":["Payments notes."]},
			{"content":"Callbacks are idempotent.","quotes":["Payments notes."]},
			{"content":"Amounts use minor units.","quotes":["Payments notes."]},
			{"content":"Settlement runs nightly.","quotes":["Payments notes."]}
		]}`,
		`{"duplicates":[{"fact":1,"memory":2},{"fact":2,"memory":5},{"fact":3,"memory":2},{"fact":9,"memory":1}]}`,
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
		t.Fatalf("similar memory queries = %q, want %q", got, want)
	}

	comparison := `New facts:

[1] Refunds are allowed within 90 days of the charge.
    Known:
    [1] Refunds need approval.
    [2] Refunds can be issued up to 90 days after a charge.

[2] Callbacks are idempotent.
    Known:
    [1] Duplicate callbacks are ignored.

[3] Settlement runs nightly.
    Known:
    [1] Payouts are weekly.
    [2] settlement  runs NIGHTLY.
`
	if len(model.calls) != 2 || model.calls[1].prompt != comparison || model.calls[1].system == model.calls[0].system || !json.Valid(model.calls[1].schema) {
		t.Fatalf("model calls = %+v, want a comparison with prompt\n%s", model.calls, comparison)
	}
}

func TestIngestorAddsNewQuotesToTheEvidenceOfFactsMemoryHolds(t *testing.T) {
	t.Parallel()

	memories := newFakeMemory(
		stored(t, "window", "Refunds are allowed within 90 days.", quoted("runbook", "Up to 90 days.")...),
		stored(t, "callbacks", "Callbacks are idempotent.", quoted("readme", "Callbacks repeat.")...),
		stored(t, "cents", "Amounts use minor units."),
	)
	memories.similar = map[string][]string{
		"Refunds are allowed within 90 days.": {"window"},
		"Refunds can be issued for 90 days.":  {"window"},
		"Callbacks are idempotent.":           {"callbacks"},
		"Amounts use minor units.":            {"cents"},
	}

	model := newFakeModel(
		`{"facts":[
			{"content":"Refunds are allowed within 90 days.","quotes":["Refunds within 90 days."]},
			{"content":"Refunds can be issued for 90 days.","quotes":["Refunds for 90 days."]},
			{"content":"Callbacks are idempotent.","quotes":["Callbacks repeat."]},
			{"content":"Amounts use minor units.","quotes":["Cents only."]}
		]}`,
		`{"duplicates":[{"fact":1,"memory":1},{"fact":2,"memory":1},{"fact":3,"memory":1},{"fact":4,"memory":1}]}`,
	)

	chunks := []source.Chunk{{ID: "a", Content: "Refunds within 90 days. Refunds for 90 days. Callbacks repeat. Cents only."}}

	if err := newIngestor(t, memories, model).Ingest(t.Context(), source.Document{ID: "readme", Scope: "project", Version: 1}, chunks, chunks); err != nil {
		t.Fatal(err)
	}

	assertRemembered(t, memories, []remembered{})

	want := []update{
		{id: "window", version: 1, evidence: []ingestion.Evidence{{DocumentID: "runbook", Quotes: []string{"Up to 90 days."}}, {DocumentID: "readme", Quotes: []string{"Refunds within 90 days."}}}},
		{id: "window", version: 1, evidence: []ingestion.Evidence{
			{DocumentID: "runbook", Quotes: []string{"Up to 90 days."}},
			{DocumentID: "readme", Quotes: []string{"Refunds within 90 days."}},
			{DocumentID: "readme", Quotes: []string{"Refunds for 90 days."}},
		}},
	}
	if got := updated(t, memories); !reflect.DeepEqual(got, want) {
		t.Fatalf("updates = %+v, want %+v", got, want)
	}
}

func TestIngestorIgnoresRepeatedEvidenceInDifferentQuoteOrder(t *testing.T) {
	t.Parallel()

	memories := newFakeMemory(stored(t, "db", "Atlas uses PostgreSQL.", quoted("notes", "Atlas handles payments.", "It uses PostgreSQL.")...))
	memories.similar = map[string][]string{"Atlas uses PostgreSQL.": {"db"}}
	model := newFakeModel(
		`{"facts":[{"content":"Atlas uses PostgreSQL.","quotes":["It uses PostgreSQL.","Atlas handles payments."]}]}`,
		`{"duplicates":[{"fact":1,"memory":1}]}`,
	)
	chunks := []source.Chunk{{ID: "a", Content: "Atlas handles payments. It uses PostgreSQL."}}

	if err := newIngestor(t, memories, model).Ingest(t.Context(), source.Document{ID: "notes", Scope: "project"}, chunks, chunks); err != nil {
		t.Fatal(err)
	}

	if len(memories.updates) != 0 || len(memories.entries) != 0 || len(memories.deleted) != 0 {
		t.Fatal("repeated evidence changed memory")
	}
}

func TestIngestorRelearnsRewordedFactsAfterLosingTheirLastSupport(t *testing.T) {
	t.Parallel()

	memories := newFakeMemory(stored(t, "window", "Refunds are allowed within 90 days.", quoted("readme", "Refunds within 90 days.")...))
	memories.similar = map[string][]string{"Refunds are allowed for 90 days.": {"window"}}

	model := newFakeModel(
		`{"facts":[{"content":"Refunds are allowed for 90 days.","quotes":["Refunds are allowed for 90 days."]}]}`,
		`{"duplicates":[]}`,
	)

	chunks := []source.Chunk{{ID: "b", Content: "Refunds are allowed for 90 days."}}

	if err := newIngestor(t, memories, model).Ingest(t.Context(), source.Document{ID: "readme", Scope: "project", Version: 2}, chunks, chunks); err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(memories.deleted, []string{"window"}) || len(model.calls) != 1 {
		t.Fatalf("deleted = %q, model calls = %d, want the old entry removed before deduplication", memories.deleted, len(model.calls))
	}

	assertRemembered(t, memories, []remembered{
		{scope: "project", content: chunks[0].Content, evidence: quoted("readme", chunks[0].Content)},
	})
}

func TestIngestorInvalidatesEvidenceEvenWhenExtractionFails(t *testing.T) {
	t.Parallel()

	memories := newFakeMemory(
		stored(t, "old", "Refunds within 90 days.", quoted("readme", "Refunds within 90 days.")...),
		stored(t, "kept", "Refunds require a receipt.", quoted("policy", "A receipt is required.")...),
	)
	failure := errors.New("model unavailable")
	model := newFakeModel("")
	model.replies[0].err = failure
	chunks := []source.Chunk{{ID: "b", Content: "Refunds within 60 days."}}
	document := source.Document{ID: "readme", Scope: "project", Version: 2}

	err := newIngestor(t, memories, model).Ingest(t.Context(), document, chunks, chunks)
	if !errors.Is(err, failure) {
		t.Fatalf("Ingest() error = %v, want %v", err, failure)
	}

	if !slices.Equal(memories.deleted, []string{"old"}) || len(memories.entries) != 0 || len(memories.updates) != 0 {
		t.Fatalf("deleted = %q, created = %d, updated = %d, want only the stale fact deleted", memories.deleted, len(memories.entries), len(memories.updates))
	}
}

func TestIngestorDropsEvidenceWhenAnyRequiredQuoteDisappears(t *testing.T) {
	t.Parallel()

	elsewhere := stored(t, "elsewhere", "Another scope.", quoted("notes", "Removed.")...)
	elsewhere.Scope = "personal"

	memories := newFakeMemory(
		stored(t, "gone", "Only removed.", quoted("notes", "Removed.")...),
		stored(t, "kept", "Still supported.", quoted("notes", "here. Moved across.")...),
		stored(t, "manual", "Saved directly."),
		stored(t, "other", "Another document.", quoted("runbook", "Removed.")...),
		stored(t, "partly", "Partly supported.", quoted("notes", "Still here.", "Removed.")...),
		stored(t, "shared", "Shared.", ingestion.Evidence{DocumentID: "runbook", Quotes: []string{"Elsewhere."}}, ingestion.Evidence{DocumentID: "notes", Quotes: []string{"Still here.", "Removed."}}),
		elsewhere,
	)

	chunks := []source.Chunk{{ID: "a", Content: "Still  HERE."}, {ID: "b", Position: 1, Content: "Moved across."}}

	if err := newIngestor(t, memories, newFakeModel()).Ingest(t.Context(), source.Document{ID: "notes", Scope: "project", Version: 2}, chunks, nil); err != nil {
		t.Fatal(err)
	}

	want := []update{
		{id: "shared", version: 1, evidence: quoted("runbook", "Elsewhere.")},
	}
	if got := updated(t, memories); !reflect.DeepEqual(got, want) || !slices.Equal(memories.deleted, []string{"gone", "partly"}) {
		t.Fatalf("updates = %+v, deleted = %q, want %+v and both entries left without evidence removed", got, memories.deleted, want)
	}
}

func TestIngestorDropsEveryQuoteOfDocumentsWithoutChunks(t *testing.T) {
	t.Parallel()

	memories := newFakeMemory(
		stored(t, "gone", "Only from notes.", quoted("notes", "Kept.")...),
		stored(t, "other", "Another document.", quoted("runbook", "Kept.")...),
		stored(t, "shared", "Shared.",
			ingestion.Evidence{DocumentID: "notes", Quotes: []string{"Kept."}},
			ingestion.Evidence{DocumentID: "runbook", Quotes: []string{"Kept."}},
			ingestion.Evidence{DocumentID: "notes", Quotes: []string{"Another passage."}}),
	)

	document := source.Document{ID: "notes", Scope: "project", Version: 3, Content: "Kept."}

	if err := newIngestor(t, memories, newFakeModel()).Ingest(t.Context(), document, nil, nil); err != nil {
		t.Fatal(err)
	}

	want := []update{{id: "shared", version: 1, evidence: quoted("runbook", "Kept.")}}
	if got := updated(t, memories); !reflect.DeepEqual(got, want) || !slices.Equal(memories.deleted, []string{"gone"}) {
		t.Fatalf("updates = %+v, deleted = %q, want %+v and the entry only notes supported", got, memories.deleted, want)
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

	duplicate := `{"duplicates":[{"fact":1,"memory":1}]}`

	for _, test := range []struct {
		name      string
		configure func(*fakeMemory, *fakeModel)
		calls     int
		wantError string
	}{
		{name: "search", configure: func(memories *fakeMemory, _ *fakeModel) { memories.searchErr = failure }, calls: 1, wantError: "search similar memories: unavailable"},
		{name: "deduplication", configure: func(_ *fakeMemory, model *fakeModel) { model.replies[1].err = failure }, calls: 2, wantError: "deduplicate facts: unavailable"},
		{name: "invalid deduplication", configure: func(_ *fakeMemory, model *fakeModel) { model.replies[1].content = "not json" }, calls: 2, wantError: "decode duplicate facts"},
		{name: "create", configure: func(memories *fakeMemory, _ *fakeModel) { memories.createErr = failure }, calls: 2, wantError: "remember fact: unavailable"},
		{name: "get", configure: func(memories *fakeMemory, model *fakeModel) {
			model.replies[1].content = duplicate
			memories.getErr = failure
		}, calls: 2, wantError: `get memory "other": unavailable`},
		{name: "invalid evidence", configure: func(memories *fakeMemory, model *fakeModel) {
			model.replies[1].content = duplicate
			memories.stored["other"] = memory.Entry{ID: "other", Content: "Another fact.", Metadata: map[string]json.RawMessage{ingestion.EvidenceKey: json.RawMessage(`{}`)}}
		}, calls: 2, wantError: "decode evidence of memory"},
		{name: "update", configure: func(memories *fakeMemory, model *fakeModel) {
			model.replies[1].content = duplicate
			memories.stored["other"] = stored(t, "other", "Another fact.", quoted("runbook", "Elsewhere.")...)
			memories.updateErr = failure
		}, calls: 2, wantError: `update evidence of memory "other": unavailable`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			memories := newFakeMemory(stored(t, "other", "Another fact."))
			memories.similar = map[string][]string{"A fact.": {"other"}}
			model := newFakeModel(extracted, unique, extracted, unique)
			test.configure(memories, model)

			err := newIngestor(t, memories, model, ingestion.WithWindowSize(1)).Ingest(t.Context(), document, chunks, chunks)
			if err == nil || !strings.Contains(err.Error(), test.wantError) || len(model.calls) != test.calls || len(memories.entries) != 0 {
				t.Fatalf("Ingest() error = %v, model calls = %d, remembered = %d", err, len(model.calls), len(memories.entries))
			}
		})
	}
}

func TestIngestorSkipsLearningWhenInvalidationFails(t *testing.T) {
	t.Parallel()

	failure := errors.New("unavailable")
	document := source.Document{ID: "notes", Scope: "project", Version: 2}
	chunks := []source.Chunk{{ID: "a", Content: "Kept."}}

	for _, test := range []struct {
		name      string
		configure func(*fakeMemory)
		wantError string
	}{
		{name: "list", configure: func(memories *fakeMemory) { memories.listErr = failure }, wantError: "list memories: unavailable"},
		{name: "invalid evidence", configure: func(memories *fakeMemory) {
			memories.stored["broken"] = memory.Entry{ID: "broken", Scope: "project", Metadata: map[string]json.RawMessage{ingestion.EvidenceKey: json.RawMessage(`{}`)}}
		}, wantError: `decode evidence of memory "broken"`},
		{name: "delete", configure: func(memories *fakeMemory) {
			memories.stored["gone"] = stored(t, "gone", "Only removed.", quoted("notes", "Removed.")...)
			memories.deleteErr = failure
		}, wantError: `delete memory "gone": unavailable`},
		{name: "update", configure: func(memories *fakeMemory) {
			memories.stored["partly"] = stored(t, "partly", "Partly supported.",
				ingestion.Evidence{DocumentID: "notes", Quotes: []string{"Kept."}},
				ingestion.Evidence{DocumentID: "notes", Quotes: []string{"Removed."}})
			memories.updateErr = failure
		}, wantError: `update evidence of memory "partly": unavailable`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			memories := newFakeMemory()
			test.configure(memories)

			model := newFakeModel(`{"facts":[]}`)

			err := newIngestor(t, memories, model).Ingest(t.Context(), document, chunks, chunks)
			if err == nil || !strings.Contains(err.Error(), test.wantError) || len(model.calls) != 0 {
				t.Fatalf("Ingest() error = %v, calls = %d, want %q and no model calls", err, len(model.calls), test.wantError)
			}
		})
	}
}

func TestIngestorSerializesDocumentsInTheSameScope(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const fact = "Backups run nightly."

		memories := newFakeMemory(stored(t, "backups", fact, quoted("old", fact)...))
		memories.similar = map[string][]string{fact: {"backups"}}
		model := newFakeModel(
			`{"facts":[{"content":"Backups run nightly.","quotes":["Backups run nightly."]}]}`,
			`{"duplicates":[{"fact":1,"memory":1}]}`,
		)
		resume := make(chan struct{})
		model.replies[0].wait = resume
		ingestor := newIngestor(t, memories, model)
		chunks := []source.Chunk{{ID: "a", Content: fact}}
		learning := make(chan error, 1)

		go func() {
			learning <- ingestor.Ingest(t.Context(), source.Document{ID: "new", Scope: "project"}, chunks, chunks)
		}()

		synctest.Wait()

		removing := make(chan error, 1)
		go func() {
			removing <- ingestor.Ingest(t.Context(), source.Document{ID: "old", Scope: "project"}, nil, nil)
		}()

		synctest.Wait()

		if len(memories.deleted) != 0 {
			t.Error("removed the last support while another document was learning the same fact")
		}

		close(resume)

		if err := errors.Join(<-learning, <-removing); err != nil {
			t.Fatal(err)
		}

		want := stored(t, "backups", fact, quoted("new", fact)...)
		if !reflect.DeepEqual(memories.stored["backups"], want) || len(memories.entries) != 0 {
			t.Fatalf("stored = %+v, created = %+v, want the original memory supported by the new document", memories.stored, memories.entries)
		}
	})
}

func TestIngestorOnlyBlocksTheBusyScope(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		resume := make(chan struct{})
		model := newFakeModel(`{"facts":[]}`, `{"facts":[]}`)
		model.replies[0].wait = resume
		ingestor := newIngestor(t, newFakeMemory(), model)
		chunks := []source.Chunk{{ID: "a", Content: "Notes."}}
		first := make(chan error, 1)

		go func() {
			first <- ingestor.Ingest(t.Context(), source.Document{ID: "first", Scope: "project"}, chunks, chunks)
		}()

		synctest.Wait()

		ctx, cancel := context.WithCancel(t.Context())
		waiting := make(chan error, 1)

		go func() {
			waiting <- ingestor.Ingest(ctx, source.Document{ID: "second", Scope: "project"}, nil, nil)
		}()

		synctest.Wait()
		cancel()

		if err := <-waiting; !errors.Is(err, context.Canceled) {
			t.Errorf("waiting ingestion = %v, want cancellation", err)
		}

		if err := ingestor.Ingest(t.Context(), source.Document{ID: "other", Scope: "personal"}, chunks, chunks); err != nil {
			t.Error(err)
		}

		close(resume)

		if err := <-first; err != nil {
			t.Fatal(err)
		}
	})
}

func TestIngestorReplaysPartialMemoryWrites(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)

	entries, err := memorysqlite.New(db)
	if err != nil {
		t.Fatal(err)
	}

	index, err := bm25.New(memory.Items(ctx, entries))
	if err != nil {
		t.Fatal(err)
	}

	memories := memory.New(entries, memory.WithIndexer(index, nil), memory.WithRetriever(index))

	const facts = `{"facts":[
		{"content":"Payouts run weekly.","quotes":["Payouts run weekly."]},
		{"content":"Refunds require approval.","quotes":["Refunds require approval."]}
	]}`

	model := newFakeModel(facts, facts, `{"duplicates":[{"fact":1,"memory":1}]}`)

	ingestor, err := ingestion.New(memories, model)
	if err != nil {
		t.Fatal(err)
	}

	store, err := sourcesqlite.New(db)
	if err != nil {
		t.Fatal(err)
	}

	chunker, err := recursive.New()
	if err != nil {
		t.Fatal(err)
	}

	var reported error

	sources := source.New(store, chunker, source.WithIngestor(ingestor, func(_ context.Context, err error) {
		reported = err
	}))

	if _, err := db.Exec(`CREATE TRIGGER fail_second BEFORE INSERT ON entries
		WHEN NEW.content = 'Refunds require approval.' BEGIN SELECT RAISE(ABORT, 'blocked'); END`); err != nil {
		t.Fatal(err)
	}

	document, err := sources.Create(ctx, "project", "Payouts run weekly. Refunds require approval.")
	if err != nil || reported == nil || !strings.Contains(reported.Error(), "blocked") || document.Metadata[source.IngestedVersionKey] != nil {
		t.Fatalf("Create() = %+v, %v, reported = %v, want incomplete ingestion", document, err, reported)
	}

	before, err := memories.List(ctx, memory.Filter{})
	if err != nil || len(before.Entries) != 1 || before.Entries[0].Content != "Payouts run weekly." {
		t.Fatalf("partial entries = %+v, %v", before, err)
	}

	if _, err := db.Exec("DROP TRIGGER fail_second"); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		if err := sources.Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
	}

	after, err := memories.List(ctx, memory.Filter{})
	if err != nil || len(after.Entries) != 2 || !reflect.DeepEqual(before.Entries[0], after.Entries[0]) || after.Entries[1].Content != "Refunds require approval." {
		t.Fatalf("replayed entries = %+v, %v, want the original entry and the missing fact", after, err)
	}

	for _, entry := range after.Entries {
		var evidence []ingestion.Evidence
		if err := json.Unmarshal(entry.Metadata[ingestion.EvidenceKey], &evidence); err != nil || !reflect.DeepEqual(evidence, quoted(document.ID, entry.Content)) {
			t.Fatalf("evidence for %q = %+v, %v, want one complete support", entry.Content, evidence, err)
		}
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

func stored(t *testing.T, id, content string, evidence ...ingestion.Evidence) memory.Entry {
	t.Helper()

	entry := memory.Entry{ID: id, Scope: "project", Content: content, Version: 1}
	if len(evidence) > 0 {
		data, err := json.Marshal(evidence)
		if err != nil {
			t.Fatal(err)
		}

		entry.Metadata = map[string]json.RawMessage{ingestion.EvidenceKey: data}
	}

	return entry
}

type update struct {
	id       string
	version  uint64
	evidence []ingestion.Evidence
}

func updated(t *testing.T, memories *fakeMemory) []update {
	t.Helper()

	updates := make([]update, len(memories.updates))
	for position, entry := range memories.updates {
		var evidence []ingestion.Evidence
		if err := json.Unmarshal(entry.Metadata[ingestion.EvidenceKey], &evidence); err != nil {
			t.Fatal(err)
		}

		updates[position] = update{id: entry.ID, version: entry.Version, evidence: evidence}
	}

	return updates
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
	stored    map[string]memory.Entry
	similar   map[string][]string
	queries   []retrieval.Query
	entries   []memory.Entry
	updates   []memory.Entry
	deleted   []string
	searchErr error
	createErr error
	getErr    error
	listErr   error
	updateErr error
	deleteErr error
}

func newFakeMemory(entries ...memory.Entry) *fakeMemory {
	stored := make(map[string]memory.Entry, len(entries))
	for _, entry := range entries {
		stored[entry.ID] = entry
	}

	return &fakeMemory{stored: stored}
}

func (m *fakeMemory) Search(_ context.Context, text string, options ...retrieval.QueryOption) ([]memory.SearchResult, error) {
	m.queries = append(m.queries, retrieval.NewQuery(text, options...))
	if m.searchErr != nil {
		return nil, m.searchErr
	}

	var results []memory.SearchResult
	for _, id := range m.similar[text] {
		if entry, found := m.stored[id]; found {
			results = append(results, memory.SearchResult{Entry: entry, Score: 1})
		}
	}

	return results, nil
}

func (m *fakeMemory) Get(_ context.Context, id string) (memory.Entry, error) {
	if m.getErr != nil {
		return memory.Entry{}, m.getErr
	}

	return m.stored[id], nil
}

func (m *fakeMemory) Metadata(entry memory.Entry) *metadata.Store {
	id, version := entry.ID, entry.Version

	return metadata.NewStore(entry.Metadata, func(_ context.Context, previous, next metadata.Values) error {
		if m.updateErr != nil {
			return m.updateErr
		}

		current := m.stored[id]
		if current.Version != version || !current.Metadata.Equal(previous) {
			return memory.ErrConflict
		}

		current.Metadata = next.Clone()
		m.stored[id] = current
		m.updates = append(m.updates, current)

		return nil
	})
}

func (m *fakeMemory) List(_ context.Context, filter memory.Filter) (memory.Page, error) {
	if m.listErr != nil {
		return memory.Page{}, m.listErr
	}

	limit := cmp.Or(filter.Limit, 2)

	var page memory.Page

	for _, id := range slices.Sorted(maps.Keys(m.stored)) {
		if entry := m.stored[id]; id > filter.AfterID && slices.Contains(filter.Scopes, entry.Scope) {
			if len(page.Entries) == limit {
				page.NextID = page.Entries[limit-1].ID

				break
			}

			page.Entries = append(page.Entries, entry)
		}
	}

	return page, nil
}

func (m *fakeMemory) Delete(_ context.Context, id string, expectedVersion uint64, expected ...metadata.Values) error {
	if m.deleteErr != nil {
		return m.deleteErr
	}

	if m.stored[id].Version != expectedVersion || !m.stored[id].Metadata.Equal(expected[0]) {
		return memory.ErrConflict
	}

	delete(m.stored, id)
	m.deleted = append(m.deleted, id)

	return nil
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
	wait    <-chan struct{}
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
	if reply.wait != nil {
		<-reply.wait
	}

	return reply.content, reply.err
}
