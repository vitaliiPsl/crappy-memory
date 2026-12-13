package ingestion_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/vitaliipsl/crappy-memory/source"
)

func TestExtractionRequiresQuoteFromAddedPassage(t *testing.T) {
	t.Parallel()

	const (
		contextQuote = "Atlas is our payments service."
		newQuote     = "Refund requests are accepted within 90 days."
		content      = "Atlas accepts refund requests within 90 days."
	)

	for _, test := range []struct {
		name       string
		quotes     []string
		wantQuotes []string
	}{
		{name: "context only", quotes: []string{contextQuote}},
		{name: "invented new quote", quotes: []string{contextQuote, "Refund requests are accepted within 60 days."}},
		{name: "invented context", quotes: []string{newQuote, "Hermes is our payments service."}},
		{name: "blank context", quotes: []string{newQuote, " "}},
		{name: "new passage", quotes: []string{newQuote}, wantQuotes: []string{newQuote}},
		{name: "new and context", quotes: []string{contextQuote, newQuote}, wantQuotes: []string{contextQuote, newQuote}},
		{name: "repeated quotes", quotes: []string{newQuote, newQuote, contextQuote, contextQuote}, wantQuotes: []string{newQuote, contextQuote}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			response, err := json.Marshal(map[string]any{
				"facts": []map[string]any{{"content": content, "quotes": test.quotes}},
			})
			if err != nil {
				t.Fatal(err)
			}

			memories := newFakeMemory()
			model := newFakeModel(string(response))
			chunks := []source.Chunk{
				{ID: "context", Content: contextQuote},
				{ID: "new", Position: 1, Content: newQuote},
			}

			if err := newIngestor(t, memories, model).Ingest(t.Context(), source.Document{ID: "notes", Scope: "project"}, chunks, chunks[1:]); err != nil {
				t.Fatal(err)
			}

			want := []remembered{}
			if len(test.wantQuotes) > 0 {
				want = append(want, remembered{scope: "project", content: content, evidence: quoted("notes", test.wantQuotes...)})
			}

			assertRemembered(t, memories, want)

			if len(memories.queries) != len(want) {
				t.Fatalf("similar memory queries = %d, want %d accepted facts", len(memories.queries), len(want))
			}

			if len(model.calls) != 1 || model.calls[0].prompt != "Passages:\n\n[1] CONTEXT\n"+contextQuote+"\n\n[2] NEW\n"+newQuote+"\n" {
				t.Fatalf("model calls = %+v, want one extraction with labeled new and context passages", model.calls)
			}
		})
	}
}

func TestExtractionPropagatesModelAndResponseErrors(t *testing.T) {
	t.Parallel()

	failure := errors.New("model unavailable")

	for _, test := range []struct {
		name      string
		response  string
		failure   error
		wantError string
	}{
		{name: "model failure", failure: failure, wantError: "extract facts: model unavailable"},
		{name: "invalid JSON", response: "not json", wantError: "decode extracted facts"},
		{name: "invalid fact shape", response: `{"facts":[{"content":42,"quotes":["First."]}]}`, wantError: "decode extracted facts"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			memories := newFakeMemory()
			model := newFakeModel(test.response)
			model.replies[0].err = test.failure
			chunks := []source.Chunk{{ID: "a", Content: "First."}}

			err := newIngestor(t, memories, model).Ingest(t.Context(), source.Document{ID: "notes", Scope: "project"}, chunks, chunks)
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("Ingest() error = %v, want %q", err, test.wantError)
			}

			if test.failure != nil && !errors.Is(err, test.failure) {
				t.Fatalf("Ingest() error = %v, want wrapped model failure %v", err, test.failure)
			}

			if len(model.calls) != 1 || len(memories.queries) != 0 || len(memories.entries) != 0 {
				t.Fatalf("model calls = %d, memory queries = %d, entries = %d, want extraction to stop ingestion", len(model.calls), len(memories.queries), len(memories.entries))
			}
		})
	}
}

func TestExtractionRequiresEveryQuoteInPassages(t *testing.T) {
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
		{scope: "project", content: "Reformatted.", evidence: quoted("notes", "deploy with make deploy  FROM MAIN.")},
	})

	if prompt := model.calls[0].prompt; prompt != "Passages:\n\n[1] NEW\nFirst.\n\n[2] NEW\nDeploy with `make deploy`\nfrom main.\n" {
		t.Fatalf("prompt without metadata = %q", prompt)
	}
}
