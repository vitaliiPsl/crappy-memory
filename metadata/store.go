package metadata

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
)

var (
	ErrNotFound      = errors.New("metadata key not found")
	ErrAlreadyExists = errors.New("metadata key already exists")
	ErrReadOnly      = errors.New("metadata key is read-only")
)

// Store edits one entry or document snapshot. Successful writes advance the snapshot.
type Store struct {
	mu       sync.Mutex
	values   Values
	write    func(context.Context, Values, Values) error
	readOnly []string
}

// NewStore expects write to compare both the parent version and previous metadata atomically.
func NewStore(values Values, write func(ctx context.Context, previous, next Values) error) *Store {
	return &Store{values: values.Clone(), write: write}
}

func (s *Store) WithReadOnly(keys ...string) *Store {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.readOnly = append(s.readOnly, keys...)

	return s
}

func (s *Store) Values() Values {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.values.Clone()
}

func (s *Store) Get(key string) (json.RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	value, found := s.values[key]
	if !found {
		return nil, ErrNotFound
	}

	return bytes.Clone(value), nil
}

func (s *Store) Create(ctx context.Context, key string, value any) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, found := s.values[key]; found {
		return ErrAlreadyExists
	}

	return s.put(ctx, key, value)
}

func (s *Store) Update(ctx context.Context, key string, value any) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, found := s.values[key]; !found {
		return ErrNotFound
	}

	return s.put(ctx, key, value)
}

func (s *Store) Put(ctx context.Context, key string, value any) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.put(ctx, key, value)
}

func (s *Store) Delete(ctx context.Context, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, found := s.values[key]; !found {
		return ErrNotFound
	}

	next := maps.Clone(s.values)
	delete(next, key)

	return s.save(ctx, key, next)
}

func (s *Store) put(ctx context.Context, key string, value any) error {
	next := maps.Clone(s.values)
	if err := next.Put(key, value); err != nil {
		return err
	}

	return s.save(ctx, key, next)
}

func (s *Store) save(ctx context.Context, key string, next Values) error {
	if slices.Contains(s.readOnly, key) {
		return fmt.Errorf("%w: %q", ErrReadOnly, key)
	}

	if err := s.write(ctx, s.values, next); err != nil {
		return err
	}

	s.values = next

	return nil
}
