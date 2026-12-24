package nic

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/goccy/go-yaml"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/nebari-dev/nebari-infrastructure-core/pkg/config"
)

// schemasDir is the committed schema tree cmd/docgen generates. The test reads
// the committed files rather than regenerating, because those are the bytes the
// docs site and any editor fetch.
var schemasDir = filepath.Join("..", "..", "schemas")

// TestExampleConfigsMatchGeneratedSchemas validates every file under examples/
// against schemas/nebari-config.json, and each provider block within it against
// that provider's schema.
//
// The generated schemas are the primary artifact of the schema pipeline, and
// nothing else compares them to a real config: they are legal JSON Schema
// documents whether or not they describe the configs NIC accepts, so the drift
// gate passes on a schema that rejects everything. TestExampleConfigsValidate
// makes the argument for using examples/ as the corpus - they are the
// documented starting point, so a schema that disagrees with them is either a
// wrong schema or a broken example, and both are user-visible.
//
// This is a two-sided check. A schema that is too strict fails here (an
// inferred `required` on a field NIC defaults at runtime); so does a schema
// that is too loose, in the sense that a real config growing a key the schema
// closes out will fail as soon as an example uses it.
func TestExampleConfigsMatchGeneratedSchemas(t *testing.T) {
	// The same corpus TestExampleConfigsValidate holds to `nic validate`: the
	// documented examples, and the configs the deployment tests deploy.
	var paths []string
	for _, dir := range [][]string{{"examples"}, {".github", "fixtures", "deploy"}} {
		pattern := filepath.Join(append([]string{"..", ".."}, append(dir, "*.yaml")...)...)
		matched, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatalf("globbing %s: %v", pattern, err)
		}
		if len(matched) == 0 {
			t.Fatalf("no configs match %s; the glob or the layout changed", pattern)
		}
		paths = append(paths, matched...)
	}

	topLevel := compileSchema(t, filepath.Join(schemasDir, "nebari-config.json"))

	// Provider blocks are nested under their category, and the file each one
	// is documented by is named the way cmd/docgen's schemaFileName names it:
	// cluster and dns keep bare filenames, other categories are qualified.
	categories := map[string]string{
		"cluster":    "",
		"dns":        "",
		"repository": "repository-",
	}

	for _, path := range paths {
		// examples/ and the deploy fixtures share basenames.
		name := filepath.Join(filepath.Base(filepath.Dir(path)), filepath.Base(path))
		t.Run(name, func(t *testing.T) {
			doc := decodeYAMLAsJSON(t, path)

			if err := topLevel.Validate(doc); err != nil {
				t.Errorf("does not validate against schemas/nebari-config.json:\n%v", err)
			}

			root, ok := doc.(map[string]any)
			if !ok {
				t.Fatalf("example is %T, want a mapping", doc)
			}

			for category, prefix := range categories {
				block, ok := root[category].(map[string]any)
				if !ok {
					continue
				}
				for provider, providerCfg := range block {
					file := filepath.Join(schemasDir, "providers", prefix+provider+".json")
					if _, err := os.Stat(file); err != nil {
						t.Errorf("%s.%s has no generated schema at %s: %v", category, provider, file, err)
						continue
					}
					if err := compileSchema(t, file).Validate(providerCfg); err != nil {
						t.Errorf("%s.%s does not validate against %s:\n%v",
							category, provider, filepath.Base(file), err)
					}
				}
			}
		})
	}
}

// Required-ness in the schema is inferred from a yaml tag without ,omitempty,
// so a field NIC defaults or lets a user leave out, tagged without it, makes
// the schema reject a config the binary accepts. The examples only cover the
// fields they happen to use. Each case here leaves out a field that `nic
// validate` explicitly allows to be absent, checks NIC accepts the result, and
// then requires the schema to accept it too.
func TestSchemaAcceptsOptionalFieldsNICAccepts(t *testing.T) {
	ctx := context.Background()
	client, err := NewClient(ctx)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	topLevel := compileSchema(t, filepath.Join(schemasDir, "nebari-config.json"))

	tests := []struct {
		name    string
		example string
		mutate  func(t *testing.T, root map[string]any)
	}{
		{
			// Keyless IAM-role auth: a native AWS S3 target needs no static keys.
			name:    "S3 backup target without static keys on aws",
			example: "aws-config.yaml",
			mutate: func(t *testing.T, root map[string]any) {
				aws := providerBlock(t, root, "cluster", "aws")
				aws["longhorn"] = map[string]any{"enabled": true}
				root["backups"] = map[string]any{"longhorn": map[string]any{
					"enabled": true,
					"s3":      map[string]any{"bucket": "nebari-backups", "region": "us-west-2"},
					"schedules": map[string]any{
						"snapshot": map[string]any{"cron": "0 * * * *", "retain": 24, "concurrency": 2},
						"backup":   map[string]any{"cron": "0 3 * * *", "retain": 7, "concurrency": 2},
					},
				}}
			},
		},
		{
			// count may be left out of an autoscaled group, and min_instances
			// defaults to zero.
			name:    "autoscaled hetzner node group without count or min_instances",
			example: "hetzner-config.yaml",
			mutate: func(t *testing.T, root map[string]any) {
				groups, _ := providerBlock(t, root, "cluster", "hetzner")["node_groups"].(map[string]any)
				groups["workers"] = map[string]any{
					"instance_type": "cpx31",
					"autoscaling":   map[string]any{"enabled": true, "max_instances": 3},
				}
			},
		},
		{
			// A Kubernetes taint's value may be empty; only the key is checked.
			name:    "aws taint without a value",
			example: "aws-config.yaml",
			mutate: func(t *testing.T, root map[string]any) {
				groups, _ := providerBlock(t, root, "cluster", "aws")["node_groups"].(map[string]any)
				user, _ := groups["user"].(map[string]any)
				user["taints"] = []any{map[string]any{"key": "dedicated", "effect": "NO_SCHEDULE"}}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc := decodeYAMLAsJSON(t, filepath.Join("..", "..", "examples", tt.example))
			root, ok := doc.(map[string]any)
			if !ok {
				t.Fatalf("example is %T, want a mapping", doc)
			}
			tt.mutate(t, root)

			// NIC must accept the config, or the case is testing nothing.
			path := filepath.Join(t.TempDir(), "config.yaml")
			raw, err := yaml.Marshal(root)
			if err != nil {
				t.Fatalf("marshalling the modified example: %v", err)
			}
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatalf("writing %s: %v", path, err)
			}
			cfg, err := config.ParseConfig(ctx, path)
			if err != nil {
				t.Fatalf("ParseConfig: %v", err)
			}
			if err := client.Validate(ctx, cfg); err != nil {
				t.Fatalf("NIC rejects the case, so it proves nothing about the schema: %v", err)
			}

			if err := topLevel.Validate(doc); err != nil {
				t.Errorf("NIC accepts this config but nebari-config.json rejects it:\n%v", err)
			}
		})
	}
}

// An editor validates a config against the one schema its $schema line names,
// so nebari-config.json on its own has to reach inside the provider blocks.
// Each case breaks one example in a way only the provider's schema knows about,
// then validates against the top-level document alone. Before the provider
// blocks carried a $ref to their own schema, every one of these passed.
func TestTopLevelSchemaValidatesProviderBlocks(t *testing.T) {
	topLevel := compileSchema(t, filepath.Join(schemasDir, "nebari-config.json"))

	tests := []struct {
		name    string
		example string
		mutate  func(t *testing.T, root map[string]any)
	}{
		{
			name:    "typo'd cluster provider key",
			example: "aws-config.yaml",
			mutate: func(t *testing.T, root map[string]any) {
				providerBlock(t, root, "cluster", "aws")["regionn"] = "us-west-2"
			},
		},
		{
			name:    "wrong type for a cluster provider field",
			example: "aws-config.yaml",
			mutate: func(t *testing.T, root map[string]any) {
				providerBlock(t, root, "cluster", "aws")["node_groups"] = "general"
			},
		},
		{
			name:    "typo'd DNS provider key",
			example: "aws-config-with-dns.yaml",
			mutate: func(t *testing.T, root map[string]any) {
				providerBlock(t, root, "dns", "cloudflare")["zone"] = "example.com"
			},
		},
		{
			name:    "typo'd repository provider key",
			example: "local-config.yaml",
			mutate: func(t *testing.T, root map[string]any) {
				providerBlock(t, root, "repository", "local")["brnach"] = "main"
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc := decodeYAMLAsJSON(t, filepath.Join("..", "..", "examples", tt.example))
			root, ok := doc.(map[string]any)
			if !ok {
				t.Fatalf("example is %T, want a mapping", doc)
			}

			// The unmodified example must pass, or a failure below proves nothing.
			if err := topLevel.Validate(doc); err != nil {
				t.Fatalf("%s must validate before it is broken: %v", tt.example, err)
			}

			tt.mutate(t, root)
			if err := topLevel.Validate(doc); err == nil {
				t.Error("nebari-config.json accepted a broken provider block; " +
					"the provider wrappers no longer $ref the provider schemas")
			}
		})
	}
}

// providerBlock returns root[category][provider] as a mapping, failing the test
// if the example does not have one.
func providerBlock(t *testing.T, root map[string]any, category, provider string) map[string]any {
	t.Helper()

	block, ok := root[category].(map[string]any)
	if !ok {
		t.Fatalf("example has no %s block", category)
	}
	cfg, ok := block[provider].(map[string]any)
	if !ok {
		// A block written as `local: {}` decodes as an empty mapping; a bare
		// `local:` decodes as nil, so normalize it rather than skipping.
		if block[provider] != nil {
			t.Fatalf("%s.%s is %T, want a mapping", category, provider, block[provider])
		}
		cfg = map[string]any{}
		block[provider] = cfg
	}
	return cfg
}

// compileSchema loads one generated schema document.
func compileSchema(t *testing.T, path string) *jsonschema.Schema {
	t.Helper()

	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("parsing %s: %v", path, err)
	}

	c := jsonschema.NewCompiler()
	if err := c.AddResource(path, doc); err != nil {
		t.Fatalf("adding %s: %v", path, err)
	}
	schema, err := c.Compile(path)
	if err != nil {
		// A compile failure means the document itself is not valid JSON Schema
		// for the draft it declares, which is worth failing loudly on.
		t.Fatalf("compiling %s: %v", path, err)
	}
	return schema
}

// decodeYAMLAsJSON reads a YAML config into the shape the validator expects.
// The round-trip through JSON is what normalizes YAML-only types (timestamps,
// non-string keys) into the JSON data model the schema is written against.
func decodeYAMLAsJSON(t *testing.T, path string) any {
	t.Helper()

	raw, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}

	var parsed any
	if err := yaml.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("parsing %s: %v", path, err)
	}

	encoded, err := json.Marshal(parsed)
	if err != nil {
		t.Fatalf("re-encoding %s as JSON: %v", path, err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(encoded))
	if err != nil {
		t.Fatalf("decoding %s: %v", path, err)
	}
	return doc
}
