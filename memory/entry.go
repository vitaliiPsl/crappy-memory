package memory

import (
	"time"

	"github.com/vitaliipsl/crappy-memory/metadata"
)

type Entry struct {
	ID        string          `json:"id"`
	Scope     string          `json:"scope"`
	Content   string          `json:"content"`
	Source    string          `json:"source,omitempty"`
	Metadata  metadata.Values `json:"metadata,omitempty"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
	Version   uint64          `json:"version"`
}

type EntryOption func(*Entry) error

func WithSource(reference string) EntryOption {
	return func(entry *Entry) error {
		entry.Source = reference

		return nil
	}
}

func WithMetadata(key string, value any) EntryOption {
	return func(entry *Entry) error {
		return entry.Metadata.Put(key, value)
	}
}

func applyEntryOptions(entry *Entry, options []EntryOption) error {
	for _, option := range options {
		if err := option(entry); err != nil {
			return err
		}
	}

	return nil
}
