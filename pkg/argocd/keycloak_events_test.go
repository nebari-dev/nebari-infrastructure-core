package argocd

import (
	"context"
	"maps"
	"os"
	"reflect"
	"testing"

	"github.com/goccy/go-yaml"

	"github.com/nebari-dev/nebari-infrastructure-core/pkg/config"
	provider "github.com/nebari-dev/nebari-infrastructure-core/pkg/providers/cluster"
)

func TestWriteAllToGit_KeycloakSuccessfulEvents(t *testing.T) {
	const envName = "KC_SPI_EVENTS_LISTENER__JBOSS_LOGGING__SUCCESS_LEVEL"

	render := func(t *testing.T, keycloak *config.KeycloakConfig) []byte {
		t.Helper()
		dir := t.TempDir()
		cfg := &config.NebariConfig{Domain: "test.example.com", Keycloak: keycloak}
		if err := WriteAllToGit(context.Background(), dir, cfg, nil, provider.InfraSettings{StorageClass: "gp2"}, ""); err != nil {
			t.Fatalf("WriteAllToGit: %v", err)
		}
		raw, err := os.ReadFile(keycloakBaseValuesPath(dir))
		if err != nil {
			t.Fatalf("read rendered keycloak base values: %v", err)
		}
		return raw
	}

	withoutExtraEnv := func(t *testing.T, raw []byte) map[string]any {
		t.Helper()
		var values map[string]any
		if err := yaml.Unmarshal(raw, &values); err != nil {
			t.Fatalf("parse keycloak values: %v", err)
		}
		delete(values, "extraEnv")
		return values
	}

	on, off := true, false
	baseline := render(t, nil)
	baselineEnv := keycloakExtraEnv(t, baseline)

	tests := []struct {
		name     string
		keycloak *config.KeycloakConfig
		wantInfo bool
	}{
		{name: "omitted block", keycloak: nil},
		{name: "omitted field", keycloak: &config.KeycloakConfig{}},
		{name: "explicit false", keycloak: &config.KeycloakConfig{LogSuccessfulEvents: &off}},
		{name: "explicit true", keycloak: &config.KeycloakConfig{LogSuccessfulEvents: &on}, wantInfo: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := render(t, tt.keycloak)
			env := keycloakExtraEnv(t, got)
			entry, present := env[envName]

			if !tt.wantInfo {
				if present {
					t.Errorf("%s = %v, want no entry", envName, entry)
				}
				if string(got) != string(baseline) {
					t.Errorf("values differ from the default render:\n%s", got)
				}
				return
			}

			if entry["value"] != "info" {
				t.Errorf("%s = %v, want value info", envName, entry)
			}
			others := maps.Clone(env)
			delete(others, envName)
			if !reflect.DeepEqual(others, baselineEnv) {
				t.Errorf("other env entries changed:\ngot  %v\nwant %v", others, baselineEnv)
			}
			if !reflect.DeepEqual(withoutExtraEnv(t, got), withoutExtraEnv(t, baseline)) {
				t.Errorf("values outside extraEnv changed:\n%s", got)
			}
		})
	}
}
