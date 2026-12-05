package ingestion

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/vitaliipsl/crappy-memory/memory"
	"github.com/vitaliipsl/crappy-memory/source"
)

const instructions = `You extract durable knowledge from source passages for an AI agent's long-term memory.

Return facts that will help later: decisions, rules, procedures, preferences, constraints, and other information that stays true beyond these passages.

Each fact must:
- be self-contained and understandable without the passages, naming what it is about
- state one coherent piece of information
- be supported by the passages listed in its "passages" field
- add something the known memories do not already say, even in other words

Write facts as plain sentences, without passage numbers or citations.
Skip greetings, filler, speculation, and details that only matter inside these passages.
Return an empty list when nothing is worth remembering.`

var schema = json.RawMessage(`{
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

type fact struct {
	Content  string `json:"content"`
	Passages []int  `json:"passages"`
}

func prompt(document source.Document, window []source.Chunk, related []memory.SearchResult) (string, error) {
	var builder strings.Builder

	if len(document.Metadata) > 0 {
		metadata, err := json.Marshal(document.Metadata)
		if err != nil {
			return "", fmt.Errorf("encode document metadata: %w", err)
		}

		fmt.Fprintf(&builder, "Document metadata: %s\n\n", metadata)
	}

	builder.WriteString("Known memories:\n")

	if len(related) == 0 {
		builder.WriteString("(none)\n")
	}

	for _, result := range related {
		fmt.Fprintf(&builder, "- %s\n", result.Entry.Content)
	}

	builder.WriteString("\nPassages:\n")

	for position, chunk := range window {
		header := fmt.Sprintf("[%d]", position+1)
		if chunk.Location != "" {
			header += " " + chunk.Location
		}

		fmt.Fprintf(&builder, "\n%s\n%s\n", header, chunk.Content)
	}

	return builder.String(), nil
}

func decode(response string) ([]fact, error) {
	var result struct {
		Facts []fact `json:"facts"`
	}
	if err := json.Unmarshal([]byte(response), &result); err != nil {
		return nil, fmt.Errorf("decode extracted facts: %w", err)
	}

	return result.Facts, nil
}
