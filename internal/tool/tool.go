package tool

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/responses"
)

// Tool represents a content extraction tool the agent can invoke.
type Tool interface {
	Name() string
	Description() string
	InputSchema() map[string]any
	Execute(ctx context.Context, input json.RawMessage) (string, error)
}

// Registry holds registered tools and dispatches calls by name.
type Registry struct {
	tools map[string]Tool
	order []string
}

func NewRegistry(tools ...Tool) *Registry {
	r := &Registry{
		tools: make(map[string]Tool, len(tools)),
	}
	for _, t := range tools {
		r.tools[t.Name()] = t
		r.order = append(r.order, t.Name())
	}
	return r
}

// Names returns the names of all registered tools in registration order.
func (r *Registry) Names() []string {
	return r.order
}

// OpenAITools converts registered tools to SDK-compatible tool definitions.
func (r *Registry) OpenAITools() []responses.ToolUnionParam {
	params := make([]responses.ToolUnionParam, 0, len(r.tools))
	for _, name := range r.order {
		t := r.tools[name]
		params = append(params, responses.ToolUnionParam{
			OfFunction: &responses.FunctionToolParam{
				Name:        t.Name(),
				Description: openai.String(t.Description()),
				Parameters:  t.InputSchema(),
				Strict:      openai.Bool(true),
			},
		})
	}
	return params
}

// Execute dispatches a tool call by name.
func (r *Registry) Execute(ctx context.Context, name string, input json.RawMessage) (string, error) {
	t, ok := r.tools[name]
	if !ok {
		return "", fmt.Errorf("unknown tool: %s", name)
	}
	return t.Execute(ctx, input)
}
