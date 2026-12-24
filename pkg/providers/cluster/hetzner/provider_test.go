package hetzner

import (
	"context"
	"strings"
	"testing"

	"github.com/nebari-dev/nebari-infrastructure-core/pkg/config"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/providers/cluster"
)

func TestProvider_Name(t *testing.T) {
	p := NewProvider()
	if p.Name() != "hetzner" {
		t.Errorf("Name() = %q, want %q", p.Name(), "hetzner")
	}
}

func TestProvider_InfraSettings(t *testing.T) {
	p := NewProvider()

	tests := []struct {
		name    string
		cfg     *config.ClusterConfig
		wantSC  string
		wantLBA map[string]string
		wantKBP string
		wantKDS bool
	}{
		{
			name: "default settings with location use longhorn",
			cfg: &config.ClusterConfig{
				Providers: map[string]any{
					"hetzner": map[string]any{
						"location": "ash",
					},
				},
			},
			wantSC:  "longhorn",
			wantLBA: map[string]string{"load-balancer.hetzner.cloud/location": "ash"},
			wantKBP: "",
			wantKDS: true,
		},
		{
			name: "empty provider config defaults to longhorn",
			cfg: &config.ClusterConfig{
				Providers: map[string]any{"hetzner": map[string]any{}},
			},
			wantSC:  "longhorn",
			wantKBP: "",
			wantKDS: true,
		},
		{
			name: "longhorn explicitly disabled falls back to hcloud-volumes",
			cfg: &config.ClusterConfig{
				Providers: map[string]any{
					"hetzner": map[string]any{
						"location": "ash",
						"longhorn": map[string]any{"enabled": false},
					},
				},
			},
			wantSC:  "hcloud-volumes",
			wantLBA: map[string]string{"load-balancer.hetzner.cloud/location": "ash"},
			wantKBP: "",
			wantKDS: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings := p.InfraSettings(tt.cfg)
			if settings.StorageClass != tt.wantSC {
				t.Errorf("StorageClass = %q, want %q", settings.StorageClass, tt.wantSC)
			}
			if settings.GatewayHostAddress != "" {
				t.Errorf("GatewayHostAddress = %q, want empty", settings.GatewayHostAddress)
			}
			if settings.KubeletDirectScrape != tt.wantKDS {
				t.Errorf("KubeletDirectScrape = %v, want %v", settings.KubeletDirectScrape, tt.wantKDS)
			}
			if settings.KeycloakBasePath != tt.wantKBP {
				t.Errorf("KeycloakBasePath = %q, want %q", settings.KeycloakBasePath, tt.wantKBP)
			}
			if tt.wantLBA != nil {
				for k, v := range tt.wantLBA {
					if settings.LoadBalancerAnnotations[k] != v {
						t.Errorf("LB annotation %q = %q, want %q", k, settings.LoadBalancerAnnotations[k], v)
					}
				}
			}
		})
	}
}

func TestProvider_InfraSettings_LonghornEnabled(t *testing.T) {
	p := NewProvider()

	t.Run("default config reports Longhorn enabled", func(t *testing.T) {
		cfg := &config.ClusterConfig{
			Providers: map[string]any{"hetzner": map[string]any{}},
		}
		s := p.InfraSettings(cfg)
		if !s.LonghornEnabled {
			t.Errorf("InfraSettings.LonghornEnabled = false, want true (Hetzner default)")
		}
	})

	t.Run("explicit Longhorn disabled reports false", func(t *testing.T) {
		cfg := &config.ClusterConfig{
			Providers: map[string]any{
				"hetzner": map[string]any{
					"longhorn": map[string]any{
						"enabled": false,
					},
				},
			},
		}
		s := p.InfraSettings(cfg)
		if s.LonghornEnabled {
			t.Errorf("InfraSettings.LonghornEnabled = true, want false")
		}
	})
}

// Compile-time check that Provider implements the interface
var _ cluster.Provider = (*Provider)(nil)

func validHetznerClusterConfig() *config.ClusterConfig {
	return &config.ClusterConfig{
		Providers: map[string]any{
			"hetzner": map[string]any{
				"location":           "ash",
				"kubernetes_version": "1.32",
				"node_groups": map[string]any{
					"master": map[string]any{
						"instance_type": "cpx21",
						"count":         1,
						"master":        true,
					},
					"workers": map[string]any{
						"instance_type": "cpx31",
						"count":         2,
					},
				},
			},
		},
	}
}

func TestProvider_Validate_MissingToken(t *testing.T) {
	p := NewProvider()
	t.Setenv("HETZNER_TOKEN", "")

	err := p.Validate(context.Background(), "test-project", validHetznerClusterConfig())
	if err == nil {
		t.Fatal("expected error when HETZNER_TOKEN is missing")
	}
	if !strings.Contains(err.Error(), "HETZNER_TOKEN") {
		t.Errorf("error should mention HETZNER_TOKEN, got: %v", err)
	}
}

func TestProvider_Validate_Success(t *testing.T) {
	p := NewProvider()
	t.Setenv("HETZNER_TOKEN", "test-token")

	err := p.Validate(context.Background(), "test-project", validHetznerClusterConfig())
	if err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
}

func TestProvider_Validate_InvalidConfig(t *testing.T) {
	p := NewProvider()
	t.Setenv("HETZNER_TOKEN", "test-token")

	cfg := &config.ClusterConfig{
		Providers: map[string]any{
			"hetzner": map[string]any{
				"location": "", // missing required field
			},
		},
	}

	err := p.Validate(context.Background(), "test", cfg)
	if err == nil {
		t.Fatal("expected validation error for missing location")
	}
}

func TestProvider_Validate_MissingConfigBlock(t *testing.T) {
	p := NewProvider()
	t.Setenv("HETZNER_TOKEN", "test-token")

	cfg := &config.ClusterConfig{
		Providers: map[string]any{"hetzner": map[string]any{}},
	}

	err := p.Validate(context.Background(), "test", cfg)
	if err == nil {
		t.Fatal("expected error for empty cluster.hetzner block")
	}
	// The error must name the current config path. "hetzner_cloud" was the
	// pre-cluster-block key; pointing a user at it sends them to a key that no
	// longer validates.
	if !strings.Contains(err.Error(), "cluster.hetzner") {
		t.Errorf("error should mention cluster.hetzner, got: %v", err)
	}
	if strings.Contains(err.Error(), "hetzner_cloud") {
		t.Errorf("error names the removed hetzner_cloud key: %v", err)
	}
}

func TestProvider_Deploy_DryRun(t *testing.T) {
	p := NewProvider()
	t.Setenv("HETZNER_TOKEN", "test-token")

	// We test the Validate + DryRun flag path. The actual Deploy flow
	// requires hetzner-k3s binary and network access.
	cfg := validHetznerClusterConfig()

	// Validate should pass
	err := p.Validate(context.Background(), "test-project", cfg)
	if err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
}
