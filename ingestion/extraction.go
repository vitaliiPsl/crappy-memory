package ingestion

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/vitaliipsl/crappy-memory/source"
)

const extractionInstructions = `You extract durable knowledge from source passages for an AI agent's long-term memory.

Return facts that will help later: decisions, rules, procedures, preferences, constraints, and other information that stays true beyond these passages.

Each fact must:
- be self-contained and understandable without the passages, naming what it is about
- state one coherent piece of information
- be supported by the quotes in its "quotes" field

Quote the sentences that state each fact, copied word for word from the passages.
Take facts only from NEW passages. CONTEXT passages are there to help you understand them; quote one only when a fact also depends on it.
Write facts as plain sentences, without passage numbers or citations.
Skip greetings, filler, speculation, and details that only matter inside these passages.
Return an empty list when nothing is worth remembering.`

var extractionSchema = json.RawMessage(`{
	"type": "object",
	"properties": {
		"facts": {
			"type": "array",
			"items": {
				"type": "object",
				"properties": {
					"content": {"type": "string"},
					"quotes": {"type": "array", "items": {"type": "string"}}
				},
				"required": ["content", "quotes"]
			}
		}
	},
	"required": ["facts"]
}`)

func (i *Ingestor) extract(ctx context.Context, document source.Document, passages, window []source.Chunk) ([]fact, error) {
	request, err := extractionPrompt(document, passages, window)
	if err != nil {
		return nil, err
	}

	response, err := i.model.Generate(ctx, extractionInstructions, request, extractionSchema)
	if err != nil {
		return nil, fmt.Errorf("extract facts: %w", err)
	}

	var result struct {
		Facts []struct {
			Content string   `json:"content"`
			Quotes  []string `json:"quotes"`
		} `json:"facts"`
	}
	if err := json.Unmarshal([]byte(response), &result); err != nil {
		return nil, fmt.Errorf("decode extracted facts: %w", err)
	}

	facts := make([]fact, 0, len(result.Facts))
	for _, extracted := range result.Facts {
		quotes, quotesWindow := verified(passages, window, extracted.Quotes)
		if strings.TrimSpace(extracted.Content) != "" && quotesWindow {
			facts = append(facts, fact{content: extracted.Content, quotes: quotes})
		}
	}

	return facts, nil
}

func extractionPrompt(document source.Document, passages, window []source.Chunk) (string, error) {
	var builder strings.Builder

	if len(document.Metadata) > 0 {
		metadata, err := json.Marshal(document.Metadata)
		if err != nil {
			return "", fmt.Errorf("encode document metadata: %w", err)
		}

		fmt.Fprintf(&builder, "Document metadata: %s\n\n", metadata)
	}

	builder.WriteString("Passages:\n")

	for position, chunk := range passages {
		label := "CONTEXT"
		if slices.Contains(window, chunk) {
			label = "NEW"
		}

		fmt.Fprintf(&builder, "\n[%d] %s\n%s\n", position+1, label, chunk.Content)
	}

	return builder.String(), nil
}

func verified(passages, window []source.Chunk, quotes []string) ([]string, bool) {
	var (
		found        []string
		quotesWindow bool
	)

	for _, quote := range quotes {
		if slices.Contains(found, quote) || !slices.ContainsFunc(passages, func(chunk source.Chunk) bool { return contains(chunk.Content, quote) }) {
			continue
		}

		found = append(found, quote)
		quotesWindow = quotesWindow || slices.ContainsFunc(window, func(chunk source.Chunk) bool { return contains(chunk.Content, quote) })
	}

	return found, quotesWindow
}

func contains(text, quote string) bool {
	quote = normalize(quote)

	return quote != "" && strings.Contains(normalize(text), quote)
}

func normalize(text string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.ReplaceAll(text, "`", "")), " "))
}
