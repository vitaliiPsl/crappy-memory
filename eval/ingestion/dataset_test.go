package main

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestBundledDataset(t *testing.T) {
	t.Parallel()

	corpus, err := loadDataset(defaultDataset)
	if err != nil {
		t.Fatal(err)
	}

	facts := 0
	for _, scenario := range corpus.Scenarios {
		facts += len(scenario.Facts)
	}

	if len(corpus.Scenarios) != 9 || facts != 53 {
		t.Fatalf("unexpected dataset size: %d scenarios, %d facts", len(corpus.Scenarios), facts)
	}
}

func TestLoadDatasetRejectsInvalidScenarios(t *testing.T) {
	t.Parallel()

	steps := []step{{Document: "notes.md", Content: "Refunds are allowed within 90 days."}}
	refunds := fact{ID: "refunds", Match: [][]string{{"refund"}}, Quote: "within 90 days"}

	for _, test := range []struct {
		name     string
		scenario scenario
	}{
		{name: "missing scope", scenario: scenario{ID: "s", Steps: steps, Facts: []fact{refunds}}},
		{name: "no steps", scenario: scenario{ID: "s", Scope: "project", Facts: []fact{refunds}}},
		{name: "no facts", scenario: scenario{ID: "s", Scope: "project", Steps: steps}},
		{name: "blank step", scenario: scenario{ID: "s", Scope: "project", Steps: []step{{Document: "notes.md", Content: " "}}, Facts: []fact{refunds}}},
		{name: "delete before create", scenario: scenario{ID: "s", Scope: "project", Steps: append([]step{{Document: "other.md", Delete: true}}, steps...), Facts: []fact{refunds}}},
		{name: "delete with content", scenario: scenario{ID: "s", Scope: "project", Steps: append(slices.Clone(steps), step{Document: "notes.md", Content: "Gone.", Delete: true}), Facts: []fact{refunds}}},
		{name: "duplicate fact", scenario: scenario{ID: "s", Scope: "project", Steps: steps, Facts: []fact{refunds}, Outdated: []fact{{ID: "refunds", Match: [][]string{{"finance"}}}}}},
		{name: "empty match group", scenario: scenario{ID: "s", Scope: "project", Steps: steps, Facts: []fact{{ID: "refunds", Match: [][]string{{}}, Quote: "within 90 days"}}}},
		{name: "blank alternative", scenario: scenario{ID: "s", Scope: "project", Steps: steps, Facts: []fact{{ID: "refunds", Match: [][]string{{"refund", " "}}, Quote: "within 90 days"}}}},
		{name: "quote outside steps", scenario: scenario{ID: "s", Scope: "project", Steps: steps, Facts: []fact{{ID: "refunds", Match: [][]string{{"refund"}}, Quote: "within 60 days"}}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			data, err := json.Marshal(dataset{Scenarios: []scenario{test.scenario}})
			if err != nil {
				t.Fatal(err)
			}

			if _, err := loadDataset(data); err == nil {
				t.Fatal("invalid dataset accepted")
			}
		})
	}

	valid := scenario{ID: "s", Scope: "project", Steps: steps, Facts: []fact{refunds}}

	data, err := json.Marshal(dataset{Scenarios: []scenario{valid, valid}})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := loadDataset(data); err == nil {
		t.Fatal("duplicate scenarios accepted")
	}
}

func TestFactMatchesEveryGroupIgnoringCase(t *testing.T) {
	t.Parallel()

	window := fact{Match: [][]string{{"refund"}, {"within 90 days", "90-day"}}}

	for _, test := range []struct {
		content string
		want    bool
	}{
		{content: "Refunds are allowed within 90 days of the charge.", want: true},
		{content: "REFUNDS have a 90-day window.", want: true},
		{content: "Refunds older than 90 days need CFO approval."},
		{content: "Payments settle within 90 days."},
	} {
		if got := window.matches(test.content); got != test.want {
			t.Errorf("matches(%q) = %v, want %v", test.content, got, test.want)
		}
	}
}
