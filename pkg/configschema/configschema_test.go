package configschema

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// reflectTypeOf keeps the tests reading as values rather than reflect calls.
func reflectTypeOf(v any) reflect.Type { return reflect.TypeOf(v) }

func keysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Sample exercises the reflector settings: a yaml-tagged field, an optional
// one, and a named struct that should land in $defs under a package-qualified
// key. Exported deliberately - AddGoComments collects doc comments for
// exported types only, so an unexported fixture would silently carry no
// descriptions and make TestGenerateIncludesGodocDescriptions untestable.
type Sample struct {
	// Name identifies the thing.
	Name string `yaml:"name"`

	// Nickname is optional.
	Nickname string `yaml:"nickname,omitempty"`

	Nested Nested `yaml:"Nested,omitempty"`
}

type Nested struct {
	Value string `yaml:"value,omitempty"`
}

// InlineHolder mirrors the shape that made the top-level schema unsatisfiable:
// a struct whose only field is an inline map. invopop reports the field as
// embedded and then declines to walk it, because it is not a struct.
type InlineHolder struct {
	Providers map[string]any `yaml:",inline"`
}

func generate(t *testing.T, v any, opts Options) map[string]any {
	t.Helper()

	data, err := Generate(context.Background(), reflectTypeOf(v), FormatJSON, opts)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("unmarshalling generated schema: %v", err)
	}
	return doc
}

func TestGenerateReadsYAMLTagsAndInfersRequired(t *testing.T) {
	doc := generate(t, Sample{}, Options{Title: "Sample"})

	if got := doc["title"]; got != "Sample" {
		t.Errorf("title = %v, want Sample", got)
	}

	defs, ok := doc["$defs"].(map[string]any)
	if !ok {
		t.Fatalf("no $defs in %v", doc)
	}

	// The Namer package-qualifies named struct types so same-named types from
	// different packages cannot merge into one entry.
	def, ok := defs["configschema.Sample"].(map[string]any)
	if !ok {
		t.Fatalf("$defs has no configschema.Sample (keys: %v)", keysOf(defs))
	}

	props, ok := def["properties"].(map[string]any)
	if !ok {
		t.Fatalf("Sample has no properties: %v", def)
	}
	// Field names come from the yaml tag, not the Go field or a json tag.
	for _, want := range []string{"name", "nickname", "Nested"} {
		if _, ok := props[want]; !ok {
			t.Errorf("property %q missing (got %v)", want, keysOf(props))
		}
	}

	// Required is inferred from the absence of `,omitempty`.
	required, _ := def["required"].([]any)
	if len(required) != 1 || required[0] != "name" {
		t.Errorf("required = %v, want [name]", required)
	}

	if closed, ok := def["additionalProperties"]; !ok || closed != false {
		t.Errorf("additionalProperties = %v, want false", closed)
	}
}

func TestGenerateIncludesGodocDescriptions(t *testing.T) {
	// PackagePaths are module-relative, so they only resolve on disk from the
	// module root - which is exactly why callers must pin the working
	// directory (see cmd/docgen's pushDir).
	t.Chdir("../..")

	doc := generate(t, Sample{}, Options{PackagePaths: []string{"pkg/configschema"}})

	defs := doc["$defs"].(map[string]any)
	def := defs["configschema.Sample"].(map[string]any)
	props := def["properties"].(map[string]any)
	name := props["name"].(map[string]any)

	if desc, _ := name["description"].(string); !strings.Contains(desc, "identifies the thing") {
		t.Errorf("godoc description did not reach the schema, got %q", desc)
	}
}

// An absolute PackagePaths entry walks the right files and matches no import
// path, so every schema generates and validates while carrying no descriptions
// at all. Nothing else signals it, so Generate refuses it.
//
// The path used is this package's own directory, which exists: without the
// guard, generation succeeds and emits a schema with no descriptions - the
// silent case the guard exists for - rather than failing on a missing path.
func TestGenerateRejectsAbsolutePackagePaths(t *testing.T) {
	self, err := filepath.Abs(".")
	if err != nil {
		t.Fatalf("resolving the package directory: %v", err)
	}

	_, err = Generate(context.Background(), reflectTypeOf(Sample{}), FormatJSON, Options{
		PackagePaths: []string{self},
	})
	if err == nil {
		t.Fatal("an absolute package path must be an error, not silently description-less output")
	}
	if !strings.Contains(err.Error(), "module-relative") {
		t.Errorf("the error should say what is wrong with the path, got: %v", err)
	}
}

// Without InlineMaps, a struct carrying only an inline map reflects as a closed
// object with no properties - a schema nothing can satisfy.
func TestGenerateInlineMapWithoutOverrideIsUnsatisfiable(t *testing.T) {
	doc := generate(t, InlineHolder{}, Options{})

	defs := doc["$defs"].(map[string]any)
	def := defs["configschema.InlineHolder"].(map[string]any)

	props, _ := def["properties"].(map[string]any)
	if len(props) != 0 {
		t.Errorf("expected the inline map to reflect as no properties, got %v", keysOf(props))
	}
	if def["additionalProperties"] != false {
		t.Errorf("expected the empty object to be closed, got %v", def["additionalProperties"])
	}
}

func TestGenerateInlineMapsDescribesTheMap(t *testing.T) {
	tests := []struct {
		name string
		spec InlineMap
		// wantNames is the propertyNames enum; nil means no propertyNames.
		wantNames []any
		// wantOne says whether min/maxProperties are pinned to 1.
		wantOne bool
		// wantRefs maps each key given its own property to that property's
		// $ref; nil means the definition has no properties.
		wantRefs map[string]string
	}{
		{
			name:      "allowed keys, exactly one",
			spec:      InlineMap{AllowedKeys: []string{"aws", "local"}, ExactlyOne: true},
			wantNames: []any{"aws", "local"},
			wantOne:   true,
		},
		{
			name:    "no allowed keys permits any key",
			spec:    InlineMap{ExactlyOne: true},
			wantOne: true,
		},
		{
			name:      "without ExactlyOne any number of keys may appear",
			spec:      InlineMap{AllowedKeys: []string{"aws"}},
			wantNames: []any{"aws"},
		},
		{
			name: "value refs point each key at its own schema",
			spec: InlineMap{
				AllowedKeys: []string{"aws", "local"},
				ExactlyOne:  true,
				ValueRefs:   map[string]string{"local": "providers/local.json", "aws": "providers/aws.json"},
			},
			wantNames: []any{"aws", "local"},
			wantOne:   true,
			wantRefs:  map[string]string{"aws": "providers/aws.json", "local": "providers/local.json"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc := generate(t, InlineHolder{}, Options{
				InlineMaps: map[string]InlineMap{"configschema.InlineHolder": tt.spec},
			})
			def := doc["$defs"].(map[string]any)["configschema.InlineHolder"].(map[string]any)

			if ap, ok := def["additionalProperties"].(map[string]any); !ok || ap["type"] != "object" {
				t.Errorf("additionalProperties = %v, want a schema of type object", def["additionalProperties"])
			}

			// The reflected property set is empty; it must be dropped rather
			// than marshal as {} ("this object has no fields"), and only
			// reappear to carry ValueRefs.
			props, hasProps := def["properties"].(map[string]any)
			if tt.wantRefs == nil && hasProps {
				t.Errorf("properties = %v, want none", def["properties"])
			}
			if tt.wantRefs != nil {
				if got := keysOf(props); !reflect.DeepEqual(got, keysOf(toAny(tt.wantRefs))) {
					t.Errorf("properties = %v, want %v", got, keysOf(toAny(tt.wantRefs)))
				}
				for k, want := range tt.wantRefs {
					if p, _ := props[k].(map[string]any); p["$ref"] != want {
						t.Errorf("properties.%s = %v, want $ref %s", k, props[k], want)
					}
				}
			}

			var gotNames []any
			if names, ok := def["propertyNames"].(map[string]any); ok {
				gotNames, _ = names["enum"].([]any)
			}
			if !reflect.DeepEqual(gotNames, tt.wantNames) {
				t.Errorf("propertyNames enum = %v, want %v", gotNames, tt.wantNames)
			}

			minP, hasMin := def["minProperties"]
			maxP, hasMax := def["maxProperties"]
			if tt.wantOne && (minP != float64(1) || maxP != float64(1)) {
				t.Errorf("ExactlyOne should pin min/max to 1, got min=%v max=%v", minP, maxP)
			}
			if !tt.wantOne && (hasMin || hasMax) {
				t.Errorf("without ExactlyOne there must be no count bounds, got min=%v max=%v", minP, maxP)
			}
		})
	}
}

// toAny widens a map's value type so keysOf can list its keys.
func toAny(m map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// A name that matches no definition is ignored: the type may not be reachable
// from the root being generated.
func TestGenerateInlineMapsIgnoresUnknownNames(t *testing.T) {
	doc := generate(t, InlineHolder{}, Options{
		InlineMaps: map[string]InlineMap{"configschema.doesNotExist": {ExactlyOne: true}},
	})
	if _, ok := doc["$defs"]; !ok {
		t.Error("an unmatched InlineMaps entry must not prevent generation")
	}
}

func TestFormatString(t *testing.T) {
	tests := []struct {
		name   string
		format Format
		want   string
	}{
		{"json", FormatJSON, "json"},
		{"unknown value", Format(99), "unknown"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.format.String(); got != tt.want {
				t.Errorf("Format(%d).String() = %q, want %q", tt.format, got, tt.want)
			}
		})
	}
}

func TestGenerateRejectsUnknownFormat(t *testing.T) {
	_, err := Generate(context.Background(), reflectTypeOf(Sample{}), Format(99), Options{})
	if err == nil {
		t.Fatal("an unknown format must be an error")
	}
	if !strings.Contains(err.Error(), "unknown format") {
		t.Errorf("unexpected error: %v", err)
	}
}
