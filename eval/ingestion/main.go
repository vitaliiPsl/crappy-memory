package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	embedding "github.com/vitaliipsl/crappy-memory/index/vector/embedding/ollama"
	"github.com/vitaliipsl/crappy-memory/ingestion"
	generation "github.com/vitaliipsl/crappy-memory/ingestion/ollama"
)

func main() {
	if err := run(os.Stdout); err != nil {
		log.Fatal(err)
	}
}

type report struct {
	Search         string       `json:"search"`
	DatasetSHA256  string       `json:"dataset_sha256"`
	Model          string       `json:"model"`
	EmbeddingModel string       `json:"embedding_model,omitempty"`
	QueryPrefix    string       `json:"query_prefix,omitempty"`
	ChunkSize      int          `json:"chunk_size"`
	WindowSize     int          `json:"window_size"`
	Total          evaluation   `json:"total"`
	Evaluations    []evaluation `json:"evaluations"`
}

func run(output io.Writer) error {
	path := flag.String("dataset", "", "Dataset JSON file; defaults to the bundled scenarios")
	model := flag.String("model", "", "Ollama generation model used for ingestion")
	search := flag.String("search", "", "Memory search: bm25, vector or hybrid (default bm25, hybrid with -embedding-model)")
	embeddingModel := flag.String("embedding-model", "", "Ollama embedding model for vector or hybrid search")
	queryPrefix := flag.String("query-prefix", "", "Prefix prepended to memory queries before embedding")
	baseURL := flag.String("ollama-url", "http://localhost:11434", "Ollama base URL")
	chunkSize := flag.Int("chunk-size", 300, "Maximum characters per chunk")
	windowSize := flag.Int("window-size", ingestion.DefaultWindowSize, "Maximum characters per ingestion window, context included")
	only := flag.String("scenario", "", "Run only the scenario with this ID")
	jsonOutput := flag.Bool("json", false, "Write the complete report as JSON")

	flag.Parse()

	if *model == "" {
		return errors.New("-model is required")
	}

	config, err := newSearchConfig(*search, *embeddingModel, *baseURL, *queryPrefix)
	if err != nil {
		return err
	}

	data := defaultDataset
	if *path != "" {
		data, err = os.ReadFile(*path)
		if err != nil {
			return err
		}
	}

	corpus, err := loadDataset(data)
	if err != nil {
		return err
	}

	generator, err := generation.New(*model, generation.WithBaseURL(*baseURL))
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()

	var evaluations []evaluation

	for _, scenario := range corpus.Scenarios {
		if *only != "" && scenario.ID != *only {
			continue
		}

		evaluation, err := evaluateScenario(ctx, scenario, generator, config, *chunkSize, *windowSize)
		if err != nil {
			return fmt.Errorf("scenario %q: %w", scenario.ID, err)
		}

		evaluations = append(evaluations, evaluation)
	}

	if len(evaluations) == 0 {
		return fmt.Errorf("no scenario %q", *only)
	}

	if *jsonOutput {
		encoder := json.NewEncoder(output)
		encoder.SetIndent("", "  ")

		return encoder.Encode(report{
			Search:        config.mode,
			DatasetSHA256: fmt.Sprintf("%x", sha256.Sum256(data)),
			Model:         *model, EmbeddingModel: *embeddingModel, QueryPrefix: *queryPrefix,
			ChunkSize: *chunkSize, WindowSize: *windowSize, Total: sum(evaluations), Evaluations: evaluations,
		})
	}

	description := config.mode
	if *embeddingModel != "" {
		description += " (" + *embeddingModel + ")"
	}

	if _, err := fmt.Fprintf(output, "Model %s, memory search %s, chunks of up to %d characters, windows of up to %d\n", *model, description, *chunkSize, *windowSize); err != nil {
		return err
	}

	return printEvaluations(output, evaluations)
}

func newSearchConfig(mode, model, baseURL, queryPrefix string) (searchConfig, error) {
	if mode == "" && model != "" {
		mode = "hybrid"
	}

	switch mode {
	case "", "bm25":
		if model != "" {
			return searchConfig{}, errors.New("bm25 search does not use -embedding-model")
		}

		return searchConfig{mode: "bm25"}, nil
	case "vector", "hybrid":
		if model == "" {
			return searchConfig{}, fmt.Errorf("%s search requires -embedding-model", mode)
		}

		embedder, err := embedding.New(model, embedding.WithBaseURL(baseURL), embedding.WithQueryPrefix(queryPrefix))
		if err != nil {
			return searchConfig{}, err
		}

		return searchConfig{mode: mode, embedder: embedder}, nil
	default:
		return searchConfig{}, fmt.Errorf("unknown search mode %q", mode)
	}
}

func printEvaluations(output io.Writer, evaluations []evaluation) error {
	table := tabwriter.NewWriter(output, 0, 4, 2, ' ', 0)
	if _, err := fmt.Fprintln(table, "\nScenario\tRecall\tPrecision\tDuplicates\tEvidence\tOutdated\tCalls"); err != nil {
		return err
	}

	for _, evaluation := range append(evaluations, sum(evaluations)) {
		if _, err := fmt.Fprintf(table, "%s\t%.3f\t%.3f\t%d\t%.3f\t%d\t%d\n", evaluation.Scenario,
			ratio(evaluation.Found, evaluation.Facts), ratio(evaluation.Relevant, evaluation.Entries), evaluation.Duplicates,
			ratio(evaluation.Supported, evaluation.Matches), evaluation.Outdated, evaluation.Calls); err != nil {
			return err
		}
	}

	if err := table.Flush(); err != nil {
		return err
	}

	for _, evaluation := range evaluations {
		if _, err := fmt.Fprintf(output, "\n%s\n", evaluation.Scenario); err != nil {
			return err
		}

		for _, item := range evaluation.Remembered {
			labels := strings.Join(item.Facts, ", ")
			if len(item.Outdated) > 0 {
				labels = strings.TrimPrefix(labels+", outdated: "+strings.Join(item.Outdated, ", "), ", ")
			}

			if _, err := fmt.Fprintf(output, "  [%s] %s\n", labels, item.Content); err != nil {
				return err
			}
		}

		if len(evaluation.Missed) > 0 {
			if _, err := fmt.Fprintf(output, "  missed: %s\n", strings.Join(evaluation.Missed, ", ")); err != nil {
				return err
			}
		}
	}

	return nil
}
