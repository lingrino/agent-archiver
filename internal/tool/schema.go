package tool

import "github.com/invopop/jsonschema"

// GenerateJSONSchema returns a strict object schema for function parameters
// and structured responses. Keep nested object schemas inline.
func GenerateJSONSchema[T any]() map[string]any {
	reflector := jsonschema.Reflector{
		AllowAdditionalProperties: false,
		DoNotReference:            true,
	}
	var v T
	schema := reflector.Reflect(v)
	return map[string]any{
		"type":                 "object",
		"properties":           schema.Properties,
		"required":             schema.Required,
		"additionalProperties": false,
	}
}
