package ollama

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/vitaliipsl/crappy-memory/ingestion"
)

var _ ingestion.Model = (*Model)(nil)

type Option func(*Model)

func WithBaseURL(baseURL string) Option {
	return func(model *Model) {
		model.baseURL = baseURL
	}
}

func WithHTTPClient(client *http.Client) Option {
	return func(model *Model) {
		model.client = client
	}
}

type Model struct {
	name string

	baseURL string
	client  *http.Client
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type sampling struct {
	Temperature float64 `json:"temperature"`
}

func New(name string, options ...Option) (*Model, error) {
	if strings.TrimSpace(name) == "" {
		return nil, errors.New("generation model is required")
	}

	model := &Model{name: name, baseURL: "http://localhost:11434", client: http.DefaultClient}
	for _, option := range options {
		option(model)
	}

	baseURL, err := url.Parse(model.baseURL)
	if err != nil {
		return nil, fmt.Errorf("parse Ollama URL: %w", err)
	}

	if (baseURL.Scheme != "http" && baseURL.Scheme != "https") || baseURL.Host == "" || baseURL.RawQuery != "" || baseURL.Fragment != "" {
		return nil, errors.New("ollama URL must be an HTTP or HTTPS base URL without a query or fragment")
	}

	model.baseURL = strings.TrimRight(baseURL.String(), "/")

	return model, nil
}

func (m *Model) Generate(ctx context.Context, system, prompt string, schema json.RawMessage) (string, error) {
	payload := struct {
		Model    string          `json:"model"`
		Messages []message       `json:"messages"`
		Format   json.RawMessage `json:"format,omitempty"`
		Stream   bool            `json:"stream"`
		Options  sampling        `json:"options"`
	}{
		Model:    m.name,
		Messages: []message{{Role: "system", Content: system}, {Role: "user", Content: prompt}},
		Format:   schema,
		Options:  sampling{Temperature: 0},
	}

	data, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("encode ollama request: %w", err)
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, m.baseURL+"/api/chat", bytes.NewReader(data))
	if err != nil {
		return "", fmt.Errorf("create ollama request: %w", err)
	}

	request.Header.Set("Content-Type", "application/json")

	response, err := m.client.Do(request)
	if err != nil {
		return "", fmt.Errorf("ollama chat: %w", err)
	}

	defer func() { _ = response.Body.Close() }()

	if response.StatusCode < 200 || response.StatusCode >= 300 {
		var failure struct {
			Error string `json:"error"`
		}
		if err := json.NewDecoder(response.Body).Decode(&failure); err == nil && failure.Error != "" {
			return "", fmt.Errorf("ollama chat: %s: %s", response.Status, failure.Error)
		}

		return "", fmt.Errorf("ollama chat: %s", response.Status)
	}

	var result struct {
		Message message `json:"message"`
	}
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		return "", fmt.Errorf("decode ollama chat response: %w", err)
	}

	return result.Message.Content, nil
}
