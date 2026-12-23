package gcp

import (
	"testing"

	"github.com/nebari-dev/nebari-infrastructure-core/pkg/config"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/providers/cluster"
)

// Compile-time interface compliance check
var _ cluster.Provider = (*Provider)(nil)

func TestInfraSettings(t *testing.T) {
	p := NewProvider()
	cfg := &config.ClusterConfig{
		Providers: map[string]any{"gcp": map[string]any{}},
	}

	settings := p.InfraSettings(cfg)

	tests := []struct {
		name string
		got  any
		want any
	}{
		{"StorageClass", settings.StorageClass, "standard-rwo"},
		{"GatewayHostAddress is empty", settings.GatewayHostAddress, ""},
		{"LoadBalancerAnnotations is empty", len(settings.LoadBalancerAnnotations), 0},
		{"KeycloakBasePath is empty", settings.KeycloakBasePath, ""},
		{"KubeletDirectScrape is false", settings.KubeletDirectScrape, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.got != tt.want {
				t.Errorf("got %v, want %v", tt.got, tt.want)
			}
		})
	}
}
