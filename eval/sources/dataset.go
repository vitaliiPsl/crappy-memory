package main

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

//go:embed testdata/sources.json
var defaultDataset []byte

type dataset struct {
	Documents []document `json:"documents"`
	Queries   []query    `json:"queries"`
}

type document struct {
	ID      string `json:"id"`
	Scope   string `json:"scope"`
	Content string `json:"content"`
}

type query struct {
	ID       string    `json:"id"`
	Text     string    `json:"text"`
	Scopes   []string  `json:"scopes"`
	Relevant []passage `json:"relevant"`
}

type passage struct {
	Document string `json:"document"`
	Quote    string `json:"quote"`
}

func loadDataset(data []byte) (dataset, error) {
	var corpus dataset
	if err := json.Unmarshal(data, &corpus); err != nil {
		return dataset{}, err
	}

	if len(corpus.Documents) == 0 || len(corpus.Queries) == 0 {
		return dataset{}, errors.New("dataset requires documents and queries")
	}

	documents := make(map[string]document, len(corpus.Documents))
	for _, document := range corpus.Documents {
		if strings.TrimSpace(document.ID) == "" || strings.TrimSpace(document.Scope) == "" || strings.TrimSpace(document.Content) == "" {
			return dataset{}, errors.New("dataset documents require an ID, scope, and content")
		}

		if _, exists := documents[document.ID]; exists {
			return dataset{}, fmt.Errorf("duplicate document %q", document.ID)
		}

		documents[document.ID] = document
	}

	queries := make(map[string]bool, len(corpus.Queries))
	for _, query := range corpus.Queries {
		if queries[query.ID] {
			return dataset{}, fmt.Errorf("duplicate query %q", query.ID)
		}

		if err := validateQuery(query, documents); err != nil {
			return dataset{}, err
		}

		queries[query.ID] = true
	}

	return corpus, nil
}

func validateQuery(query query, documents map[string]document) error {
	if strings.TrimSpace(query.ID) == "" || strings.TrimSpace(query.Text) == "" || len(query.Relevant) == 0 {
		return errors.New("dataset queries require an ID, text, and relevant passages")
	}

	for position, relevant := range query.Relevant {
		document, exists := documents[relevant.Document]
		if !exists || strings.TrimSpace(relevant.Quote) == "" || !strings.Contains(document.Content, relevant.Quote) {
			return fmt.Errorf("query %q quotes %q, which is not in document %q", query.ID, relevant.Quote, relevant.Document)
		}

		if slices.Contains(query.Relevant[:position], relevant) {
			return fmt.Errorf("query %q repeats passage %q", query.ID, relevant.Quote)
		}

		if len(query.Scopes) != 0 && !slices.Contains(query.Scopes, document.Scope) {
			return fmt.Errorf("query %q excludes document %q by scope", query.ID, relevant.Document)
		}
	}

	return nil
}
