package master

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestOpenAPIContractIsWellFormed validates that contracts/openapi.yaml parses,
// declares the implemented v1 operations and that every referenced external
// example exists and is valid JSON.
func TestOpenAPIContractIsWellFormed(t *testing.T) {
	root := filepath.Join("..", "..", "contracts")
	raw, err := os.ReadFile(filepath.Join(root, "openapi.yaml"))
	if err != nil {
		t.Fatalf("read openapi.yaml: %v", err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("openapi.yaml is not valid YAML: %v", err)
	}
	paths, ok := doc["paths"].(map[string]any)
	if !ok {
		t.Fatalf("openapi.yaml missing paths")
	}
	required := map[string][]string{
		"/livez":                           {"get"},
		"/readyz":                          {"get"},
		"/api/v1/system/status":            {"get"},
		"/api/v1/sessions":                 {"post"},
		"/api/v1/me":                       {"get"},
		"/api/v1/me/password":              {"post"},
		"/api/v1/sessions/current":         {"delete"},
		"/api/v1/roles":                    {"get"},
		"/api/v1/roles/{id}":               {"put"},
		"/api/v1/audit-events":             {"get"},
		"/api/v1/idcs":                     {"get", "post"},
		"/api/v1/hosts":                    {"get", "post"},
		"/api/v1/hosts/{id}":               {"get"},
		"/api/v1/hosts/{id}/approve":       {"post"},
		"/api/v1/hosts/{id}/certificates":  {"post"},
		"/api/v1/hosts/{id}/disable":       {"post"},
		"/api/v1/runs/{id}":                {"get"},
		"/api/v1/discoveries":              {"post"},
		"/api/v1/candidates":               {"get"},
		"/api/v1/candidates/{id}":          {"get"},
		"/api/v1/candidates/{id}/recheck":  {"post"},
		"/api/v1/candidates/{id}/confirm":  {"post"},
		"/api/v1/clusters":                 {"get"},
		"/api/v1/clusters/{id}":            {"get"},
		"/api/v1/clusters/{id}/detach":     {"post"},
		"/api/v1/proxy-groups/{id}/detach": {"post"},
		"/api/v1/instances/{id}/reconcile": {"post"},
	}
	for path, methods := range required {
		item, ok := paths[path].(map[string]any)
		if !ok {
			t.Errorf("openapi.yaml missing path %s", path)
			continue
		}
		for _, method := range methods {
			op, ok := item[method].(map[string]any)
			if !ok {
				t.Errorf("openapi.yaml missing %s %s", method, path)
				continue
			}
			if _, ok := op["operationId"].(string); !ok {
				t.Errorf("%s %s missing operationId", method, path)
			}
			if _, ok := op["responses"]; !ok {
				t.Errorf("%s %s missing responses", method, path)
			}
		}
	}
	// Every externalValue must resolve to a valid JSON example file.
	for _, match := range regexpExternalValues(string(raw)) {
		full := filepath.Join(root, filepath.FromSlash(match))
		data, err := os.ReadFile(full)
		if err != nil {
			t.Errorf("missing example %s: %v", match, err)
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal(data, &obj); err != nil {
			t.Errorf("example %s is not valid JSON: %v", match, err)
			continue
		}
		if _, ok := obj["request_id"]; !ok {
			t.Errorf("example %s missing request_id", match)
		}
	}
}

func regexpExternalValues(raw string) []string {
	var out []string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "externalValue:") {
			continue
		}
		v := strings.TrimSpace(strings.TrimPrefix(line, "externalValue:"))
		v = strings.Trim(v, `"'`)
		if v != "" && !containsStringList(out, v) {
			out = append(out, v)
		}
	}
	return out
}

func containsStringList(list []string, item string) bool {
	for _, v := range list {
		if v == item {
			return true
		}
	}
	return false
}
