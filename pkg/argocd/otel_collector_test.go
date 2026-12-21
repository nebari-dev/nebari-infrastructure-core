package argocd

import (
	"strings"
	"testing"

	"github.com/goccy/go-yaml"
)

// renderOtelBase renders the collector's base.yaml with the shared test data
// and parses it, so tests read the file only after template rendering. direct
// selects the per-provider kubelet scrape branch; it is ignored until the
// KubeletDirectScrape field exists on TemplateData and the template uses it.
func renderOtelBase(t *testing.T, direct bool) (raw string, values map[string]any) {
	t.Helper()
	_ = direct // wired to the KubeletDirectScrape field once it exists
	const path = "values/opentelemetry-collector/base.yaml"
	content, err := templates.ReadFile("templates/" + path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	processed, err := processTemplate(path, content, seamTemplateData())
	if err != nil {
		t.Fatalf("processTemplate(%s): %v", path, err)
	}
	if err := yaml.Unmarshal(processed, &values); err != nil {
		t.Fatalf("%s is not valid YAML after rendering: %v", path, err)
	}
	return string(processed), values
}

func TestOtelBase_RendersValidValues(t *testing.T) {
	tests := []struct {
		name   string
		direct bool
	}{
		{"proxied kubelet scrape", false},
		{"direct kubelet scrape", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, values := renderOtelBase(t, tt.direct)
			if strings.TrimSpace(raw) == "" {
				t.Fatal("rendered base.yaml is empty")
			}
			if len(values) == 0 {
				t.Fatal("rendered base.yaml parsed to no values")
			}
		})
	}
}
