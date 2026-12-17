package main

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/vitaliipsl/crappy-memory/ingestion"
	"github.com/vitaliipsl/crappy-memory/memory"
)

func TestScore(t *testing.T) {
	t.Parallel()

	scenario := scenario{
		ID: "payments",
		Facts: []fact{
			{ID: "refund-window", Match: [][]string{{"refund"}, {"90 days"}}, Quote: "within 90 days"},
			{ID: "payout-schedule", Match: [][]string{{"payout"}, {"monday"}}, Quote: "every Monday"},
			{ID: "minor-units", Match: [][]string{{"minor unit"}}, Quote: "minor units"},
		},
		Outdated: []fact{{ID: "old-refunds-finance", Match: [][]string{{"refund"}, {"finance"}}}},
	}

	contents := map[string]string{
		"readme":  "Refunds are allowed within 90 days.\n\nOlder ones go through the finance team.",
		"runbook": "Payouts run every `Monday`.",
	}

	entries := []memory.Entry{
		entry(t, "Refunds are permitted within 90 days.", "readme", "Refunds are allowed within 90 days."),
		entry(t, "Customers can be refunded for 90 days.", "deleted", "refunded within 90 days"),
		entry(t, "Payouts happen on Mondays.", "runbook", "payouts run every  monday."),
		entry(t, "Refunds after 90 days go through finance.", "readme", "Older ones go through the finance team."),
		entry(t, "Thanks for reading.", "readme", "Thanks for reading."),
	}

	result, err := score(scenario, entries, contents)
	if err != nil {
		t.Fatal(err)
	}

	want := evaluation{
		Scenario: "payments", Facts: 3, Found: 2, Entries: 5, Relevant: 4, Duplicates: 2, Matches: 4, Supported: 2, Outdated: 1,
		Missed: []string{"minor-units"},
		Remembered: []remembered{
			{Content: "Refunds are permitted within 90 days.", Facts: []string{"refund-window"}},
			{Content: "Customers can be refunded for 90 days.", Facts: []string{"refund-window"}},
			{Content: "Payouts happen on Mondays.", Facts: []string{"payout-schedule"}},
			{Content: "Refunds after 90 days go through finance.", Facts: []string{"refund-window"}, Outdated: []string{"old-refunds-finance"}},
			{Content: "Thanks for reading."},
		},
	}
	if !reflect.DeepEqual(result, want) {
		t.Fatalf("score = %+v, want %+v", result, want)
	}
}

func TestSupportedRequiresOneCompleteJustification(t *testing.T) {
	t.Parallel()

	contents := map[string]string{"notes": "Hermes handles payments. It uses PostgreSQL. Atlas runs on PostgreSQL."}

	evidence := []ingestion.Evidence{{DocumentID: "notes", Quotes: []string{"It uses PostgreSQL.", "Atlas handles payments."}}}
	if supported(evidence, contents, "PostgreSQL") {
		t.Fatal("a surviving quote alone counted as complete evidence")
	}

	evidence = append(evidence, ingestion.Evidence{DocumentID: "notes", Quotes: []string{"Atlas runs on PostgreSQL."}})
	if !supported(evidence, contents, "PostgreSQL") {
		t.Fatal("independent evidence was ignored")
	}
}

func TestEvaluateScenarioReplacesFactWhenItsContextChanges(t *testing.T) {
	t.Parallel()

	scenario := scenario{
		ID:    "context-edit",
		Scope: "project:billing",
		Steps: []step{
			{Document: "refunds.md", Content: "Refunds are allowed within 90 days. The period starts at settlement."},
			{Document: "refunds.md", Content: "Refunds are allowed within 60 days. The period starts at settlement."},
		},
		Facts:    []fact{{ID: "current", Match: [][]string{{"60 days"}, {"settlement"}}, Quote: "60 days"}},
		Outdated: []fact{{ID: "previous", Match: [][]string{{"90 days"}}}},
	}

	model := modelFunc(func(prompt string) string {
		if strings.HasPrefix(prompt, "New facts:") {
			return `{"duplicates":[]}`
		}

		if strings.Contains(prompt, "90 days") {
			return `{"facts":[{"content":"Refunds are allowed within 90 days of settlement.","quotes":["Refunds are allowed within 90 days.","The period starts at settlement."]}]}`
		}

		return `{"facts":[{"content":"Refunds are allowed within 60 days of settlement.","quotes":["Refunds are allowed within 60 days.","The period starts at settlement."]}]}`
	})

	result, err := evaluateScenario(t.Context(), scenario, model, searchConfig{}, 300, ingestion.DefaultWindowSize)
	if err != nil {
		t.Fatal(err)
	}

	if result.Found != 1 || result.Entries != 1 || result.Outdated != 0 || result.Supported != 1 || result.Calls != 2 {
		t.Fatalf("evaluation = %+v, want only the 60-day rule after two extractions and no duplicate judgment", result)
	}
}

func TestEvaluateScenarioIngestsEveryStep(t *testing.T) {
	t.Parallel()

	scenario := scenario{
		ID:    "payments",
		Scope: "project:payments",
		Steps: []step{
			{Document: "payments/README.md", Content: "Refunds are allowed within 90 days.\n\nAmounts use minor units.\n\nThanks for reading."},
			{Document: "payments/README.md", Content: "Refunds are allowed within 90 days.\n\nAmounts use minor units.\n\nThanks for reading!"},
		},
		Facts: []fact{
			{ID: "refund-window", Match: [][]string{{"refund"}, {"90 days"}}, Quote: "within 90 days"},
			{ID: "minor-units", Match: [][]string{{"minor unit"}}, Quote: "minor units"},
		},
	}

	model := modelFunc(func(prompt string) string {
		if strings.HasPrefix(prompt, "New facts:") {
			return `{"duplicates":[{"fact":1,"memory":1},{"fact":2,"memory":1}]}`
		}

		return `{"facts":[{"content":"Refunds are allowed within 90 days.","quotes":["Refunds are allowed within 90 days."]},{"content":"Thanks for reading.","quotes":["Thanks for reading"]}]}`
	})

	result, err := evaluateScenario(t.Context(), scenario, model, searchConfig{}, 300, ingestion.DefaultWindowSize)
	if err != nil {
		t.Fatal(err)
	}

	if result.Found != 1 || result.Entries != 2 || result.Relevant != 1 || result.Duplicates != 0 || result.Supported != 1 || result.Calls != 3 || !slices.Equal(result.Missed, []string{"minor-units"}) {
		t.Fatalf("evaluation = %+v, want one found fact from two extraction calls and one duplicate judgment, no stored repeats, and evidence that still holds after the edit", result)
	}
}

func TestEvaluateScenarioDeletesDocuments(t *testing.T) {
	t.Parallel()

	scenario := scenario{
		ID:    "handover",
		Scope: "team:ops",
		Steps: []step{
			{Document: "ops/handover.md", Content: "Pages go to the secondary rotation.\n\nBackups run at 02:00 UTC."},
			{Document: "ops/operations.md", Content: "Backups run at 02:00 UTC."},
			{Document: "ops/handover.md", Delete: true},
		},
		Facts:    []fact{{ID: "backup-time", Match: [][]string{{"backup"}, {"02:00"}}, Quote: "02:00 UTC"}},
		Outdated: []fact{{ID: "secondary-rotation", Match: [][]string{{"secondary"}}}},
	}

	model := modelFunc(func(prompt string) string {
		if strings.HasPrefix(prompt, "New facts:") {
			return `{"duplicates":[{"fact":1,"memory":1}]}`
		}

		if strings.Contains(prompt, "secondary") {
			return `{"facts":[{"content":"Pages go to the secondary rotation.","quotes":["Pages go to the secondary rotation."]},{"content":"Backups run at 02:00 UTC.","quotes":["Backups run at 02:00 UTC."]}]}`
		}

		return `{"facts":[{"content":"Backups run at 02:00 UTC.","quotes":["Backups run at 02:00 UTC."]}]}`
	})

	result, err := evaluateScenario(t.Context(), scenario, model, searchConfig{}, 300, ingestion.DefaultWindowSize)
	if err != nil {
		t.Fatal(err)
	}

	if result.Found != 1 || result.Entries != 1 || result.Outdated != 0 || result.Matches != 1 || result.Supported != 1 || result.Calls != 3 {
		t.Fatalf("evaluation = %+v, want the deleted document's entry removed and the shared fact supported by the remaining document", result)
	}
}

func TestSumAddsCounts(t *testing.T) {
	t.Parallel()

	total := sum([]evaluation{{Facts: 2, Found: 1, Entries: 3, Calls: 2}, {Facts: 4, Found: 4, Entries: 4, Calls: 1}})
	if total.Scenario != "total" || total.Facts != 6 || total.Found != 5 || total.Entries != 7 || total.Calls != 3 {
		t.Fatalf("sum = %+v", total)
	}

	if ratio(1, 0) != 0 || ratio(1, 4) != 0.25 {
		t.Fatal("ratio must be zero without a whole")
	}
}

func entry(t *testing.T, content, documentID string, quotes ...string) memory.Entry {
	t.Helper()

	evidence, err := json.Marshal([]ingestion.Evidence{{DocumentID: documentID, Quotes: quotes}})
	if err != nil {
		t.Fatal(err)
	}

	return memory.Entry{Content: content, Metadata: map[string]json.RawMessage{ingestion.EvidenceKey: evidence}}
}

type modelFunc func(prompt string) string

func (f modelFunc) Generate(_ context.Context, _, prompt string, _ json.RawMessage) (string, error) {
	return f(prompt), nil
}
