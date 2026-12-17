package contracts

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestPublishedMCPFlows(t *testing.T) {
	registry, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	type inputExample struct {
		Name      string         `json:"name"`
		Tool      string         `json:"tool"`
		Arguments map[string]any `json:"arguments"`
	}
	for _, filename := range []string{"mcp-session-flow.json", "mcp-environment-e2e-flow.json"} {
		t.Run(filename, func(t *testing.T) {
			file, err := os.Open(filepath.Join("..", "examples", filename))
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			var flow struct {
				Steps    []inputExample `json:"steps"`
				Positive []inputExample `json:"positive_cases"`
				Negative []inputExample `json:"negative_cases"`
				Output   []struct {
					Name  string         `json:"name"`
					Tool  string         `json:"tool"`
					Value map[string]any `json:"value"`
					Valid *bool          `json:"expected_valid"`
				} `json:"output_cases"`
			}
			decoder := json.NewDecoder(file)
			decoder.UseNumber()
			if err := decoder.Decode(&flow); err != nil {
				t.Fatal(err)
			}
			if len(flow.Steps) == 0 {
				t.Fatal("flow has no steps")
			}
			checkInput := func(t *testing.T, example inputExample, valid bool) {
				t.Helper()
				if !valid && example.Tool == "image_catalog_register" {
					if _, exists := registry.Definition(example.Tool); exists || registry.ValidateInput("admin_image_catalog_register", example.Arguments) == nil {
						t.Fatal("retired image contract is exposed or an unsafe admin request was accepted")
					}
					return
				}
				if _, exists := registry.Definition(example.Tool); !exists {
					t.Fatalf("unknown tool %q", example.Tool)
				}
				if err := registry.ValidateInput(example.Tool, example.Arguments); (err == nil) != valid {
					t.Fatalf("%s input: want valid=%t, got %v", example.Tool, valid, err)
				}
			}
			for i, step := range flow.Steps {
				t.Run(fmt.Sprintf("step_%02d_%s", i+1, step.Tool), func(t *testing.T) {
					checkInput(t, step, true)
				})
			}
			for _, example := range flow.Positive {
				t.Run(example.Name, func(t *testing.T) { checkInput(t, example, true) })
			}
			for _, example := range flow.Negative {
				t.Run(example.Name, func(t *testing.T) { checkInput(t, example, false) })
			}
			for _, example := range flow.Output {
				t.Run(example.Name, func(t *testing.T) {
					if _, exists := registry.Definition(example.Tool); !exists || example.Valid == nil {
						t.Fatalf("invalid output fixture for %q", example.Tool)
					}
					if err := registry.ValidateOutput(example.Tool, example.Value); (err == nil) != *example.Valid {
						t.Fatalf("%s output: want valid=%t, got %v", example.Tool, *example.Valid, err)
					}
				})
			}
		})
	}
}
