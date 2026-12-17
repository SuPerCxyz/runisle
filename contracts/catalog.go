package contracts

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"time"

	"github.com/dlclark/regexp2"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

//go:embed mcp-tools.json
var catalogueJSON []byte

// The fixed-asset admin REST endpoints retain the V3 wire shape. They are
// never part of MCP tool registration or discovery.
//
//go:embed admin-images.json
var adminImagesJSON []byte

type Definition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Input       json.RawMessage `json:"inputSchema"`
	Output      json.RawMessage `json:"outputSchema"`
	Annotations json.RawMessage `json:"annotations"`
	Policy      struct {
		Scopes   []string `json:"required_scopes"`
		Approval string   `json:"approval"`
	} `json:"x-runisle"`
}

type Registry struct {
	definitions map[string]Definition
	admin       map[string]Definition
	schemas     map[string][2]*jsonschema.Schema
}

func Load() (*Registry, error) {
	var catalogue struct {
		Count int          `json:"tool_count"`
		Tools []Definition `json:"tools"`
	}
	if err := json.Unmarshal(catalogueJSON, &catalogue); err != nil {
		return nil, err
	}
	registry := &Registry{definitions: make(map[string]Definition), schemas: make(map[string][2]*jsonschema.Schema)}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	compiler.AssertFormat()
	compiler.UseLoader(jsonschema.SchemeURLLoader{})
	compiler.UseRegexpEngine(compileRegex)
	var admin map[string]Definition
	if err := json.Unmarshal(adminImagesJSON, &admin); err != nil {
		return nil, err
	}
	registry.admin = admin
	for name, d := range admin {
		d.Name = name
		catalogue.Tools = append(catalogue.Tools, d)
	}
	for _, tool := range catalogue.Tools {
		if _, exists := registry.schemas[tool.Name]; exists {
			return nil, fmt.Errorf("duplicate contract: %s", tool.Name)
		}
		var schemas [2]*jsonschema.Schema
		for i, raw := range []json.RawMessage{tool.Input, tool.Output} {
			value, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
			if err != nil {
				return nil, fmt.Errorf("decode contract %s: %w", tool.Name, err)
			}
			schemaURL := fmt.Sprintf("https://contracts.runisle.invalid/%s/%d", tool.Name, i)
			if err := compiler.AddResource(schemaURL, value); err != nil {
				return nil, fmt.Errorf("load contract %s: %w", tool.Name, err)
			}
			schemas[i], err = compiler.Compile(schemaURL)
			if err != nil {
				return nil, fmt.Errorf("compile contract %s: %w", tool.Name, err)
			}
		}
		if _, internal := registry.admin[tool.Name]; !internal {
			if len(tool.Policy.Scopes) == 0 || tool.Policy.Approval == "" {
				return nil, fmt.Errorf("missing V4 policy: %s", tool.Name)
			}
			registry.definitions[tool.Name] = tool
		}
		registry.schemas[tool.Name] = schemas
	}
	if len(registry.definitions) != catalogue.Count {
		return nil, fmt.Errorf("contract count does not match catalogue")
	}
	return registry, nil
}

type boundedRegexp struct{ *regexp2.Regexp }

func (r boundedRegexp) MatchString(value string) bool {
	matched, err := r.Regexp.MatchString(value)
	return err == nil && matched
}

func compileRegex(pattern string) (jsonschema.Regexp, error) {
	if re, err := regexp.Compile(pattern); err == nil {
		return re, nil
	}
	re, err := regexp2.Compile(pattern, regexp2.ECMAScript)
	if err != nil {
		return nil, err
	}
	re.MatchTimeout = 100 * time.Millisecond
	return boundedRegexp{re}, nil
}

func Decode(r io.Reader) (any, error) {
	decoder := json.NewDecoder(r)
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("request must contain a single JSON value")
	}
	return value, nil
}

func (r *Registry) Definition(name string) (Definition, bool) {
	definition, ok := r.definitions[name]
	return definition, ok
}

func (r *Registry) HTTPDefinition(name string) (Definition, bool) {
	if def, ok := r.admin[name]; ok {
		return def, true
	}
	return r.Definition(name)
}

func (r *Registry) ValidateInput(name string, data any) error { return r.validate(name, 0, data) }

func (r *Registry) ValidateOutput(name string, data any) error { return r.validate(name, 1, data) }

func (r *Registry) validate(name string, index int, data any) error {
	schemas, exists := r.schemas[name]
	if !exists {
		return fmt.Errorf("unknown tool schema: %s", name)
	}
	return schemas[index].Validate(data)
}

type Result struct {
	Status    string `json:"status"`
	RequestID string `json:"request_id"`
	Data      any    `json:"data"`
	Error     any    `json:"error"`
}
