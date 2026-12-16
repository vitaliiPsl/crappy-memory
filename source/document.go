package source

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"time"

	"github.com/vitaliipsl/crappy-memory/metadata"
)

type Document struct {
	ID        string          `json:"id"`
	Scope     string          `json:"scope"`
	Content   string          `json:"content"`
	Metadata  metadata.Values `json:"metadata,omitempty"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
	Version   uint64          `json:"version"`
}

type Chunk struct {
	ID         string `json:"id"`
	DocumentID string `json:"document_id"`
	Scope      string `json:"scope"`
	Position   int    `json:"position"`
	Location   string `json:"location"`
	Content    string `json:"content"`
}

func (d Document) ingestedAt(version uint64) bool {
	return string(d.Metadata[IngestedVersionKey]) == strconv.FormatUint(version, 10)
}

func (d Document) clone() Document {
	d.Metadata = d.Metadata.Clone()

	return d
}

type DocumentOption func(*Document) error

func WithMetadata(key string, value any) DocumentOption {
	return func(document *Document) error {
		if key == IngestedVersionKey {
			return fmt.Errorf("%w: %q", metadata.ErrReadOnly, key)
		}

		return document.Metadata.Put(key, value)
	}
}

func applyDocumentOptions(document *Document, options []DocumentOption) error {
	for _, option := range options {
		if err := option(document); err != nil {
			return err
		}
	}

	return nil
}

func newChunks(document Document, passages []Passage) []Chunk {
	occurrences := make(map[string]int, len(passages))

	chunks := make([]Chunk, len(passages))
	for position, passage := range passages {
		chunks[position] = Chunk{
			ID:         chunkID(document.ID, passage.Content, occurrences[passage.Content]),
			DocumentID: document.ID,
			Scope:      document.Scope,
			Position:   position,
			Location:   passage.Location,
			Content:    passage.Content,
		}

		occurrences[passage.Content]++
	}

	return chunks
}

func chunkID(documentID, content string, occurrence int) string {
	digest := sha256.New()
	for _, part := range []string{documentID, content, strconv.Itoa(occurrence)} {
		_, _ = fmt.Fprintf(digest, "%d:%s", len(part), part)
	}

	return hex.EncodeToString(digest.Sum(nil)[:16])
}
