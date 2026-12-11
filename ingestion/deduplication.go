package ingestion

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/vitaliipsl/crappy-memory/memory"
	"github.com/vitaliipsl/crappy-memory/retrieval"
)

const similarLimit = 3

type factMatch struct {
	fact
	similar     []memory.Entry
	duplicateOf string
}

const judgeInstructions = `You compare new facts with memories an AI agent already holds, so that each piece of knowledge is stored once.

Each new fact is listed with the known memories most similar to it. Similar does not mean the same, and most new facts are not duplicates.
A fact is a duplicate only when one of the known memories listed under it states the same information about the same subject, even in other words.
A fact that is about a different subject, adds a detail, narrows, or contradicts its known memories is not a duplicate.
When unsure, treat the fact as new.

For each duplicate, return its fact number and the number of the known memory that already states it.
Return an empty list when no fact is a duplicate.`

type judgeResult struct {
	Duplicates []judgedDuplicate `json:"duplicates" jsonschema:"Facts already stated by a listed memory"`
}

type judgedDuplicate struct {
	Fact   int `json:"fact" jsonschema:"One-based number of the new fact"`
	Memory int `json:"memory" jsonschema:"One-based number of the matching known memory listed under that fact"`
}

var judgeSchema = func() json.RawMessage {
	schema, err := jsonschema.For[judgeResult](nil)
	if err != nil {
		panic(fmt.Errorf("generate judge schema: %w", err))
	}

	data, err := json.Marshal(schema)
	if err != nil {
		panic(fmt.Errorf("marshal judge schema: %w", err))
	}

	return data
}()

func (i *Ingestor) deduplicateFacts(ctx context.Context, scope string, facts []fact) ([]factMatch, error) {
	matches := make([]factMatch, 0, len(facts))
	
	facts = mergeRepeatedFacts(facts)
	for _, extracted := range facts {
		match, err := i.findSimilarMemories(ctx, scope, extracted)
		if err != nil {
			return nil, err
		}

		matches = append(matches, match)
	}

	if err := i.judgeDuplicates(ctx, matches); err != nil {
		return nil, err
	}

	return matches, nil
}


func (i *Ingestor) findSimilarMemories(ctx context.Context, scope string, extracted fact) (factMatch, error) {
	results, err := i.memory.Search(ctx, extracted.content, retrieval.WithScopes(scope), retrieval.WithLimit(similarLimit))
	if err != nil {
		return factMatch{}, fmt.Errorf("search similar memories: %w", err)
	}
	
	match := factMatch{fact: extracted}
	for _, result := range results {
		match.similar = append(match.similar, result.Entry)
	}
	
	return match, nil
}

func (i *Ingestor) judgeDuplicates(ctx context.Context, matches []factMatch) error {
	var judged []int
	
	for position, match := range matches {
		if len(match.similar) > 0 {
			judged = append(judged, position)
		}
	}
	
	if len(judged) == 0 {
		return nil
	}
	
	response, err := i.model.Generate(ctx, judgeInstructions, judgePrompt(matches, judged), judgeSchema)
	if err != nil {
		return fmt.Errorf("deduplicate facts: %w", err)
	}
	
	var result judgeResult
	if err := json.Unmarshal([]byte(response), &result); err != nil {
		return fmt.Errorf("decode duplicate facts: %w", err)
	}
	
	for _, duplicate := range result.Duplicates {
		if duplicate.Fact < 1 || duplicate.Fact > len(judged) {
			continue
		}
		
		match := &matches[judged[duplicate.Fact-1]]
		if duplicate.Memory >= 1 && duplicate.Memory <= len(match.similar) {
			match.duplicateOf = match.similar[duplicate.Memory-1].ID
		}
	}
	
	return nil
}

func judgePrompt(matches []factMatch, judged []int) string {
	var builder strings.Builder
	
	builder.WriteString("New facts:\n")
	
	for number, position := range judged {
		fmt.Fprintf(&builder, "\n[%d] %s\n    Known:\n", number+1, matches[position].content)
		
		for index, similar := range matches[position].similar {
			fmt.Fprintf(&builder, "    [%d] %s\n", index+1, similar.Content)
		}
	}
	
	return builder.String()
}

func mergeRepeatedFacts(facts []fact) []fact {
	merged := make([]fact, 0, len(facts))

	for _, extracted := range facts {
		earlier := slices.IndexFunc(merged, func(kept fact) bool { return sameContent(kept, extracted) })
		if earlier < 0 {
			merged = append(merged, extracted)

			continue
		}

		merged[earlier].quotes = appendUniqueQuotes(merged[earlier].quotes, extracted.quotes)
	}

	return merged
}

func sameContent(a, b fact) bool {
	return normalizeForMatching(a.content) == normalizeForMatching(b.content)
}
