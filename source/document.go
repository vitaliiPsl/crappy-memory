package source

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"time"
)

type Document struct {
	ID        string    `json:"id"`
	Scope     string    `json:"scope"`
	Content   string    `json:"content"`
	Chunker   string    `json:"chunker"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type Chunk struct {
	ID         string `json:"id"`
	DocumentID string `json:"document_id"`
	Scope      string `json:"scope"`
	Position   int    `json:"position"`
	Location   string `json:"location"`
	Content    string `json:"content"`
}

func newChunks(document Document, passages []Passage) []Chunk {
	occurrences := make(map[string]int, len(passages))

	chunks := make([]Chunk, len(passages))
	for position, passage := range passages {
		chunks[position] = Chunk{
			ID:         chunkID(document, passage.Content, occurrences[passage.Content]),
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

func chunkID(document Document, content string, occurrence int) string {
	digest := sha256.New()
	for _, part := range []string{document.ID, document.Scope, content, strconv.Itoa(occurrence)} {
		_, _ = fmt.Fprintf(digest, "%d:%s", len(part), part)
	}

	return hex.EncodeToString(digest.Sum(nil)[:16])
}
