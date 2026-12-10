package nic

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/nebari-dev/nebari-infrastructure-core/pkg/argocd"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/config"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/providers/cluster"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/providers/repository"
)

func TestGenerateSecurePassword(t *testing.T) {
	tests := []struct {
		name     string
		input    []byte
		expected string
	}{
		{
			name:     "deterministic output with known bytes",
			input:    bytes.Repeat([]byte{0x00}, 32),
			expected: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		},
		{
			name:     "deterministic output with different bytes",
			input:    bytes.Repeat([]byte{0xFF}, 32),
			expected: "__________________________________________8",
		},
		{
			name:     "mixed bytes produce consistent output",
			input:    []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f, 0x10, 0x11, 0x12, 0x13, 0x14, 0x15, 0x16, 0x17, 0x18, 0x19, 0x1a, 0x1b, 0x1c, 0x1d, 0x1e, 0x1f, 0x20},
			expected: "AQIDBAUGBwgJCgsMDQ4PEBESExQVFhcYGRobHB0eHyA",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reader := bytes.NewReader(tt.input)
			result, err := generateSecurePassword(reader)
			if err != nil {
				t.Fatalf("generateSecurePassword() unexpected error: %v", err)
			}
			if result != tt.expected {
				t.Errorf("generateSecurePassword() = %q, want %q", result, tt.expected)
			}
		})
	}
}

func TestGenerateSecurePasswordLength(t *testing.T) {
	input := bytes.Repeat([]byte{0x42}, 32)
	reader := bytes.NewReader(input)
	result, err := generateSecurePassword(reader)
	if err != nil {
		t.Fatalf("generateSecurePassword() unexpected error: %v", err)
	}

	if len(result) != 43 {
		t.Errorf("generateSecurePassword() length = %d, want 43", len(result))
	}
}

// TestGenerateSecurePasswordError verifies that a failing reader yields an
// error rather than a weak, predictable fallback. These strings end up as
// admin credentials on the deployed cluster, so silently substituting a
// timestamp-based string would be a serious security regression.
func TestGenerateSecurePasswordError(t *testing.T) {
	t.Run("empty reader returns error", func(t *testing.T) {
		result, err := generateSecurePassword(bytes.NewReader([]byte{}))
		if err == nil {
			t.Fatalf("generateSecurePassword() expected error, got result = %q", result)
		}
		if result != "" {
			t.Errorf("generateSecurePassword() on error should return empty string, got %q", result)
		}
	})

	t.Run("short reader returns error", func(t *testing.T) {
		// 16 bytes is half of what we need - io.ReadFull must fail.
		result, err := generateSecurePassword(bytes.NewReader(bytes.Repeat([]byte{0x00}, 16)))
		if err == nil {
			t.Fatalf("generateSecurePassword() expected error for short read, got result = %q", result)
		}
		if result != "" {
			t.Errorf("generateSecurePassword() on error should return empty string, got %q", result)
		}
	})
}

func TestEnsurePlanOutSupported(t *testing.T) {
	tests := []struct {
		name         string
		opts         DeployOptions
		producesPlan bool
		wantErr      string
	}{
		{
			name:         "no PlanOut is a no-op",
			opts:         DeployOptions{DryRun: false},
			producesPlan: false,
		},
		{
			name:         "PlanOut without DryRun rejected",
			opts:         DeployOptions{DryRun: false, PlanOut: "plan.txt"},
			producesPlan: true,
			wantErr:      "PlanOut requires DryRun",
		},
		{
			name:         "PlanOut on provider without a plan rejected",
			opts:         DeployOptions{DryRun: true, PlanOut: "plan.txt"},
			producesPlan: false,
			wantErr:      `cluster provider "local" does not produce a plan`,
		},
		{
			name:         "PlanOut on dry run of a planning provider",
			opts:         DeployOptions{DryRun: true, PlanOut: "plan.txt"},
			producesPlan: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ensurePlanOutSupported(tt.opts, tt.producesPlan, "local")
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("ensurePlanOutSupported() unexpected error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("ensurePlanOutSupported() expected error, got nil")
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error %q does not contain %q", err, tt.wantErr)
			}
		})
	}
}

// namedProvider is a cluster provider with no add-ons.
type namedProvider struct {
	cluster.Provider
	name string
}

func (p namedProvider) Name() string { return p.name }

// addonProvider is a cluster provider that reports add-on values.
type addonProvider struct {
	namedProvider
	values any
	err    error
}

func (p addonProvider) AddonValues(context.Context, string, *config.ClusterConfig) (any, error) {
	return p.values, p.err
}

func TestAddonValues(t *testing.T) {
	boom := errors.New("boom")
	tests := []struct {
		name     string
		provider cluster.Provider
		want     any
		wantErr  error
	}{
		{
			name:     "a provider without add-ons only reports its name",
			provider: namedProvider{name: "local"},
			want:     map[string]any{"provider": "local"},
		},
		{
			name:     "a provider with add-ons reports its own values",
			provider: addonProvider{namedProvider: namedProvider{name: "aws"}, values: map[string]any{"provider": "aws", "vpcId": "vpc-1"}},
			want:     map[string]any{"provider": "aws", "vpcId": "vpc-1"},
		},
		{
			name:     "an error from the provider is returned",
			provider: addonProvider{namedProvider: namedProvider{name: "aws"}, err: boom},
			wantErr:  boom,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := addonValues(context.Background(), &config.NebariConfig{ProjectName: "nebari"}, tt.provider)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("error = %v, want %v", err, tt.wantErr)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestNebariRootValues(t *testing.T) {
	redis := map[string]any{"redis": map[string]any{"auth": map[string]any{"existingSecret": "", "password": "pw"}}}
	tests := []struct {
		name     string
		cfg      *config.NebariConfig
		trustPEM string
		want     map[string]any
		// wantIssuer is the issuer the operator is told to use, when it is not
		// the chart's default.
		wantIssuer string
	}{
		{
			name: "self-signed needs no certificate values",
			cfg:  &config.NebariConfig{Certificate: &config.CertificateConfig{Type: config.CertificateTypeSelfSigned}},
			want: map[string]any{"nebari-landing": redis},
		},
		{
			name: "no certificate block",
			cfg:  &config.NebariConfig{},
			want: map[string]any{"nebari-landing": redis},
		},
		{
			name: "let's encrypt with a staging server",
			cfg: &config.NebariConfig{Certificate: &config.CertificateConfig{
				Type: config.CertificateTypeLetsEncrypt,
				ACME: &config.ACMEConfig{Email: "admin@example.com", Server: "https://acme-staging-v02.api.letsencrypt.org/directory"},
			}},
			want: map[string]any{
				"nebari-landing": redis,
				"certificate": map[string]any{
					"type": "letsencrypt",
					"acme": map[string]any{"email": "admin@example.com", "server": "https://acme-staging-v02.api.letsencrypt.org/directory"},
				},
			},
			wantIssuer: "letsencrypt-issuer",
		},
		{
			name: "let's encrypt without a server keeps the chart's default",
			cfg: &config.NebariConfig{Certificate: &config.CertificateConfig{
				Type: config.CertificateTypeLetsEncrypt,
				ACME: &config.ACMEConfig{Email: "admin@example.com"},
			}},
			want: map[string]any{
				"nebari-landing": redis,
				"certificate":    map[string]any{"type": "letsencrypt", "acme": map[string]any{"email": "admin@example.com"}},
			},
			wantIssuer: "letsencrypt-issuer",
		},
		{
			name: "an existing secret in another namespace",
			cfg: &config.NebariConfig{Certificate: &config.CertificateConfig{
				Type:           config.CertificateTypeExisting,
				ExistingSecret: &config.ExistingSecretRef{Name: "wildcard", Namespace: "certs"},
			}},
			want: map[string]any{
				"nebari-landing": redis,
				"certificate": map[string]any{
					"type":           "existing",
					"existingSecret": map[string]any{"name": "wildcard", "namespace": "certs"},
				},
			},
			wantIssuer: "selfsigned-issuer",
		},
		{
			name:     "a trust bundle",
			cfg:      &config.NebariConfig{},
			trustPEM: "-----BEGIN CERTIFICATE-----",
			want: map[string]any{
				"nebari-landing": redis,
				"trust":          map[string]any{"extraCAs": "-----BEGIN CERTIFICATE-----"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := nebariRootValues(tt.cfg, tt.trustPEM, "pw")
			want := map[string]any{"nebari": tt.want}
			if tt.wantIssuer != "" {
				want["nebari-controllers"] = map[string]any{"nebari-operator": map[string]any{"manager": map[string]any{
					"envOverrides": map[string]any{"TLS_CLUSTER_ISSUER_NAME": tt.wantIssuer},
				}}}
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("values mismatch\n got: %v\nwant: %v", got, want)
			}
		})
	}
}

func TestArgoCDRepository(t *testing.T) {
	tests := []struct {
		name string
		src  repository.Source
		want *argocd.Repository
	}{
		{name: "no repository", src: nil, want: nil},
		{name: "a local repository is not wired in", src: repository.LocalSource{Dir: "/tmp/gitops", Branch: "main"}, want: nil},
		{
			name: "a remote repository",
			src:  repository.RemoteSource{URL: "git@example.com:org/repo.git", Branch: "main", Path: "clusters/prod"},
			want: &argocd.Repository{URL: "git@example.com:org/repo.git", Revision: "main", Path: "clusters/prod"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := argoCDRepository(tt.src)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}
