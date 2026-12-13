package ingestion

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/vitaliipsl/crappy-memory/source"
)

type fact struct {
	content  string
	evidence []Evidence
}

const extractionInstructions = `You extract durable knowledge from source passages for an AI agent's long-term memory.

Return facts that will help later: decisions, rules, procedures, preferences, constraints, and other information that stays true beyond these passages.

Each fact must:
- be self-contained and understandable without the passages, naming what it is about
- state one coherent piece of information
- be supported by the quotes in its "quotes" field

Copy the smallest set of sentences that together establish the entire fact, word for word.
Include any sentence needed to identify the subject or establish a condition, number, or time period.
Each set must quote at least one NEW passage. Include CONTEXT sentences when the fact depends on them.
If separate passages independently establish the same fact, return it once per justification, each with its own quotes.
Write facts as plain sentences, without passage numbers or citations.
Skip greetings, filler, speculation, and details that only matter inside these passages.
Return an empty list when nothing is worth remembering.`

type extractionResult struct {
	Facts []extractedFact `json:"facts" jsonschema:"Durable facts stated by the new passages"`
}

type extractedFact struct {
	Content string   `json:"content" jsonschema:"A self-contained statement of one coherent fact"`
	Quotes  []string `json:"quotes" jsonschema:"Verbatim sentences from the passages supporting the fact"`
}

var extractionSchema = func() json.RawMessage {
	schema, err := jsonschema.For[extractionResult](nil)
	if err != nil {
		panic(fmt.Errorf("generate extraction schema: %w", err))
	}

	data, err := json.Marshal(schema)
	if err != nil {
		panic(fmt.Errorf("marshal extraction schema: %w", err))
	}

	return data
}()

func (i *Ingestor) extractFacts(ctx context.Context, document source.Document, passages, added []source.Chunk) ([]fact, error) {
	request, err := extractionPrompt(document, passages, added)
	if err != nil {
		return nil, err
	}

	response, err := i.model.Generate(ctx, extractionInstructions, request, extractionSchema)
	if err != nil {
		return nil, fmt.Errorf("extract facts: %w", err)
	}

	var result extractionResult
	if err := json.Unmarshal([]byte(response), &result); err != nil {
		return nil, fmt.Errorf("decode extracted facts: %w", err)
	}

	facts := make([]fact, 0, len(result.Facts))
	for _, extracted := range result.Facts {
		if strings.TrimSpace(extracted.Content) == "" {
			continue
		}

		quotes, valid := verifyQuotes(passages, added, extracted.Quotes)
		if !valid {
			continue
		}

		facts = append(facts, fact{
			content:  extracted.Content,
			evidence: []Evidence{{DocumentID: document.ID, Quotes: quotes}},
		})
	}

	return facts, nil
}

func extractionPrompt(document source.Document, passages, added []source.Chunk) (string, error) {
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
		if slices.Contains(added, chunk) {
			label = "NEW"
		}

		fmt.Fprintf(&builder, "\n[%d] %s\n%s\n", position+1, label, chunk.Content)
	}

	return builder.String(), nil
}

func verifyQuotes(passages, added []source.Chunk, quotes []string) ([]string, bool) {
	var (
		found       []string
		hasNewQuote bool
	)

	for _, quote := range quotes {
		if !chunksContain(passages, quote) {
			return nil, false
		}

		if slices.Contains(found, quote) {
			continue
		}

		found = append(found, quote)
		hasNewQuote = hasNewQuote || chunksContain(added, quote)
	}

	return found, hasNewQuote
}

func chunksContain(chunks []source.Chunk, quote string) bool {
	return slices.ContainsFunc(chunks, func(chunk source.Chunk) bool { return containsQuote(chunk.Content, quote) })
}

func containsQuote(text, quote string) bool {
	quote = normalizeForMatching(quote)

	return quote != "" && strings.Contains(normalizeForMatching(text), quote)
}

func normalizeForMatching(text string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.ReplaceAll(text, "`", "")), " "))
}
