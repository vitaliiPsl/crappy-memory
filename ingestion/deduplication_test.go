package ingestion_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/vitaliipsl/crappy-memory/ingestion"
	"github.com/vitaliipsl/crappy-memory/source"
)

func TestDeduplicationUsesModelForIdenticalFacts(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name        string
		judgment    string
		wantNew     bool
		wantUpdates int
	}{
		{name: "duplicate", judgment: `{"duplicates":[{"fact":1,"memory":1}]}`, wantUpdates: 1},
		{name: "new", judgment: `{"duplicates":[]}`, wantNew: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			memories := newFakeMemory(stored(t, "backup", "Backups run daily.", quoted("runbook", "Backups run daily.")...))
			memories.similar = map[string][]string{"Backups run daily.": {"backup"}}
			model := newFakeModel(
				`{"facts":[{"content":"Backups run daily.","quotes":["Backups run daily."]}]}`,
				test.judgment,
			)
			chunks := []source.Chunk{{ID: "a", Content: "Backups run daily."}}

			if err := newIngestor(t, memories, model).Ingest(t.Context(), source.Document{ID: "notes", Scope: "project"}, chunks, chunks); err != nil {
				t.Fatal(err)
			}

			if len(model.calls) != 2 || model.calls[1].prompt != "New facts:\n\n[1] Backups run daily.\n    Known:\n    [1] Backups run daily.\n" {
				t.Fatalf("model calls = %+v, want identical text sent to the duplicate judge", model.calls)
			}

			if test.wantNew {
				assertRemembered(t, memories, []remembered{{scope: "project", content: "Backups run daily.", evidence: quoted("notes", "Backups run daily.")}})
			} else {
				assertRemembered(t, memories, []remembered{})
			}

			if len(memories.updates) != test.wantUpdates {
				t.Fatalf("evidence updates = %d, want %d", len(memories.updates), test.wantUpdates)
			}
		})
	}
}

func TestDeduplicationKeepsRemainingSupportAfterRemovingRepeatedPassage(t *testing.T) {
	t.Parallel()

	memories := newFakeMemory(stored(t, "backup", "Backups run daily.", quoted("notes", "Backups run every day.")...))
	memories.similar = map[string][]string{"Backups run daily.": {"backup"}}
	model := newFakeModel(
		`{"facts":[
			{"content":"Backups run daily.","quotes":["Backups run every day."]},
			{"content":"Backups run daily.","quotes":["Daily backups are required."]}
		]}`,
		`{"duplicates":[{"fact":1,"memory":1}]}`,
	)
	chunks := []source.Chunk{
		{ID: "a", Content: "Backups run every day."},
		{ID: "b", Position: 1, Content: "Daily backups are required."},
	}
	document := source.Document{ID: "notes", Scope: "project", Version: 1}

	ingestor := newIngestor(t, memories, model)
	if err := ingestor.Ingest(t.Context(), document, chunks, chunks); err != nil {
		t.Fatal(err)
	}

	if got := queried(memories); !slices.Equal(got, []string{"Backups run daily."}) {
		t.Fatalf("similar memory queries = %q, want the repeated fact searched once", got)
	}

	want := []update{{id: "backup", version: 1, evidence: []ingestion.Evidence{
		{DocumentID: "notes", Quotes: []string{"Backups run every day."}},
		{DocumentID: "notes", Quotes: []string{"Daily backups are required."}},
	}}}
	if got := updated(t, memories); !reflect.DeepEqual(got, want) {
		t.Fatalf("updates = %+v, want %+v", got, want)
	}

	document.Version++
	if err := ingestor.Ingest(t.Context(), document, chunks[1:], nil); err != nil {
		t.Fatal(err)
	}

	entry, found := memories.stored["backup"]
	if !found {
		t.Fatal("memory was deleted while a supporting passage remained")
	}

	var evidence []ingestion.Evidence
	if err := json.Unmarshal(entry.Metadata[ingestion.EvidenceKey], &evidence); err != nil {
		t.Fatal(err)
	}

	if want := quoted("notes", "Daily backups are required."); !reflect.DeepEqual(evidence, want) {
		t.Fatalf("evidence = %+v, want %+v", evidence, want)
	}
}

func TestDeduplicationMergesRepeatedFactsIntoOneEntry(t *testing.T) {
	t.Parallel()

	memories := newFakeMemory()
	model := newFakeModel(`{"facts":[
		{"content":"Backups run daily.","quotes":["Backups run every day."]},
		{"content":"backups  run DAILY.","quotes":["Daily backups are required."]},
		{"content":"Backups run daily.","quotes":["Backups run every day."]}
	]}`)
	chunks := []source.Chunk{
		{ID: "a", Content: "Backups run every day."},
		{ID: "b", Position: 1, Content: "Daily backups are required."},
	}

	if err := newIngestor(t, memories, model).Ingest(t.Context(), source.Document{ID: "notes", Scope: "project"}, chunks, chunks); err != nil {
		t.Fatal(err)
	}

	assertRemembered(t, memories, []remembered{
		{scope: "project", content: "Backups run daily.", evidence: []ingestion.Evidence{
			{DocumentID: "notes", Quotes: []string{"Backups run every day."}},
			{DocumentID: "notes", Quotes: []string{"Daily backups are required."}},
		}},
	})
}
