package mcpapi

import (
	"encoding/json"
	"log/slog"
	"slices"
	"strings"

	"runisle/contracts"
	"runisle/internal/platform"
)

type ToolSummary struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type ToolCatalogue struct {
	Endpoint string        `json:"endpoint"`
	Versions []string      `json:"protocol_versions"`
	Tools    []ToolSummary `json:"tools"`
}

type ToolSchemas struct {
	Input  json.RawMessage `json:"input_schema"`
	Output json.RawMessage `json:"output_schema"`
}

func ReadToolCatalogue(service *platform.Service, registry *contracts.Registry, logger *slog.Logger, actor platform.Actor) (ToolCatalogue, error) {
	api, err := loadTools(service, registry, logger)
	if err != nil {
		return ToolCatalogue{}, err
	}
	catalogue := ToolCatalogue{Endpoint: "/mcp", Versions: []string{ModernProtocol, LegacyProtocol}, Tools: []ToolSummary{}}
	for name, entry := range api.tools {
		if api.permitted(actor, entry) != nil {
			continue
		}
		definition, _ := registry.Definition(name)
		catalogue.Tools = append(catalogue.Tools, ToolSummary{Name: name, Description: definition.Description})
	}
	slices.SortFunc(catalogue.Tools, func(a, b ToolSummary) int { return strings.Compare(a.Name, b.Name) })
	return catalogue, nil
}

func ReadToolSchemas(service *platform.Service, registry *contracts.Registry, logger *slog.Logger, actor platform.Actor, name string) (ToolSchemas, error) {
	api, err := loadTools(service, registry, logger)
	if err != nil {
		return ToolSchemas{}, err
	}
	entry, ok := api.tools[name]
	if !ok || api.permitted(actor, entry) != nil {
		return ToolSchemas{}, platform.NotFound()
	}
	definition, _ := registry.Definition(name)
	return ToolSchemas{Input: definition.Input, Output: definition.Output}, nil
}
