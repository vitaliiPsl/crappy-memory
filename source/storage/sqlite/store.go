package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vitaliipsl/crappy-memory/metadata"
	"github.com/vitaliipsl/crappy-memory/source"
)

var _ source.Store = (*Store)(nil)

const schema = `
CREATE TABLE IF NOT EXISTS documents (
	id TEXT PRIMARY KEY,
	scope TEXT NOT NULL,
	content TEXT NOT NULL,
	metadata BLOB NOT NULL,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	version TEXT NOT NULL
) STRICT;
CREATE INDEX IF NOT EXISTS documents_scope_id ON documents(scope, id);
CREATE TABLE IF NOT EXISTS chunks (
	id TEXT PRIMARY KEY,
	document_id TEXT NOT NULL,
	scope TEXT NOT NULL,
	position INTEGER NOT NULL,
	location TEXT NOT NULL,
	content TEXT NOT NULL
) STRICT;
CREATE INDEX IF NOT EXISTS chunks_document_id ON chunks(document_id, id);
`

const (
	documentColumns = "id, scope, content, metadata, created_at, updated_at, version"
	chunkColumns    = "id, document_id, scope, position, location, content"

	getQuery = "SELECT " + documentColumns + " FROM documents WHERE id = ?"

	createDocumentQuery = `
INSERT INTO documents (` + documentColumns + `)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO NOTHING
`
	updateDocumentQuery = `
UPDATE documents
SET scope = ?, content = ?, metadata = ?, created_at = ?, updated_at = ?, version = ?
WHERE id = ? AND version = ? AND metadata = ?
`
	updateMetadataQuery = "UPDATE documents SET metadata = ? WHERE id = ? AND version = ? AND metadata = ?"
	deleteDocumentQuery = "DELETE FROM documents WHERE id = ? AND version = ?"
	existsQuery         = "SELECT EXISTS(SELECT 1 FROM documents WHERE id = ?)"
	insertChunkQuery    = "INSERT INTO chunks (" + chunkColumns + ") VALUES (?, ?, ?, ?, ?, ?)"
	deleteChunksQuery   = "DELETE FROM chunks WHERE document_id = ? RETURNING id"
	listQuery           = "SELECT " + documentColumns + " FROM documents WHERE id > ?%s ORDER BY id LIMIT ?"
	chunksQuery         = "SELECT " + chunkColumns + " FROM chunks WHERE id > ?%s ORDER BY id LIMIT ?"
)

type Store struct {
	db *sql.DB
}

func New(db *sql.DB) (*Store, error) {
	if _, err := db.Exec(schema); err != nil {
		return nil, fmt.Errorf("initialize source database: %w", err)
	}

	return &Store{db: db}, nil
}

func (s *Store) Metadata(document source.Document) *metadata.Store {
	id, version := document.ID, strconv.FormatUint(document.Version, 10)

	return metadata.NewStore(document.Metadata, func(ctx context.Context, previous, next metadata.Values) error {
		result, err := s.db.ExecContext(ctx, updateMetadataQuery, next, id, version, previous)
		if err != nil {
			return fmt.Errorf("update document metadata: %w", err)
		}

		rows, err := result.RowsAffected()
		if err != nil {
			return err
		}

		if rows == 0 {
			return source.ErrConflict
		}

		return nil
	})
}

func (s *Store) Get(ctx context.Context, id string) (source.Document, error) {
	document, err := scanDocument(s.db.QueryRowContext(ctx, getQuery, id))
	if errors.Is(err, sql.ErrNoRows) {
		return source.Document{}, source.ErrNotFound
	}

	if err != nil {
		return source.Document{}, fmt.Errorf("get source document: %w", err)
	}

	return document, nil
}

func (s *Store) List(ctx context.Context, filter source.Filter) (source.Page, error) {
	limit, err := pageLimit(filter.Limit)
	if err != nil {
		return source.Page{}, err
	}

	scopes, scopeArguments := in("scope", filter.Scopes)
	ids, idArguments := in("id", filter.IDs)

	arguments := append([]any{filter.AfterID}, scopeArguments...)
	arguments = append(arguments, idArguments...)
	arguments = append(arguments, limit+1)

	rows, err := s.db.QueryContext(ctx, fmt.Sprintf(listQuery, scopes+ids), arguments...)
	if err != nil {
		return source.Page{}, fmt.Errorf("list source documents: %w", err)
	}

	defer func() {
		_ = rows.Close()
	}()

	documents := make([]source.Document, 0)
	for rows.Next() {
		document, err := scanDocument(rows)
		if err != nil {
			return source.Page{}, fmt.Errorf("read source document: %w", err)
		}

		documents = append(documents, document)
	}

	if err := rows.Err(); err != nil {
		return source.Page{}, fmt.Errorf("list source documents: %w", err)
	}

	page := source.Page{Documents: documents}
	if len(documents) > limit {
		page.Documents = documents[:limit]
		page.NextID = documents[limit-1].ID
	}

	return page, nil
}

func (s *Store) Create(ctx context.Context, document source.Document, chunks []source.Chunk) error {
	if document.ID == "" || document.Version == 0 {
		return errors.New("source document ID and version are required")
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin source document creation: %w", err)
	}

	defer func() {
		_ = tx.Rollback()
	}()

	result, err := tx.ExecContext(ctx, createDocumentQuery,
		document.ID,
		document.Scope,
		document.Content,
		document.Metadata,
		document.CreatedAt.Format(time.RFC3339Nano),
		document.UpdatedAt.Format(time.RFC3339Nano),
		strconv.FormatUint(document.Version, 10),
	)
	if err != nil {
		return fmt.Errorf("create source document: %w", err)
	}

	count, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("count created source documents: %w", err)
	}

	if count == 0 {
		return source.ErrAlreadyExists
	}

	if err := insertChunks(ctx, tx, chunks); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit source document creation: %w", err)
	}

	return nil
}

func (s *Store) Update(ctx context.Context, document source.Document, chunks []source.Chunk, expectedVersion uint64, previous metadata.Values) ([]string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin source document update: %w", err)
	}

	defer func() {
		_ = tx.Rollback()
	}()

	result, err := tx.ExecContext(ctx, updateDocumentQuery,
		document.Scope,
		document.Content,
		document.Metadata,
		document.CreatedAt.Format(time.RFC3339Nano),
		document.UpdatedAt.Format(time.RFC3339Nano),
		strconv.FormatUint(document.Version, 10),
		document.ID,
		strconv.FormatUint(expectedVersion, 10),
		previous,
	)
	if err != nil {
		return nil, fmt.Errorf("update source document: %w", err)
	}

	if err := checkMutation(ctx, tx, result, document.ID); err != nil {
		return nil, err
	}

	if document.Version <= expectedVersion {
		return nil, errors.New("replacement source document version must increase")
	}

	replaced, err := deleteChunks(ctx, tx, document.ID)
	if err != nil {
		return nil, fmt.Errorf("remove previous chunks: %w", err)
	}

	if err := insertChunks(ctx, tx, chunks); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit source document update: %w", err)
	}

	return replaced, nil
}

func (s *Store) Delete(ctx context.Context, id string, expectedVersion uint64) ([]string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin source document deletion: %w", err)
	}

	defer func() {
		_ = tx.Rollback()
	}()

	result, err := tx.ExecContext(ctx, deleteDocumentQuery, id, strconv.FormatUint(expectedVersion, 10))
	if err != nil {
		return nil, fmt.Errorf("delete source document: %w", err)
	}

	if err := checkMutation(ctx, tx, result, id); err != nil {
		return nil, err
	}

	removed, err := deleteChunks(ctx, tx, id)
	if err != nil {
		return nil, fmt.Errorf("delete chunks: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit source document deletion: %w", err)
	}

	return removed, nil
}

func (s *Store) Chunks(ctx context.Context, filter source.ChunkFilter) (source.ChunkPage, error) {
	limit, err := pageLimit(filter.Limit)
	if err != nil {
		return source.ChunkPage{}, err
	}

	documents, documentArguments := in("document_id", filter.DocumentIDs)
	ids, idArguments := in("id", filter.IDs)

	arguments := append([]any{filter.AfterID}, documentArguments...)
	arguments = append(arguments, idArguments...)
	arguments = append(arguments, limit+1)

	rows, err := s.db.QueryContext(ctx, fmt.Sprintf(chunksQuery, documents+ids), arguments...)
	if err != nil {
		return source.ChunkPage{}, fmt.Errorf("list chunks: %w", err)
	}

	defer func() {
		_ = rows.Close()
	}()

	chunks := make([]source.Chunk, 0)
	for rows.Next() {
		var chunk source.Chunk
		if err := rows.Scan(&chunk.ID, &chunk.DocumentID, &chunk.Scope, &chunk.Position, &chunk.Location, &chunk.Content); err != nil {
			return source.ChunkPage{}, fmt.Errorf("read chunk: %w", err)
		}

		chunks = append(chunks, chunk)
	}

	if err := rows.Err(); err != nil {
		return source.ChunkPage{}, fmt.Errorf("list chunks: %w", err)
	}

	page := source.ChunkPage{Chunks: chunks}
	if len(chunks) > limit {
		page.Chunks = chunks[:limit]
		page.NextID = chunks[limit-1].ID
	}

	return page, nil
}

func insertChunks(ctx context.Context, tx *sql.Tx, chunks []source.Chunk) error {
	statement, err := tx.PrepareContext(ctx, insertChunkQuery)
	if err != nil {
		return fmt.Errorf("prepare chunk write: %w", err)
	}

	defer func() {
		_ = statement.Close()
	}()

	for _, chunk := range chunks {
		if _, err := statement.ExecContext(ctx,
			chunk.ID,
			chunk.DocumentID,
			chunk.Scope,
			chunk.Position,
			chunk.Location,
			chunk.Content,
		); err != nil {
			return fmt.Errorf("write chunk %q: %w", chunk.ID, err)
		}
	}

	return nil
}

func checkMutation(ctx context.Context, tx *sql.Tx, result sql.Result, id string) error {
	count, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("count changed source documents: %w", err)
	}

	if count != 0 {
		return nil
	}

	var exists bool
	if err := tx.QueryRowContext(ctx, existsQuery, id).Scan(&exists); err != nil {
		return fmt.Errorf("check source document existence: %w", err)
	}

	if !exists {
		return source.ErrNotFound
	}

	return source.ErrConflict
}

func deleteChunks(ctx context.Context, tx *sql.Tx, documentID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, deleteChunksQuery, documentID)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = rows.Close()
	}()

	ids := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}

		ids = append(ids, id)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	slices.Sort(ids)

	return ids, nil
}

func pageLimit(limit int) (int, error) {
	if limit < 0 {
		return 0, errors.New("source list limit cannot be negative")
	}

	if limit == 0 {
		return source.DefaultPageSize, nil
	}

	return limit, nil
}

func in(column string, values []string) (string, []any) {
	if len(values) == 0 {
		return "", nil
	}

	arguments := make([]any, len(values))
	for position, value := range values {
		arguments[position] = value
	}

	return " AND " + column + " IN (" + strings.TrimSuffix(strings.Repeat("?,", len(values)), ",") + ")", arguments
}

func scanDocument(row interface{ Scan(...any) error }) (source.Document, error) {
	var (
		document             source.Document
		createdAt, updatedAt string
	)
	if err := row.Scan(
		&document.ID,
		&document.Scope,
		&document.Content,
		&document.Metadata,
		&createdAt,
		&updatedAt,
		&document.Version,
	); err != nil {
		return source.Document{}, err
	}

	var err error

	document.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return source.Document{}, fmt.Errorf("parse source document creation time: %w", err)
	}

	document.UpdatedAt, err = time.Parse(time.RFC3339Nano, updatedAt)
	if err != nil {
		return source.Document{}, fmt.Errorf("parse source document update time: %w", err)
	}

	return document, nil
}
