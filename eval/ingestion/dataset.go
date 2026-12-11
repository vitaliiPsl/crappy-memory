package main

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

//go:embed testdata/ingestion.json
var defaultDataset []byte

type dataset struct {
	Scenarios []scenario `json:"scenarios"`
}

type scenario struct {
	ID       string `json:"id"`
	Scope    string `json:"scope"`
	Steps    []step `json:"steps"`
	Facts    []fact `json:"facts"`
	Outdated []fact `json:"outdated,omitempty"`
}

type step struct {
	Document string `json:"document"`
	Content  string `json:"content,omitempty"`
	Delete   bool   `json:"delete,omitempty"`
}

type fact struct {
	ID    string     `json:"id"`
	Match [][]string `json:"match"`
	Quote string     `json:"quote,omitempty"`
}

func (f fact) matches(content string) bool {
	content = strings.ToLower(content)

	for _, alternatives := range f.Match {
		if !slices.ContainsFunc(alternatives, func(alternative string) bool { return strings.Contains(content, strings.ToLower(alternative)) }) {
			return false
		}
	}

	return true
}

func loadDataset(data []byte) (dataset, error) {
	var corpus dataset
	if err := json.Unmarshal(data, &corpus); err != nil {
		return dataset{}, err
	}

	if len(corpus.Scenarios) == 0 {
		return dataset{}, errors.New("dataset requires scenarios")
	}

	scenarios := make(map[string]bool, len(corpus.Scenarios))
	for _, scenario := range corpus.Scenarios {
		if scenarios[scenario.ID] {
			return dataset{}, fmt.Errorf("duplicate scenario %q", scenario.ID)
		}

		if err := validateScenario(scenario); err != nil {
			return dataset{}, err
		}

		scenarios[scenario.ID] = true
	}

	return corpus, nil
}

func validateScenario(scenario scenario) error {
	if strings.TrimSpace(scenario.ID) == "" || strings.TrimSpace(scenario.Scope) == "" || len(scenario.Steps) == 0 || len(scenario.Facts) == 0 {
		return errors.New("dataset scenarios require an ID, scope, steps, and facts")
	}

	documents := make(map[string]bool)
	for _, step := range scenario.Steps {
		switch {
		case strings.TrimSpace(step.Document) == "":
			return fmt.Errorf("scenario %q has a step without a document", scenario.ID)
		case step.Delete && (step.Content != "" || !documents[step.Document]):
			return fmt.Errorf("scenario %q deletes %q with content or before creating it", scenario.ID, step.Document)
		case !step.Delete && strings.TrimSpace(step.Content) == "":
			return fmt.Errorf("scenario %q writes %q without content", scenario.ID, step.Document)
		}

		documents[step.Document] = !step.Delete
	}

	facts := make(map[string]bool, len(scenario.Facts)+len(scenario.Outdated))
	for _, fact := range slices.Concat(scenario.Facts, scenario.Outdated) {
		if strings.TrimSpace(fact.ID) == "" || facts[fact.ID] || len(fact.Match) == 0 {
			return fmt.Errorf("scenario %q has a fact without a unique ID or match", scenario.ID)
		}

		for _, alternatives := range fact.Match {
			if len(alternatives) == 0 || slices.ContainsFunc(alternatives, func(alternative string) bool { return strings.TrimSpace(alternative) == "" }) {
				return fmt.Errorf("scenario %q fact %q has an empty match group", scenario.ID, fact.ID)
			}
		}

		facts[fact.ID] = true
	}

	for _, fact := range scenario.Facts {
		if strings.TrimSpace(fact.Quote) == "" || !slices.ContainsFunc(scenario.Steps, func(step step) bool { return strings.Contains(step.Content, fact.Quote) }) {
			return fmt.Errorf("scenario %q fact %q quotes text that no step contains", scenario.ID, fact.ID)
		}
	}

	return nil
}
