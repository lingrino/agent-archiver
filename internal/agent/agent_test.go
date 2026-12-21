package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lingrino/agent-archiver/internal/tool"
	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/option"
)

type request struct {
	Model  string          `json:"model"`
	Input  json.RawMessage `json:"input"`
	Store  *bool           `json:"store"`
	Stream bool            `json:"stream"`
	Tools  []struct {
		Name       string         `json:"name"`
		Strict     bool           `json:"strict"`
		Parameters map[string]any `json:"parameters"`
	} `json:"tools"`
	Text struct {
		Format struct {
			Name   string `json:"name"`
			Strict bool   `json:"strict"`
		} `json:"format"`
	} `json:"text"`
}

func testAgent(t *testing.T, handler func(int, request) string) *Agent {
	t.Helper()
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		}
		var body request
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decoding request: %v", err)
		}
		if body.Store == nil || *body.Store || !body.Stream {
			t.Error("expected store=false, stream=true")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "data: %s\n\n", handler(int(calls.Add(1)), body))
	}))
	t.Cleanup(server.Close)
	client := openai.NewClient(option.WithBaseURL(server.URL+"/v1"), option.WithHTTPClient(server.Client()),
		option.WithAPIKey("test-key"), option.WithMaxRetries(0))
	return &Agent{client: &client, registry: tool.NewRegistry(tool.NewHTTPFetch()), model: "gpt-6.2-sol", cleanupModel: "gpt-6.3-astra"}
}

func completed(items string) string {
	return `{"type":"response.completed","response":{"status":"completed","output":[` + items + `],"usage":{"input_tokens":10,"output_tokens":5}}}`
}

func message(text string) string {
	return fmt.Sprintf(`{"type":"message","status":"completed","phase":"final_answer","content":[{"type":"output_text","text":%q}]}`, text)
}

func function(name, args string) string {
	return fmt.Sprintf(`{"type":"function_call","name":%q,"call_id":"call_42","id":"fc_7","arguments":%q,"status":"completed"}`, name, args)
}

func TestArchiveToolLoop(t *testing.T) {
	t.Parallel()
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "<p>Original text</p>")
	}))
	defer page.Close()
	a := testAgent(t, func(n int, body request) string {
		if n < 3 && (body.Model != "gpt-6.2-sol" || len(body.Tools) != 2 || !body.Tools[0].Strict || !body.Tools[1].Strict ||
			body.Tools[1].Name != submitToolName || body.Tools[1].Parameters["additionalProperties"] != false) {
			t.Errorf("unexpected extraction tools or model: %+v", body)
		}
		switch n {
		case 1:
			return completed(`{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"opaque"},` +
				function("http_fetch", fmt.Sprintf(`{"url":%q}`, page.URL)))
		case 2:
			var input []map[string]any
			if err := json.Unmarshal(body.Input, &input); err != nil || len(input) != 4 ||
				input[1]["encrypted_content"] != "opaque" || input[2]["name"] != "http_fetch" ||
				input[3]["type"] != "function_call_output" || input[3]["call_id"] != "call_42" ||
				!strings.Contains(fmt.Sprint(input[3]["output"]), "Original text") {
				t.Errorf("invalid replay: %s", body.Input)
			}
			return completed(function(submitToolName, `{"title":"Fixture","type":"article","markdown":"Original text","summary":"Summary","confidence":"high","content_complete":true}`))
		case 3:
			if body.Model != "gpt-6.3-astra" || string(body.Input) != `"Original text"` || len(body.Tools) != 0 {
				t.Errorf("unexpected cleanup: %+v", body)
			}
			return completed(`{"type":"message","phase":"commentary","status":"completed","content":[{"type":"output_text","text":"Working..."}]},` + message("Clean markdown"))
		default:
			t.Error("unexpected extra call")
			return completed("")
		}
	})
	got, usage, err := a.Archive(t.Context(), page.URL)
	if err != nil {
		t.Fatal(err)
	}
	if got.Content != "Clean markdown" || got.Metadata.Title != "Fixture" || got.Metadata.Summary != "Summary" ||
		got.Metadata.URL != page.URL || usage.InputTokens != 30 || usage.OutputTokens != 15 {
		t.Fatalf("archive = %+v, usage = %+v", got, usage)
	}
}

func TestRejectPartialResponses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, event, want string }{
		{"refusal", completed(message("partial") + `,{"type":"message","status":"completed","content":[{"type":"refusal","refusal":"declined"}]}`), "declined"},
		{"truncated", `{"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}}`, "max_output_tokens"},
		{"connection lost", `{"type":"response.output_text.delta","delta":"partial"}`, "before response.completed"},
		{"failed", `{"type":"response.failed","response":{"status":"failed","error":{"code":"server_error","message":"unavailable"}}}`, "server_error"},
		{"empty", completed(message(" ")), "no final text"},
		{"partial message", completed(`{"type":"message","status":"incomplete","content":[{"type":"output_text","text":"part"}]}`), "unfinished"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := testAgent(t, func(_ int, _ request) string { return tc.event })
			got, err := a.Summarize(t.Context(), "Transcript")
			if err == nil || got != "" || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %q, %v", got, err)
			}
			if tc.name == "refusal" && !errors.Is(err, ErrRefused) {
				t.Errorf("expected ErrRefused, got %v", err)
			}
		})
	}
}

func TestCleanupPDF(t *testing.T) {
	t.Parallel()
	pdf := filepath.Join(t.TempDir(), "file.pdf")
	if err := os.WriteFile(pdf, []byte("%PDF"), 0600); err != nil {
		t.Fatal(err)
	}
	a := testAgent(t, func(_ int, body request) string {
		if body.Model != "gpt-6.3-astra" || !body.Text.Format.Strict || body.Text.Format.Name != "pdf_cleanup" ||
			!strings.Contains(string(body.Input), "data:application/pdf;base64,JVBERg==") ||
			!strings.Contains(string(body.Input), "parsed markdown") || !strings.Contains(string(body.Input), "example.org/figure") {
			t.Errorf("unexpected PDF request: %+v %s", body, body.Input)
		}
		return completed(message(`{"title":"Paper","markdown":"Clean paper","summary":"Summary"}`))
	})
	got, usage, err := a.CleanupPDF(context.Background(), "parsed markdown", []tool.PDFFigure{{URL: "https://example.org/figure"}}, pdf)
	if err != nil || got.Markdown != "Clean paper" || usage.InputTokens != 10 {
		t.Fatalf("got %+v usage %+v err %v", got, usage, err)
	}
}

func TestVerifyFirstIncompleteFetch(t *testing.T) {
	t.Parallel()
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "Article body")
	}))
	defer page.Close()
	for _, tc := range []struct {
		name                   string
		fetchFailed, recovered bool
	}{
		{name: "no source is retryable", fetchFailed: true},
		{name: "incomplete after verification"},
		{name: "second fetch recovers article", recovered: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := testAgent(t, func(n int, body request) string {
				switch n {
				case 1, 3:
					if tc.fetchFailed {
						if n != 1 {
							t.Error("unexpected verification after a failed tool call")
						}
						return completed(function("missing_tool", "{}"))
					}
					if n == 3 && !strings.Contains(string(body.Input), "verify the same public URL") {
						t.Error("expected a request to verify the first incomplete result")
					}
					return completed(function("http_fetch", fmt.Sprintf(`{"url":%q}`, page.URL)))
				case 2, 4:
					if n == 4 && tc.recovered {
						return completed(function(submitToolName, `{"markdown":"Article body","confidence":"high","content_complete":true}`))
					}
					return completed(function(submitToolName, `{"markdown":"preview","confidence":"low","content_complete":false}`))
				case 5:
					if tc.recovered {
						return completed(message("Article body"))
					}
				}
				t.Error("unexpected extra call")
				return completed("")
			})
			got, _, err := a.Archive(t.Context(), page.URL)
			if tc.recovered {
				if err != nil || got == nil || got.Content != "Article body" {
					t.Fatalf("recovery: got %v, err %v", got, err)
				}
				return
			}
			if got != nil || err == nil || errors.Is(err, ErrIncomplete) != !tc.fetchFailed {
				t.Fatalf("got %v, err %v, want permanent skip = %v", got, err, !tc.fetchFailed)
			}
		})
	}
}
