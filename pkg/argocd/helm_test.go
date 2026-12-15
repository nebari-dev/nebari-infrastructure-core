package argocd

import (
	"testing"

	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/release"
)

// TestIsInstalled covers when NIC leaves an existing Argo CD release alone.
func TestIsInstalled(t *testing.T) {
	withStatus := func(status release.Status, version string) *release.Release {
		return &release.Release{
			Info:  &release.Info{Status: status},
			Chart: &chart.Chart{Metadata: &chart.Metadata{Version: version}},
		}
	}
	tests := []struct {
		name    string
		release *release.Release
		want    bool
	}{
		{name: "no release", release: nil, want: false},
		{name: "no info", release: &release.Release{}, want: false},
		{name: "deployed", release: withStatus(release.StatusDeployed, "9.7.1"), want: true},
		{name: "deployed at an older version is still left alone", release: withStatus(release.StatusDeployed, "7.7.9"), want: true},
		{name: "deployed without chart metadata", release: &release.Release{Info: &release.Info{Status: release.StatusDeployed}}, want: true},
		{name: "failed", release: withStatus(release.StatusFailed, "9.7.1"), want: false},
		{name: "pending install", release: withStatus(release.StatusPendingInstall, "9.7.1"), want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isInstalled(tt.release); got != tt.want {
				t.Errorf("isInstalled() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestGetCurrentVersion tests the getCurrentVersion function
func TestGetCurrentVersion(t *testing.T) {
	tests := []struct {
		name    string
		release *release.Release
		want    string
	}{
		{
			name:    "nil release",
			release: nil,
			want:    "unknown",
		},
		{
			name: "nil chart",
			release: &release.Release{
				Chart: nil,
			},
			want: "unknown",
		},
		{
			name: "nil metadata",
			release: &release.Release{
				Chart: &chart.Chart{
					Metadata: nil,
				},
			},
			want: "unknown",
		},
		{
			name: "valid version",
			release: &release.Release{
				Chart: &chart.Chart{
					Metadata: &chart.Metadata{
						Version: "9.4.1",
					},
				},
			},
			want: "9.4.1",
		},
		{
			name: "legacy version",
			release: &release.Release{
				Chart: &chart.Chart{
					Metadata: &chart.Metadata{
						Version: "7.7.9",
					},
				},
			},
			want: "7.7.9",
		},
		{
			name: "pre-release version",
			release: &release.Release{
				Chart: &chart.Chart{
					Metadata: &chart.Metadata{
						Version: "9.4.1-alpha",
					},
				},
			},
			want: "9.4.1-alpha",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := getCurrentVersion(tt.release)
			if got != tt.want {
				t.Errorf("getCurrentVersion() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestDefaultConfigVersion tests that DefaultConfig returns valid configuration
func TestDefaultConfigVersion(t *testing.T) {
	config := DefaultConfig()
	if config.Version == "" {
		t.Error("DefaultConfig should return a non-empty version")
	}
	if config.Namespace == "" {
		t.Error("DefaultConfig should return a non-empty namespace")
	}
	if config.ReleaseName == "" {
		t.Error("DefaultConfig should return a non-empty release name")
	}
}
