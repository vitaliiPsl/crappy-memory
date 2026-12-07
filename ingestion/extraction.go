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

func (i *Ingestor) extract(ctx context.Context, document source.Document, window []source.Chunk) ([]fact, error) {
	request, err := extractionPrompt(document, window)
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
		chunkIDs := cited(window, extracted.Passages)
		if strings.TrimSpace(extracted.Content) != "" && len(chunkIDs) > 0 {
			facts = append(facts, fact{content: extracted.Content, chunkIDs: chunkIDs})
		}
	}

	return facts, nil
}

func extractionPrompt(document source.Document, window []source.Chunk) (string, error) {
	var builder strings.Builder

	if len(document.Metadata) > 0 {
		metadata, err := json.Marshal(document.Metadata)
		if err != nil {
			return "", fmt.Errorf("encode document metadata: %w", err)
		}

		fmt.Fprintf(&builder, "Document metadata: %s\n\n", metadata)
	}

	builder.WriteString("Passages:\n")

	for position, chunk := range window {
		header := fmt.Sprintf("[%d]", position+1)
		if chunk.Location != "" {
			header += " " + chunk.Location
		}

		fmt.Fprintf(&builder, "\n%s\n%s\n", header, chunk.Content)
	}

	return builder.String(), nil
}

func cited(window []source.Chunk, passages []int) []string {
	var ids []string

	for _, passage := range passages {
		if passage < 1 || passage > len(window) {
			continue
		}

		if id := window[passage-1].ID; !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}

	return ids
}
