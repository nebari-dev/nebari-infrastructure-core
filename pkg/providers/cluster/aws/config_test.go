package aws

import (
	"context"
	"testing"
	"time"

	"github.com/nebari-dev/nebari-infrastructure-core/pkg/config"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/storage/longhorn"
)

func boolPtr(b bool) *bool { return &b }

func durPtr(d time.Duration) *time.Duration { return &d }

func TestLonghornEnabled(t *testing.T) {
	tests := []struct {
		name     string
		config   Config
		expected bool
	}{
		{
			name:     "nil LonghornConfig defaults to disabled",
			config:   Config{Longhorn: nil},
			expected: false,
		},
		{
			name:     "empty LonghornConfig enables Longhorn",
			config:   Config{Longhorn: &longhorn.Config{}},
			expected: true,
		},
		{
			name:     "explicitly enabled",
			config:   Config{Longhorn: &longhorn.Config{Enabled: boolPtr(true)}},
			expected: true,
		},
		{
			name:     "explicitly disabled",
			config:   Config{Longhorn: &longhorn.Config{Enabled: boolPtr(false)}},
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.config.LonghornEnabled()
			if got != tt.expected {
				t.Errorf("LonghornEnabled() = %v, want %v", got, tt.expected)
			}
		})
	}
}

func TestLonghornReplicaCount(t *testing.T) {
	tests := []struct {
		name     string
		config   Config
		expected int
	}{
		{
			name:     "nil LonghornConfig defaults to 2",
			config:   Config{Longhorn: nil},
			expected: 2,
		},
		{
			name:     "zero replica count defaults to 2",
			config:   Config{Longhorn: &longhorn.Config{}},
			expected: 2,
		},
		{
			name:     "custom replica count",
			config:   Config{Longhorn: &longhorn.Config{ReplicaCount: 3}},
			expected: 3,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.config.LonghornReplicaCount()
			if got != tt.expected {
				t.Errorf("LonghornReplicaCount() = %v, want %v", got, tt.expected)
			}
		})
	}
}

func TestLoadBalancerControllerEnabled(t *testing.T) {
	tests := []struct {
		name     string
		config   Config
		expected bool
	}{
		{
			name:     "nil AWSLoadBalancerController defaults to enabled",
			config:   Config{AWSLoadBalancerController: nil},
			expected: true,
		},
		{
			name:     "empty AWSLoadBalancerController defaults to enabled",
			config:   Config{AWSLoadBalancerController: &AWSLoadBalancerControllerConfig{}},
			expected: true,
		},
		{
			name:     "explicitly enabled",
			config:   Config{AWSLoadBalancerController: &AWSLoadBalancerControllerConfig{Enabled: boolPtr(true)}},
			expected: true,
		},
		{
			name:     "explicitly disabled",
			config:   Config{AWSLoadBalancerController: &AWSLoadBalancerControllerConfig{Enabled: boolPtr(false)}},
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.config.LoadBalancerControllerEnabled()
			if got != tt.expected {
				t.Errorf("LoadBalancerControllerEnabled() = %v, want %v", got, tt.expected)
			}
		})
	}
}

func TestLoadBalancerControllerChartVersion(t *testing.T) {
	tests := []struct {
		name     string
		config   Config
		expected string
	}{
		{
			name:     "nil AWSLoadBalancerController returns default",
			config:   Config{AWSLoadBalancerController: nil},
			expected: defaultLBCChartVersion,
		},
		{
			name:     "empty ChartVersion returns default",
			config:   Config{AWSLoadBalancerController: &AWSLoadBalancerControllerConfig{}},
			expected: defaultLBCChartVersion,
		},
		{
			name:     "custom ChartVersion is used",
			config:   Config{AWSLoadBalancerController: &AWSLoadBalancerControllerConfig{ChartVersion: "3.1.0"}},
			expected: "3.1.0",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.config.LoadBalancerControllerChartVersion()
			if got != tt.expected {
				t.Errorf("LoadBalancerControllerChartVersion() = %q, want %q", got, tt.expected)
			}
		})
	}
}

func TestLoadBalancerControllerDestroyTimeout(t *testing.T) {
	tests := []struct {
		name     string
		config   Config
		expected time.Duration
	}{
		{
			name:     "nil AWSLoadBalancerController defaults to 5m",
			config:   Config{AWSLoadBalancerController: nil},
			expected: 5 * time.Minute,
		},
		{
			name:     "nil DestroyTimeout defaults to 5m",
			config:   Config{AWSLoadBalancerController: &AWSLoadBalancerControllerConfig{}},
			expected: 5 * time.Minute,
		},
		{
			name:     "explicitly set to 90s",
			config:   Config{AWSLoadBalancerController: &AWSLoadBalancerControllerConfig{DestroyTimeout: durPtr(90 * time.Second)}},
			expected: 90 * time.Second,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.config.LoadBalancerControllerDestroyTimeout()
			if got != tt.expected {
				t.Errorf("LoadBalancerControllerDestroyTimeout() = %v, want %v", got, tt.expected)
			}
		})
	}
}

func TestClusterAutoscalerEnabled(t *testing.T) {
	tests := []struct {
		name     string
		config   Config
		expected bool
	}{
		{
			name:     "nil ClusterAutoscaler defaults to enabled",
			config:   Config{ClusterAutoscaler: nil},
			expected: true,
		},
		{
			name:     "empty ClusterAutoscaler defaults to enabled",
			config:   Config{ClusterAutoscaler: &ClusterAutoscalerConfig{}},
			expected: true,
		},
		{
			name:     "explicitly enabled",
			config:   Config{ClusterAutoscaler: &ClusterAutoscalerConfig{Enabled: boolPtr(true)}},
			expected: true,
		},
		{
			name:     "explicitly disabled",
			config:   Config{ClusterAutoscaler: &ClusterAutoscalerConfig{Enabled: boolPtr(false)}},
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.config.ClusterAutoscalerEnabled()
			if got != tt.expected {
				t.Errorf("ClusterAutoscalerEnabled() = %v, want %v", got, tt.expected)
			}
		})
	}
}

func TestClusterAutoscalerChartVersion(t *testing.T) {
	tests := []struct {
		name     string
		config   Config
		expected string
	}{
		{
			name:     "nil ClusterAutoscaler returns default",
			config:   Config{ClusterAutoscaler: nil},
			expected: defaultClusterAutoscalerChartVersion,
		},
		{
			name:     "empty ChartVersion returns default",
			config:   Config{ClusterAutoscaler: &ClusterAutoscalerConfig{}},
			expected: defaultClusterAutoscalerChartVersion,
		},
		{
			name:     "custom ChartVersion is used",
			config:   Config{ClusterAutoscaler: &ClusterAutoscalerConfig{ChartVersion: "9.50.0"}},
			expected: "9.50.0",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.config.ClusterAutoscalerChartVersion()
			if got != tt.expected {
				t.Errorf("ClusterAutoscalerChartVersion() = %q, want %q", got, tt.expected)
			}
		})
	}
}

func TestClusterAutoscalerImageTag(t *testing.T) {
	tests := []struct {
		name     string
		config   Config
		expected string
	}{
		{
			name:     "derives tag from kubernetes version",
			config:   Config{KubernetesVersion: "1.35"},
			expected: "v1.35.0",
		},
		{
			name:     "explicit image tag overrides derivation",
			config:   Config{KubernetesVersion: "1.35", ClusterAutoscaler: &ClusterAutoscalerConfig{ImageTag: "v1.34.2"}},
			expected: "v1.34.2",
		},
		{
			name:     "no kubernetes version and no override yields empty",
			config:   Config{},
			expected: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.config.ClusterAutoscalerImageTag()
			if got != tt.expected {
				t.Errorf("ClusterAutoscalerImageTag() = %q, want %q", got, tt.expected)
			}
		})
	}
}

func TestProviderInfraSettingsStorageClass(t *testing.T) {
	tests := []struct {
		name     string
		config   map[string]any
		expected string
	}{
		{
			name:     "nil provider config defaults to gp3",
			config:   nil,
			expected: "gp3",
		},
		{
			name: "no longhorn block returns gp3",
			config: map[string]any{
				"region":      "us-west-2",
				"node_groups": map[string]any{},
			},
			expected: "gp3",
		},
		{
			name: "empty longhorn block returns longhorn",
			config: map[string]any{
				"region":      "us-west-2",
				"node_groups": map[string]any{},
				"longhorn":    map[string]any{},
			},
			expected: "longhorn",
		},
		{
			name: "longhorn disabled returns gp3",
			config: map[string]any{
				"region":      "us-west-2",
				"node_groups": map[string]any{},
				"longhorn": map[string]any{
					"enabled": false,
				},
			},
			expected: "gp3",
		},
		{
			name: "longhorn disabled returns the configured ebs class",
			config: map[string]any{
				"region":      "us-west-2",
				"node_groups": map[string]any{},
				"longhorn": map[string]any{
					"enabled": false,
				},
				"ebs": map[string]any{
					"type":               "io2",
					"iops":               10000,
					"storage_class_name": "fast-ssd",
				},
			},
			expected: "fast-ssd",
		},
		{
			name: "longhorn disabled with ebs type gp2 returns gp2",
			config: map[string]any{
				"region":      "us-west-2",
				"node_groups": map[string]any{},
				"longhorn": map[string]any{
					"enabled": false,
				},
				"ebs": map[string]any{"type": "gp2"},
			},
			expected: "gp2",
		},
		{
			name: "longhorn enabled ignores the ebs class",
			config: map[string]any{
				"region":      "us-west-2",
				"node_groups": map[string]any{},
				"longhorn":    map[string]any{"enabled": true},
				"ebs":         map[string]any{"storage_class_name": "fast-ssd"},
			},
			expected: "longhorn",
		},
		{
			name: "longhorn not the default class returns the ebs class",
			config: map[string]any{
				"region":      "us-west-2",
				"node_groups": map[string]any{},
				"longhorn":    map[string]any{"enabled": true, "default_class": false},
				"ebs":         map[string]any{"storage_class_name": "fast-ssd"},
			},
			expected: "fast-ssd",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &Provider{}
			providers := map[string]any{"aws": map[string]any{}}
			if tt.config != nil {
				providers["aws"] = tt.config
			}
			cfg := &config.ClusterConfig{
				Providers: providers,
			}

			got := p.InfraSettings(cfg).StorageClass
			if got != tt.expected {
				t.Errorf("InfraSettings().StorageClass = %q, want %q", got, tt.expected)
			}
		})
	}
}

func TestNetworkPolicyEnabled(t *testing.T) {
	tests := []struct {
		name     string
		config   Config
		expected bool
	}{
		{
			name:     "nil NetworkPolicy defaults to enabled",
			config:   Config{NetworkPolicy: nil},
			expected: true,
		},
		{
			name:     "empty NetworkPolicy defaults to enabled",
			config:   Config{NetworkPolicy: &NetworkPolicyConfig{}},
			expected: true,
		},
		{
			name:     "explicitly enabled",
			config:   Config{NetworkPolicy: &NetworkPolicyConfig{Enabled: boolPtr(true)}},
			expected: true,
		},
		{
			name:     "explicitly disabled",
			config:   Config{NetworkPolicy: &NetworkPolicyConfig{Enabled: boolPtr(false)}},
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.config.NetworkPolicyEnabled()
			if got != tt.expected {
				t.Errorf("NetworkPolicyEnabled() = %v, want %v", got, tt.expected)
			}
		})
	}
}

func TestNetworkPolicyEventLogs(t *testing.T) {
	tests := []struct {
		name     string
		config   Config
		expected bool
	}{
		{
			name:     "nil NetworkPolicy defaults to off",
			config:   Config{NetworkPolicy: nil},
			expected: false,
		},
		{
			name:     "unset defaults to off",
			config:   Config{NetworkPolicy: &NetworkPolicyConfig{}},
			expected: false,
		},
		{
			name:     "explicitly on",
			config:   Config{NetworkPolicy: &NetworkPolicyConfig{EventLogs: true}},
			expected: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.config.NetworkPolicyEventLogs()
			if got != tt.expected {
				t.Errorf("NetworkPolicyEventLogs() = %v, want %v", got, tt.expected)
			}
		})
	}
}

func TestNetworkPolicyWarnings(t *testing.T) {
	tests := []struct {
		name        string
		config      Config
		wantWarning bool
	}{
		{name: "nil block warns", config: Config{}, wantWarning: true},
		{name: "block without enabled warns", config: Config{NetworkPolicy: &NetworkPolicyConfig{EventLogs: true}}, wantWarning: true},
		{name: "explicit true is silent", config: Config{NetworkPolicy: &NetworkPolicyConfig{Enabled: boolPtr(true)}}, wantWarning: false},
		{name: "explicit false is silent", config: Config{NetworkPolicy: &NetworkPolicyConfig{Enabled: boolPtr(false)}}, wantWarning: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.config.NetworkPolicyWarnings()
			if (len(got) > 0) != tt.wantWarning {
				t.Fatalf("NetworkPolicyWarnings() = %v, want warning: %v", got, tt.wantWarning)
			}
		})
	}
}

// TestNetworkPolicyYAMLDecode runs network_policy through the same decode path
// the CLI uses, so a wrong yaml tag on NetworkPolicyConfig fails here.
func TestNetworkPolicyYAMLDecode(t *testing.T) {
	tests := []struct {
		name          string
		raw           map[string]any
		wantEnabled   bool
		wantEventLogs bool
	}{
		{
			name:          "block absent uses defaults",
			raw:           map[string]any{},
			wantEnabled:   true,
			wantEventLogs: false,
		},
		{
			name:          "enabled false and event_logs true",
			raw:           map[string]any{"network_policy": map[string]any{"enabled": false, "event_logs": true}},
			wantEnabled:   false,
			wantEventLogs: true,
		},
		{
			name:          "enabled true",
			raw:           map[string]any{"network_policy": map[string]any{"enabled": true}},
			wantEnabled:   true,
			wantEventLogs: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var cfg Config
			if err := config.UnmarshalProviderConfig(context.Background(), tt.raw, &cfg); err != nil {
				t.Fatalf("UnmarshalProviderConfig: %v", err)
			}
			if got := cfg.NetworkPolicyEnabled(); got != tt.wantEnabled {
				t.Errorf("NetworkPolicyEnabled() = %v, want %v", got, tt.wantEnabled)
			}
			if got := cfg.NetworkPolicyEventLogs(); got != tt.wantEventLogs {
				t.Errorf("NetworkPolicyEventLogs() = %v, want %v", got, tt.wantEventLogs)
			}
		})
	}
}
