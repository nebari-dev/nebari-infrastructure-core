package nic

import (
	"context"
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/nebari-dev/nebari-infrastructure-core/pkg/config"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/providers/cluster"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/registry"
)

// fakeClusterProvider is a minimal cluster.Provider whose Destroy returns a
// configurable error, for exercising Client.Destroy error handling.
type fakeClusterProvider struct {
	destroyErr error
}

func (f *fakeClusterProvider) Name() string { return "fake" }

func (f *fakeClusterProvider) Validate(context.Context, string, *config.ClusterConfig) error {
	return nil
}

func (f *fakeClusterProvider) Deploy(context.Context, string, string, *config.ClusterConfig, cluster.DeployOptions) error {
	return nil
}

func (f *fakeClusterProvider) Destroy(context.Context, string, *config.ClusterConfig, cluster.DestroyOptions) error {
	return f.destroyErr
}

func (f *fakeClusterProvider) GetKubeconfig(context.Context, string, *config.ClusterConfig) ([]byte, error) {
	return nil, errors.New("no kubeconfig")
}

func (f *fakeClusterProvider) Summary(*config.ClusterConfig) map[string]string {
	return nil
}

func (f *fakeClusterProvider) InfraSettings(*config.ClusterConfig) cluster.InfraSettings {
	return cluster.InfraSettings{}
}

// TestDestroyForceStillReturnsError pins the fix for #534: --force keeps the
// teardown going past provider errors, but Destroy must still return a
// non-nil error at the end so the CLI exits non-zero instead of reporting a
// partial teardown as clean.
func TestDestroyForceStillReturnsError(t *testing.T) {
	tests := []struct {
		name       string
		destroyErr error
		force      bool
		wantErr    bool
	}{
		{
			name:       "provider error with force returns error",
			destroyErr: errors.New("VPC has dependencies"),
			force:      true,
			wantErr:    true,
		},
		{
			name:       "provider error without force returns error",
			destroyErr: errors.New("VPC has dependencies"),
			force:      false,
			wantErr:    true,
		},
		{
			name:       "clean destroy returns nil",
			destroyErr: nil,
			force:      true,
			wantErr:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()

			reg := registry.NewRegistry()
			if err := reg.ClusterProviders.Register(ctx, "fake", &fakeClusterProvider{destroyErr: tt.destroyErr}); err != nil {
				t.Fatalf("register fake cluster provider: %v", err)
			}
			client := &Client{registry: reg}

			cfg := &config.NebariConfig{
				ProjectName: "test-project",
				Cluster: &config.ClusterConfig{
					Providers: map[string]any{"fake": map[string]any{}},
				},
				Repository: &config.RepositoryConfig{
					Providers: map[string]any{"existing": map[string]any{}},
				},
			}

			err := client.Destroy(ctx, cfg, DestroyOptions{Force: tt.force})

			if !tt.wantErr {
				if err != nil {
					t.Fatalf("Destroy() unexpected error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("Destroy() expected error, got nil")
			}
			if !errors.Is(err, tt.destroyErr) {
				t.Errorf("Destroy() error = %v, want it to wrap %v", err, tt.destroyErr)
			}
		})
	}
}

func TestDeleteAllGateways(t *testing.T) {
	gateway := func(namespace, name string) *unstructured.Unstructured {
		u := &unstructured.Unstructured{}
		u.SetGroupVersionKind(schema.GroupVersionKind{Group: "gateway.networking.k8s.io", Version: "v1", Kind: "Gateway"})
		u.SetNamespace(namespace)
		u.SetName(name)
		return u
	}
	tests := []struct {
		name     string
		gateways []runtime.Object
	}{
		{name: "no gateways"},
		{name: "the Nebari gateway", gateways: []runtime.Object{gateway("envoy-gateway-system", "nebari-gateway")}},
		{name: "gateways in several namespaces", gateways: []runtime.Object{
			gateway("envoy-gateway-system", "nebari-gateway"),
			gateway("team-a", "their-own"),
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
				map[schema.GroupVersionResource]string{gatewayResource: "GatewayList"}, tt.gateways...)

			if err := deleteAllGateways(ctx, client); err != nil {
				t.Fatalf("deleteAllGateways() error = %v", err)
			}
			left, err := client.Resource(gatewayResource).List(ctx, metav1.ListOptions{})
			if err != nil {
				t.Fatalf("list gateways: %v", err)
			}
			if len(left.Items) != 0 {
				t.Errorf("%d gateways left, want 0", len(left.Items))
			}
		})
	}
}
