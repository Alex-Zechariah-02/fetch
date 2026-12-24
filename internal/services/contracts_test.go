// The OpenAPI contracts as the tests read them: parsed as YAML, so a contract
// that is indented or ordered differently reads the same.

package services

import (
	"os"
	"path/filepath"
	"testing"

	yaml "go.yaml.in/yaml/v4"
)

// contract holds the operations of an OpenAPI contract by path and method.
type contract struct {
	Paths map[string]map[string]contractOperation `yaml:"paths"`
}

type contractOperation struct {
	Parameters  []contractParameter `yaml:"parameters"`
	RequestBody struct {
		Content map[string]struct {
			Schema contractSchema `yaml:"schema"`
		} `yaml:"content"`
	} `yaml:"requestBody"`
}

type contractParameter struct {
	Name     string         `yaml:"name"`
	In       string         `yaml:"in"`
	Required bool           `yaml:"required"`
	Schema   contractSchema `yaml:"schema"`
}

type contractSchema struct {
	Description string                    `yaml:"description"`
	Properties  map[string]contractSchema `yaml:"properties"`
	Items       *contractSchema           `yaml:"items"`
	Required    []string                  `yaml:"required"`
	Enum        []string                  `yaml:"enum"`
	Default     any                       `yaml:"default"`
	MinLength   *int                      `yaml:"minLength"`
	MaxLength   *int                      `yaml:"maxLength"`
}

// enumLists returns every enum list in the document under node, wherever it
// stands: in operations, responses or components.
func enumLists(node *yaml.Node) [][]string {
	var lists [][]string
	for i, child := range node.Content {
		lists = append(lists, enumLists(child)...)
		// A mapping holds its keys and values in turn.
		if node.Kind != yaml.MappingNode || i%2 == 0 || node.Content[i-1].Value != "enum" {
			continue
		}
		if child.Kind == yaml.AliasNode {
			child = child.Alias
		}
		if child.Kind != yaml.SequenceNode {
			continue
		}
		var values []string
		for _, value := range child.Content {
			values = append(values, value.Value)
		}
		lists = append(lists, values)
	}
	return lists
}

// loadContract parses service's contract into target.
func loadContract(t *testing.T, service string, target any) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "openapi", service+".openapi.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Load(data, target); err != nil {
		t.Fatalf("the %s contract: %v", service, err)
	}
}

func readContract(t *testing.T, service string) contract {
	t.Helper()
	var parsed contract
	loadContract(t, service, &parsed)
	return parsed
}

// readOperation returns what service's contract declares for method on path.
func readOperation(t *testing.T, service, method, path string) contractOperation {
	t.Helper()
	operation, found := readContract(t, service).Paths[path][method]
	if !found {
		t.Fatalf("the %s contract declares no %s on %s", service, method, path)
	}
	return operation
}

// readBody returns the JSON body schema that service's contract declares for
// method on path.
func readBody(t *testing.T, service, method, path string) contractSchema {
	t.Helper()
	body, found := readOperation(t, service, method, path).RequestBody.Content["application/json"]
	if !found {
		t.Fatalf("the %s contract declares no JSON body for %s on %s", service, method, path)
	}
	return body.Schema
}

// queries returns the query parameters that the operation declares, by name.
func (o contractOperation) queries() map[string]contractParameter {
	declared := map[string]contractParameter{}
	for _, parameter := range o.Parameters {
		if parameter.In == "query" {
			declared[parameter.Name] = parameter
		}
	}
	return declared
}
