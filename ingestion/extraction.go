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
- be supported by the passages listed in its "passages" field

Take facts only from NEW passages. CONTEXT passages are there to help you understand them; cite one only when a fact also depends on it.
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
					"passages": {"type": "array", "items": {"type": "integer"}}
				},
				"required": ["content", "passages"]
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
			Content  string `json:"content"`
			Passages []int  `json:"passages"`
		} `json:"facts"`
	}
	if err := json.Unmarshal([]byte(response), &result); err != nil {
		return nil, fmt.Errorf("decode extracted facts: %w", err)
	}

	facts := make([]fact, 0, len(result.Facts))
	for _, extracted := range result.Facts {
		chunkIDs, citesWindow := cited(passages, window, extracted.Passages)
		if strings.TrimSpace(extracted.Content) != "" && citesWindow {
			facts = append(facts, fact{content: extracted.Content, chunkIDs: chunkIDs})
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

func cited(passages, window []source.Chunk, numbers []int) ([]string, bool) {
	var (
		ids         []string
		citesWindow bool
	)

	for _, number := range numbers {
		if number < 1 || number > len(passages) {
			continue
		}

		chunk := passages[number-1]
		citesWindow = citesWindow || slices.Contains(window, chunk)

		if !slices.Contains(ids, chunk.ID) {
			ids = append(ids, chunk.ID)
		}
	}

	return ids, citesWindow
}
