package source

import "context"

type Ingestor interface {
	Ingest(ctx context.Context, document Document, chunks []Chunk) error
}
