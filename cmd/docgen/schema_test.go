package main

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nebari-dev/nebari-infrastructure-core/pkg/nic"
)

// readSchema decodes a generated schema file into a generic map.
func readSchema(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("unmarshalling %s: %v", path, err)
	}
	return doc
}

func TestGenerateSchemasWritesRegisteredProviders(t *testing.T) {
	outDir := t.TempDir()

	if err := generateSchemas(context.Background(), "../..", outDir, "", "v1.2.3"); err != nil {
		t.Fatalf("generateSchemas: %v", err)
	}

	manifest := readSchema(t, filepath.Join(outDir, "manifest.json"))

	if got := manifest["version"]; got != "v1.2.3" {
		t.Errorf("manifest version = %v, want v1.2.3", got)
	}
	if got := manifest["top_level"]; got != "nebari-config.json" {
		t.Errorf("manifest top_level = %v, want nebari-config.json", got)
	}
	if manifest["_comment"] != manifestComment {
		t.Errorf("manifest _comment = %v, want the generated-file marker", manifest["_comment"])
	}

	// Every provider the manifest advertises must have a file behind it - a
	// consumer reads manifest.json first and then follows those names.
	for _, key := range []string{"providers", "dns", "repository"} {
		names, ok := manifest[key].([]any)
		if !ok {
			t.Fatalf("manifest %s is %T, want a list", key, manifest[key])
		}
		if len(names) == 0 {
			t.Errorf("manifest %s is empty; the registry should always yield at least one", key)
		}
		group := key
		if group == "providers" {
			group = "cluster" // "providers" is the cluster list under its legacy name
		}
		for _, n := range names {
			path := filepath.Join(outDir, "providers", schemaFileName(group, n.(string)))
			if _, err := os.Stat(path); err != nil {
				t.Errorf("manifest lists %s/%v but %s is missing: %v", key, n, path, err)
			}
		}
	}
}

// The whole point of routing through the registry rather than a hard-coded
// list is that a newly registered provider cannot be silently missing from the
// output. Assert the manifest and the registry agree.
func TestGenerateSchemasCoversEveryRegisteredProvider(t *testing.T) {
	outDir := t.TempDir()

	if err := generateSchemas(context.Background(), "../..", outDir, "", ""); err != nil {
		t.Fatalf("generateSchemas: %v", err)
	}

	manifest := readSchema(t, filepath.Join(outDir, "manifest.json"))

	entries, err := os.ReadDir(filepath.Join(outDir, "providers"))
	if err != nil {
		t.Fatalf("reading providers dir: %v", err)
	}

	want := len(manifest["providers"].([]any)) +
		len(manifest["dns"].([]any)) +
		len(manifest["repository"].([]any))
	if len(entries) != want {
		t.Errorf("wrote %d provider schemas but the manifest lists %d", len(entries), want)
	}
}

func TestGenerateSchemasProviderFilterSkipsTopLevel(t *testing.T) {
	outDir := t.TempDir()

	if err := generateSchemas(context.Background(), "../..", outDir, "aws", ""); err != nil {
		t.Fatalf("generateSchemas: %v", err)
	}

	if _, err := os.Stat(filepath.Join(outDir, "providers", "aws.json")); err != nil {
		t.Errorf("aws.json not written under a -schema-providers=aws run: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "providers", "hetzner.json")); !os.IsNotExist(err) {
		t.Errorf("hetzner.json written despite the filter (err = %v)", err)
	}

	// A partial run must not touch the manifest or top-level schema: neither
	// can be regenerated correctly from a subset of providers, and rewriting
	// them would drop the filtered-out entries.
	for _, name := range []string{"manifest.json", "nebari-config.json"} {
		if _, err := os.Stat(filepath.Join(outDir, name)); !os.IsNotExist(err) {
			t.Errorf("%s rewritten by a filtered run (err = %v)", name, err)
		}
	}
}

// The enum/default constraints the markdown emitter reads out of `jsonschema`
// tags must also land in the schema. This is the shared contract between the
// two emitters; see constraintSuffix.
func TestGenerateSchemasCarriesTagConstraints(t *testing.T) {
	outDir := t.TempDir()

	if err := generateSchemas(context.Background(), "../..", outDir, "", ""); err != nil {
		t.Fatalf("generateSchemas: %v", err)
	}

	doc := readSchema(t, filepath.Join(outDir, "providers", "aws.json"))
	defs, ok := doc["$defs"].(map[string]any)
	if !ok {
		t.Fatalf("aws.json has no $defs")
	}

	// $defs keys are package-qualified (e.g. "aws.Taint") so same-named types
	// from different packages don't collide.
	var taint map[string]any
	for name, def := range defs {
		if strings.HasSuffix(name, ".Taint") {
			taint, _ = def.(map[string]any)
		}
	}
	if taint == nil {
		t.Fatalf("no *.Taint definition in aws.json $defs (keys: %v)", slices.Sorted(maps.Keys(defs)))
	}

	props := taint["properties"].(map[string]any)
	effect := props["effect"].(map[string]any)
	enum, ok := effect["enum"].([]any)
	if !ok {
		t.Fatalf("taint.effect has no enum: %v", effect)
	}
	want := []string{"NO_SCHEDULE", "NO_EXECUTE", "PREFER_NO_SCHEDULE"}
	if len(enum) != len(want) {
		t.Fatalf("taint.effect enum = %v, want %v", enum, want)
	}
	for i, v := range want {
		if enum[i] != v {
			t.Errorf("taint.effect enum[%d] = %v, want %s", i, enum[i], v)
		}
	}
}

// Field descriptions come from godoc, which invopop/jsonschema only associates
// with a type when it is handed a *module-relative* package path - it uses the
// same string as the directory to walk and as the import-path suffix. Hand it
// an absolute path and every schema still generates, still validates, and
// silently carries no descriptions at all. Nothing else in the pipeline
// notices, so assert on a description directly.
func TestGenerateSchemasIncludesGodocDescriptions(t *testing.T) {
	outDir := t.TempDir()

	if err := generateSchemas(context.Background(), "../..", outDir, "", ""); err != nil {
		t.Fatalf("generateSchemas: %v", err)
	}

	doc := readSchema(t, filepath.Join(outDir, "providers", "local.json"))
	defs := doc["$defs"].(map[string]any)

	var described int
	for name, def := range defs {
		d, ok := def.(map[string]any)
		if !ok {
			continue
		}
		if desc, _ := d["description"].(string); desc != "" {
			described++
			continue
		}
		t.Logf("%s has no description", name)
	}

	if described == 0 {
		t.Errorf("no type in local.json carries a godoc description; AddGoComments was given paths it could not match")
	}
}

func TestParseFilter(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want map[string]struct{}
	}{
		{"empty means all", "", nil},
		{"single", "aws", map[string]struct{}{"aws": {}}},
		{"trims whitespace", " aws , hetzner ", map[string]struct{}{"aws": {}, "hetzner": {}}},
		{"drops empty entries", "aws,,hetzner,", map[string]struct{}{"aws": {}, "hetzner": {}}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseFilter(tt.raw)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("parseFilter(%q) = %v, want %v", tt.raw, got, tt.want)
			}
		})
	}
}

func TestAccepts(t *testing.T) {
	// A bare name cannot distinguish cluster/local from repository/local, so
	// it selects both; qualifying it selects exactly one.
	tests := []struct {
		name        string
		filter      map[string]struct{}
		group, prov string
		want        bool
	}{
		{"nil filter accepts every provider", nil, "cluster", "anything", true},
		{"unlisted provider is rejected", map[string]struct{}{"aws": {}}, "cluster", "hetzner", false},
		{"listed provider is accepted", map[string]struct{}{"aws": {}}, "cluster", "aws", true},
		{"bare name selects the cluster provider", map[string]struct{}{"local": {}}, "cluster", "local", true},
		{"bare name selects the repository provider", map[string]struct{}{"local": {}}, "repository", "local", true},
		{"qualified name selects its own category", map[string]struct{}{"repository/local": {}}, "repository", "local", true},
		{"qualified name does not select another category", map[string]struct{}{"repository/local": {}}, "cluster", "local", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := accepts(tt.filter, tt.group, tt.prov); got != tt.want {
				t.Errorf("accepts(%v, %q, %q) = %v, want %v", tt.filter, tt.group, tt.prov, got, tt.want)
			}
		})
	}
}

// A typo'd -schema-providers used to write nothing, exit 0, and print the full
// provider list as though it had regenerated it.
func TestCheckFilterMatches(t *testing.T) {
	names := map[string][]string{
		"cluster":    {"aws", "local"},
		"repository": {"local"},
	}

	tests := []struct {
		name   string
		filter map[string]struct{}
		// wantErr lists substrings the error must contain; nil means no error.
		wantErr []string
	}{
		{name: "empty filter means all providers", filter: nil},
		{name: "known bare name", filter: map[string]struct{}{"aws": {}}},
		{name: "known qualified name", filter: map[string]struct{}{"repository/local": {}}},
		{
			name:    "unknown name names the offender and the known providers",
			filter:  map[string]struct{}{"bogusname": {}},
			wantErr: []string{"bogusname", "cluster/aws", "repository/local"},
		},
		{
			name:    "a qualified name in the wrong category is unknown",
			filter:  map[string]struct{}{"repository/aws": {}},
			wantErr: []string{"repository/aws"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkFilterMatches(tt.filter, names)
			if tt.wantErr == nil {
				if err != nil {
					t.Errorf("unexpected error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("an unmatched filter entry must be an error, not a silent no-op")
			}
			for _, want := range tt.wantErr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not mention %q", err, want)
				}
			}
		})
	}
}

// cluster and dns are both bare-named groups, so a DNS provider sharing a
// cluster provider's name silently overwrote its schema.
func TestCheckSchemaNameCollisions(t *testing.T) {
	ok := map[string][]string{
		"cluster":    {"aws", "local"},
		"dns":        {"cloudflare"},
		"repository": {"local", "existing"},
	}
	if err := checkSchemaNameCollisions(ok); err != nil {
		t.Errorf("the shipped provider set must not collide: %v", err)
	}

	// cluster/local vs repository/local is fine - the category qualifies the
	// filename. cluster/aws vs dns/aws is not: both are bare.
	clash := map[string][]string{
		"cluster": {"aws"},
		"dns":     {"aws"},
	}
	err := checkSchemaNameCollisions(clash)
	if err == nil {
		t.Fatal("a cluster/dns name clash must be an error; one schema would overwrite the other")
	}
	if !strings.Contains(err.Error(), "aws.json") {
		t.Errorf("the error should name the contested file, got: %v", err)
	}
}

// The checker above is only useful if generation calls it. Drive a collision
// through the generator itself, with a provider set the shipped registry does
// not have, and check it fails before writing anything.
func TestGenerateSchemasRejectsNameCollisions(t *testing.T) {
	outDir := t.TempDir()
	clash := &nic.ConfigTypes{
		Cluster: map[string]reflect.Type{"aws": reflect.TypeFor[struct{}]()},
		DNS:     map[string]reflect.Type{"aws": reflect.TypeFor[struct{}]()},
	}

	err := generateSchemasInRoot(context.Background(), outDir, "", "", clash)
	if err == nil {
		t.Fatal("generation must fail when a cluster and a DNS provider share a name")
	}
	if !strings.Contains(err.Error(), "aws.json") {
		t.Errorf("the error should name the contested file, got: %v", err)
	}

	entries, readErr := os.ReadDir(filepath.Join(outDir, "providers"))
	if readErr != nil {
		t.Fatalf("reading providers dir: %v", readErr)
	}
	if len(entries) != 0 {
		t.Errorf("a colliding run wrote %d provider schemas; it must write none", len(entries))
	}
}

// TestExampleConfigsMatchGeneratedSchemas only feeds valid configs to the
// committed files, so a generator that stopped constraining the provider
// wrappers would pass it. Assert the wrappers in a fresh nebari-config.json say
// what the validator enforces: exactly one provider, named from the registry,
// whose block is checked against that provider's own schema.
func TestGenerateSchemasDescribesProviderWrappers(t *testing.T) {
	ctx := context.Background()
	outDir := t.TempDir()

	if err := generateSchemas(ctx, "../..", outDir, "", ""); err != nil {
		t.Fatalf("generateSchemas: %v", err)
	}
	defs, ok := readSchema(t, filepath.Join(outDir, "nebari-config.json"))["$defs"].(map[string]any)
	if !ok {
		t.Fatal("nebari-config.json has no $defs")
	}

	client, err := nic.NewClient(ctx)
	if err != nil {
		t.Fatalf("nic.NewClient: %v", err)
	}

	for _, c := range categoryTable(client.RegisteredConfigTypes(ctx)) {
		t.Run(c.group, func(t *testing.T) {
			def, ok := defs[c.defName].(map[string]any)
			if !ok {
				t.Fatalf("$defs has no %s", c.defName)
			}

			if def["minProperties"] != float64(1) || def["maxProperties"] != float64(1) {
				t.Errorf("%s must hold exactly one provider, got minProperties=%v maxProperties=%v",
					c.defName, def["minProperties"], def["maxProperties"])
			}

			want := sortedKeys(c.types)
			var enum []string
			if names, ok := def["propertyNames"].(map[string]any); ok {
				for _, n := range names["enum"].([]any) {
					enum = append(enum, n.(string))
				}
			}
			if !slices.Equal(enum, want) {
				t.Errorf("%s propertyNames.enum = %v, want the registered %s providers %v",
					c.defName, enum, c.group, want)
			}

			props, _ := def["properties"].(map[string]any)
			if got := slices.Sorted(maps.Keys(props)); !slices.Equal(got, want) {
				t.Errorf("%s properties = %v, want one per registered provider %v", c.defName, got, want)
			}
			for _, name := range want {
				prop, _ := props[name].(map[string]any)
				wantRef := "providers/" + schemaFileName(c.group, name)
				if prop["$ref"] != wantRef {
					t.Errorf("%s.%s $ref = %v, want %s", c.defName, name, prop["$ref"], wantRef)
					continue
				}
				if _, err := os.Stat(filepath.Join(outDir, wantRef)); err != nil {
					t.Errorf("%s.%s refers to %s, which was not generated: %v", c.defName, name, wantRef, err)
				}
			}
		})
	}
}

// The category table carries naming that cannot be derived from the types, so
// it is a literal list - but a category present in ConfigTypes and missing here
// emits no schema at all, and the drift gate can only compare against files
// that were committed once. A category that never reached this table has no
// committed schema to go missing, so nothing else would notice.
func TestCategoryTableCoversConfigTypes(t *testing.T) {
	fields := reflect.TypeOf(nic.ConfigTypes{}).NumField()
	if got := len(categoryTable(&nic.ConfigTypes{})); got != fields {
		t.Errorf("categoryTable has %d entries but nic.ConfigTypes has %d category maps; "+
			"add the new category to categoryTable (group, label, and the $defs name of its "+
			"wrapper type in the top-level schema)", got, fields)
	}
}

// cluster/local and repository/local share a provider name, so a flat
// providers/<name>.json layout would have one silently overwrite the other -
// the same collision the markdown pages have.
func TestSchemaFileNameQualifiesNonBareGroups(t *testing.T) {
	tests := []struct {
		group, name, want string
	}{
		{"cluster", "local", "local.json"},
		{"cluster", "aws", "aws.json"},
		{"dns", "cloudflare", "cloudflare.json"},
		{"repository", "local", "repository-local.json"},
		{"repository", "existing", "repository-existing.json"},
	}

	seen := map[string]string{}
	for _, tt := range tests {
		got := schemaFileName(tt.group, tt.name)
		if got != tt.want {
			t.Errorf("schemaFileName(%q, %q) = %q, want %q", tt.group, tt.name, got, tt.want)
		}
		if prev, ok := seen[got]; ok {
			t.Errorf("%s is claimed by both %s and %s/%s", got, prev, tt.group, tt.name)
		}
		seen[got] = tt.group + "/" + tt.name
	}
}
