package ollama_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/vitaliipsl/crappy-memory/ingestion/ollama"
)

func TestModelSendsStructuredChatRequests(t *testing.T) {
	t.Parallel()

	schema := json.RawMessage(`{"type":"object","properties":{"facts":{"type":"array"}}}`)

	server := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("chat request = %s, %v", r.Method, r.Header)
		}

		var request struct {
			Model    string            `json:"model"`
			Messages []json.RawMessage `json:"messages"`
			Format   json.RawMessage   `json:"format"`
			Stream   *bool             `json:"stream"`
			Options  map[string]any    `json:"options"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)

			return
		}

		messages := []string{`{"role":"system","content":"rules"}`, `{"role":"user","content":"passages"}`}
		if request.Model != "local" || len(request.Messages) != 2 || string(request.Messages[0]) != messages[0] || string(request.Messages[1]) != messages[1] {
			t.Errorf("chat request = %+v", request)
		}

		if !sameJSON(t, request.Format, schema) || request.Stream == nil || *request.Stream || request.Options["temperature"] != float64(0) {
			t.Errorf("chat request format, stream, or options = %s, %v, %v", request.Format, request.Stream, request.Options)
		}

		_, _ = w.Write([]byte(`{"model":"local","message":{"role":"assistant","content":"{\"facts\":[]}"},"done":true}`))
	})

	content, err := newModel(t, server).Generate(t.Context(), "rules", "passages", schema)
	if err != nil || content != `{"facts":[]}` {
		t.Fatalf("Generate() = %q, %v", content, err)
	}
}

func TestNewRejectsInvalidConfiguration(t *testing.T) {
	t.Parallel()

	server := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		t.Error("invalid constructor requested a chat")
		w.WriteHeader(http.StatusInternalServerError)
	})
	for _, test := range []struct {
		model   string
		baseURL string
	}{
		{model: "", baseURL: server.URL},
		{model: " \t", baseURL: server.URL},
		{model: "local", baseURL: "not-a-url"},
		{model: "local", baseURL: "file:///tmp/ollama"},
	} {
		if model, err := ollama.New(test.model, ollama.WithBaseURL(test.baseURL)); err == nil || model != nil {
			t.Fatalf("invalid model=%q, URL=%q accepted: %v, %v", test.model, test.baseURL, model, err)
		}
	}
}

func TestModelPropagatesInvalidResponses(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name      string
		status    int
		body      string
		wantError string
	}{
		{name: "provider error", status: http.StatusBadRequest, body: `{"error":"invalid format schema"}`, wantError: "invalid format schema"},
		{name: "missing installed model", status: http.StatusNotFound, body: `{"error":"model \"local\" not found"}`, wantError: `model "local" not found`},
		{name: "non-JSON error", status: http.StatusBadGateway, body: "bad gateway", wantError: "502"},
		{name: "invalid JSON", status: http.StatusOK, body: `{`, wantError: "decode"},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(test.status)

				if _, err := fmt.Fprint(w, test.body); err != nil {
					t.Error(err)
				}
			})

			content, err := newModel(t, server).Generate(t.Context(), "rules", "passages", nil)
			if err == nil || !strings.Contains(err.Error(), test.wantError) || content != "" {
				t.Fatalf("invalid response = %q, %v", content, err)
			}
		})
	}
}

func sameJSON(t *testing.T, got, want json.RawMessage) bool {
	t.Helper()

	var gotValue, wantValue any
	if err := json.Unmarshal(got, &gotValue); err != nil {
		t.Error(err)

		return false
	}

	if err := json.Unmarshal(want, &wantValue); err != nil {
		t.Error(err)

		return false
	}

	return reflect.DeepEqual(gotValue, wantValue)
}

func newServer(t *testing.T, chat http.HandlerFunc) *httptest.Server {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.URL.Path != "/api/chat" {
			t.Errorf("unexpected path: %s", r.URL.Path)
			http.NotFound(w, r)

			return
		}

		chat(w, r)
	}))
	t.Cleanup(server.Close)

	return server
}

func newModel(t *testing.T, server *httptest.Server) *ollama.Model {
	t.Helper()

	model, err := ollama.New("local", ollama.WithBaseURL(server.URL), ollama.WithHTTPClient(server.Client()))
	if err != nil {
		t.Fatal(err)
	}

	return model
}
