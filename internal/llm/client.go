// Package llm shares the OpenAI Responses API policy across archive routes.
package llm

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/option"
	"github.com/openai/openai-go/v4/responses"
)

var ErrRefused = errors.New("model declined the request")

func NewClient(key string) *openai.Client {
	client := openai.NewClient(
		option.WithAPIKey(key),
		option.WithMaxRetries(8),
		option.WithRequestTimeout(30*time.Minute),
	)
	return &client
}

// Stream waits for the terminal response. Deltas and individual completed
// items alone are never sufficient to save an archive or execute a tool.
func Stream(ctx context.Context, client *openai.Client, params responses.ResponseNewParams) (*responses.Response, error) {
	params.Store = openai.Bool(false)
	stream := client.Responses.NewStreaming(ctx, params)
	defer func() { _ = stream.Close() }()
	for stream.Next() {
		event := stream.Current()
		switch event.Type {
		case "response.completed":
			r := &event.Response
			if r.Status != responses.ResponseStatusCompleted {
				return nil, fmt.Errorf("unexpected response status %q", r.Status)
			}
			for _, item := range r.Output {
				if item.Status == "incomplete" || item.Status == "in_progress" {
					return nil, fmt.Errorf("unfinished %s item", item.Type)
				}
				for _, part := range item.Content {
					if part.Type == "refusal" {
						return nil, fmt.Errorf("%w (model %s)", ErrRefused, params.Model)
					}
				}
			}
			return r, nil
		case "response.incomplete":
			return nil, fmt.Errorf("incomplete OpenAI response (%s)", event.Response.IncompleteDetails.Reason)
		case "response.failed":
			return nil, fmt.Errorf("OpenAI response failed (%s): %s", event.Response.Error.Code, event.Response.Error.Message)
		case "error":
			return nil, fmt.Errorf("OpenAI stream error (%s): %s", event.Code, event.Message)
		}
	}
	if err := stream.Err(); err != nil {
		return nil, fmt.Errorf("streaming OpenAI response: %w", err)
	}
	return nil, errors.New("OpenAI stream ended before response.completed")
}

// FinalText excludes progress updates emitted before the final answer.
func FinalText(r *responses.Response) (string, error) {
	var text strings.Builder
	for _, item := range r.Output {
		if item.Type != "message" || (item.Phase != "" && item.Phase != "final_answer") {
			continue
		}
		for _, part := range item.Content {
			if part.Type == "output_text" {
				text.WriteString(part.Text)
			}
		}
	}
	if strings.TrimSpace(text.String()) == "" {
		return "", errors.New("model returned no final text")
	}
	return text.String(), nil
}

func JSONFormat(name string, schema map[string]any) responses.ResponseTextConfigParam {
	return responses.ResponseTextConfigParam{
		Format: responses.ResponseFormatTextConfigUnionParam{
			OfJSONSchema: &responses.ResponseFormatTextJSONSchemaConfigParam{
				Name: name, Schema: schema, Strict: openai.Bool(true),
			},
		},
	}
}
