package config

import (
	"testing"

	"github.com/goccy/go-yaml"
)

func TestKeycloakLogSuccessfulEventsEnabled(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want bool
	}{
		{name: "omitted block", yaml: "project_name: test\n", want: false},
		{name: "empty block", yaml: "keycloak: {}\n", want: false},
		{name: "explicit true", yaml: "keycloak:\n  log_successful_events: true\n", want: true},
		{name: "explicit false", yaml: "keycloak:\n  log_successful_events: false\n", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var cfg NebariConfig
			if err := yaml.Unmarshal([]byte(tt.yaml), &cfg); err != nil {
				t.Fatalf("Unmarshal() error: %v", err)
			}
			if got := cfg.Keycloak.LogSuccessfulEventsEnabled(); got != tt.want {
				t.Errorf("LogSuccessfulEventsEnabled() = %v, want %v", got, tt.want)
			}
		})
	}
}
