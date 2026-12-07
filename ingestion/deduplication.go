package ingestion

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/vitaliipsl/crappy-memory/retrieval"
)

const knownLimit = 3

const deduplicationInstructions = `You compare new facts with memories an AI agent already holds, so that each piece of knowledge is stored once.

Each new fact is listed with the known memories most similar to it. Similar does not mean the same, and most new facts are not duplicates.
A fact is a duplicate only when one of the known memories listed under it states the same information about the same subject, even in other words.
A fact that is about a different subject, adds a detail, narrows, or contradicts its known memories is not a duplicate.
When unsure, treat the fact as new.

For each duplicate, return its fact number and the number of the known memory that already states it.
Return an empty list when no fact is a duplicate.`

var deduplicationSchema = json.RawMessage(`{
	"type": "object",
	"properties": {
		"duplicates": {
			"type": "array",
			"items": {
				"type": "object",
				"properties": {
					"fact": {"type": "integer"},
					"memory": {"type": "integer"}
				},
				"required": ["fact", "memory"]
			}
		}
	},
	"required": ["duplicates"]
}`)

func (i *Ingestor) deduplicate(ctx context.Context, scope string, facts []fact) ([]fact, error) {
	unique := make([]fact, 0, len(facts))

	for _, extracted := range facts {
		if slices.ContainsFunc(unique, func(earlier fact) bool { return same(earlier.content, extracted.content) }) {
			continue
		}

		results, err := i.memory.Search(ctx, extracted.content, retrieval.WithScopes(scope), retrieval.WithLimit(knownLimit))
		if err != nil {
			return nil, fmt.Errorf("search known memories: %w", err)
		}

		for _, result := range results {
			extracted.known = append(extracted.known, result.Entry.Content)
		}

		if !slices.ContainsFunc(extracted.known, func(known string) bool { return same(known, extracted.content) }) {
			unique = append(unique, extracted)
		}
	}

	duplicates, err := i.compare(ctx, unique)
	if err != nil {
		return nil, err
	}

	fresh := make([]fact, 0, len(unique))
	for position, extracted := range unique {
		if !duplicates[position] {
			fresh = append(fresh, extracted)
		}
	}

	return fresh, nil
}

func (i *Ingestor) compare(ctx context.Context, facts []fact) (map[int]bool, error) {
	var compared []int

	for position, extracted := range facts {
		if len(extracted.known) > 0 {
			compared = append(compared, position)
		}
	}

	if len(compared) == 0 {
		return nil, nil
	}

	response, err := i.model.Generate(ctx, deduplicationInstructions, deduplicationPrompt(facts, compared), deduplicationSchema)
	if err != nil {
		return nil, fmt.Errorf("deduplicate facts: %w", err)
	}

	var result struct {
		Duplicates []struct {
			Fact   int `json:"fact"`
			Memory int `json:"memory"`
		} `json:"duplicates"`
	}
	if err := json.Unmarshal([]byte(response), &result); err != nil {
		return nil, fmt.Errorf("decode duplicate facts: %w", err)
	}

	duplicates := make(map[int]bool, len(result.Duplicates))
	for _, duplicate := range result.Duplicates {
		if duplicate.Fact < 1 || duplicate.Fact > len(compared) {
			continue
		}

		position := compared[duplicate.Fact-1]
		if duplicate.Memory >= 1 && duplicate.Memory <= len(facts[position].known) {
			duplicates[position] = true
		}
	}

	return duplicates, nil
}

func deduplicationPrompt(facts []fact, compared []int) string {
	var builder strings.Builder

	builder.WriteString("New facts:\n")

	for number, position := range compared {
		fmt.Fprintf(&builder, "\n[%d] %s\n    Known:\n", number+1, facts[position].content)

		for index, known := range facts[position].known {
			fmt.Fprintf(&builder, "    [%d] %s\n", index+1, known)
		}
	}

	return builder.String()
}

func same(a, b string) bool {
	return strings.EqualFold(strings.Join(strings.Fields(a), " "), strings.Join(strings.Fields(b), " "))
}
