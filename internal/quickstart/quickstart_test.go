package quickstart

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/go-yaml"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/managedfields"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/nebari-dev/nebari-infrastructure-core/pkg/argocd"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/config"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/nic"
)

func TestOptionsValidate(t *testing.T) {
	tests := []struct {
		name    string
		opts    Options
		wantErr string
	}{
		{name: "defaults", opts: Options{}},
		{name: "custom ports", opts: Options{HTTPPort: 8080, HTTPSPort: 8443}},
		{name: "only https set", opts: Options{HTTPSPort: 8443}},
		{name: "lowest and highest ports", opts: Options{HTTPPort: 1, HTTPSPort: 65535}},
		{name: "negative http port", opts: Options{HTTPPort: -5}, wantErr: "--http-port must be between 1 and 65535, got -5"},
		{name: "https port too high", opts: Options{HTTPSPort: 99999}, wantErr: "--https-port must be between 1 and 65535, got 99999"},
		{name: "equal ports", opts: Options{HTTPPort: 8443, HTTPSPort: 8443}, wantErr: "--http-port and --https-port must differ, both are 8443"},
		{name: "http port equals default https", opts: Options{HTTPPort: 443}, wantErr: "--http-port and --https-port must differ, both are 443"},
		{name: "https port equals default http", opts: Options{HTTPSPort: 80}, wantErr: "--http-port and --https-port must differ, both are 80"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.opts.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() error = %v, want nil", err)
				}
				return
			}
			if err == nil || err.Error() != tt.wantErr {
				t.Fatalf("Validate() error = %v, want %q", err, tt.wantErr)
			}
			if _, err := RenderConfig(tt.opts); err == nil {
				t.Errorf("RenderConfig() rendered a config for invalid options")
			}
		})
	}
}

// TestRenderPacks_RetryIndefinitely verifies every pack Application retries
// failed syncs without a limit and on the latest revision, like the
// foundational apps (see pkg/argocd/retry_test.go). A pack can lose the same
// races as a foundational app, for example with the trust bundle, and with a
// fixed limit it would stay broken until someone syncs it by hand.
// See https://github.com/nebari-dev/nebari-infrastructure-core/issues/450
func TestRenderPacks_RetryIndefinitely(t *testing.T) {
	packs, err := RenderPacks(DefaultDomain)
	if err != nil {
		t.Fatalf("RenderPacks() error: %v", err)
	}
	if len(packs) == 0 {
		t.Fatal("RenderPacks() returned no packs")
	}

	for name, content := range packs {
		t.Run(name, func(t *testing.T) {
			var app struct {
				Kind string `yaml:"kind"`
				Spec struct {
					SyncPolicy struct {
						Retry *struct {
							Limit   *int64 `yaml:"limit"`
							Refresh bool   `yaml:"refresh"`
						} `yaml:"retry"`
					} `yaml:"syncPolicy"`
				} `yaml:"spec"`
			}
			if err := yaml.Unmarshal(content, &app); err != nil {
				t.Fatalf("rendered pack is not valid YAML: %v\n%s", err, content)
			}
			if app.Kind != "Application" {
				t.Fatalf("kind = %q, want Application", app.Kind)
			}
			retry := app.Spec.SyncPolicy.Retry
			if retry == nil || retry.Limit == nil {
				t.Fatalf("spec.syncPolicy.retry.limit is not set")
			}
			if *retry.Limit >= 0 {
				t.Errorf("spec.syncPolicy.retry.limit = %d, want a negative value (retry indefinitely)", *retry.Limit)
			}
			if !retry.Refresh {
				t.Errorf("spec.syncPolicy.retry.refresh is not true, so retries keep applying the failed revision")
			}
		})
	}
}

// TestRenderConfig renders the quickstart config for each port combination,
// parses it the way `nic deploy` does and validates it, so a template change
// that produces a broken config fails here instead of on a user's machine.
func TestRenderConfig(t *testing.T) {
	tests := []struct {
		name          string
		opts          Options
		wantHTTPPort  any
		wantHTTPSPort any
	}{
		{name: "default ports", opts: Options{Domain: DefaultDomain}},
		{name: "http port only", opts: Options{Domain: DefaultDomain, HTTPPort: 8080}, wantHTTPPort: uint64(8080)},
		{name: "https port only", opts: Options{Domain: DefaultDomain, HTTPSPort: 8443}, wantHTTPSPort: uint64(8443)},
		{name: "both ports", opts: Options{Domain: DefaultDomain, HTTPPort: 8080, HTTPSPort: 8443}, wantHTTPPort: uint64(8080), wantHTTPSPort: uint64(8443)},
		{name: "custom domain", opts: Options{Domain: "nebari.example.test"}},
	}

	ctx := context.Background()
	client, err := nic.NewClient(ctx)
	if err != nil {
		t.Fatalf("nic.NewClient() error: %v", err)
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			content, err := RenderConfig(tt.opts)
			if err != nil {
				t.Fatalf("RenderConfig() error: %v", err)
			}
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, content, 0o600); err != nil {
				t.Fatal(err)
			}

			cfg, err := config.ParseConfig(ctx, path)
			if err != nil {
				t.Fatalf("config.ParseConfig() error: %v\n%s", err, content)
			}
			if err := client.Validate(ctx, cfg); err != nil {
				t.Fatalf("Validate() error: %v\n%s", err, content)
			}

			if cfg.ProjectName != ProjectName {
				t.Errorf("project_name = %q, want %q", cfg.ProjectName, ProjectName)
			}
			if cfg.Domain != tt.opts.Domain {
				t.Errorf("domain = %q, want %q", cfg.Domain, tt.opts.Domain)
			}
			if got := cfg.Cluster.ProviderName(); got != "local" {
				t.Errorf("cluster provider = %q, want local", got)
			}
			if got := cfg.Repository.ProviderName(); got != "local" {
				t.Errorf("repository provider = %q, want local", got)
			}
			if cfg.Certificate == nil || cfg.Certificate.Type != "selfsigned" {
				t.Errorf("certificate = %+v, want type selfsigned", cfg.Certificate)
			}

			local := cfg.Cluster.ProviderConfig()
			if got := local["http_port"]; got != tt.wantHTTPPort {
				t.Errorf("cluster.local.http_port = %v (%T), want %v", got, got, tt.wantHTTPPort)
			}
			if got := local["https_port"]; got != tt.wantHTTPSPort {
				t.Errorf("cluster.local.https_port = %v (%T), want %v", got, got, tt.wantHTTPSPort)
			}
		})
	}
}

func TestApplyPacks(t *testing.T) {
	packs, err := RenderPacks(DefaultDomain)
	if err != nil {
		t.Fatalf("RenderPacks() error: %v", err)
	}
	names, err := PackNames()
	if err != nil {
		t.Fatalf("PackNames() error: %v", err)
	}

	tests := []struct {
		name string
		// change runs between the first and second apply, as a user would
		// between two quickstart runs.
		change func(t *testing.T, apps dynamic.ResourceInterface)
	}{
		{
			name:   "rerun with nothing changed",
			change: func(*testing.T, dynamic.ResourceInterface) {},
		},
		{
			name: "rerun resets an edited field",
			change: func(t *testing.T, apps dynamic.ResourceInterface) {
				app, err := apps.Get(context.Background(), names[0], metav1.GetOptions{})
				if err != nil {
					t.Fatal(err)
				}
				if err := unstructured.SetNestedField(app.Object, "9.9.9", "spec", "source", "targetRevision"); err != nil {
					t.Fatal(err)
				}
				if _, err := apps.Update(context.Background(), app, metav1.UpdateOptions{}); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "rerun re-creates a deleted pack",
			change: func(t *testing.T, apps dynamic.ResourceInterface) {
				if err := apps.Delete(context.Background(), names[0], metav1.DeleteOptions{}); err != nil {
					t.Fatal(err)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			client := newFakeClient()
			apps := client.Resource(argocd.ApplicationGVR).Namespace("argocd")

			if err := applyPacks(ctx, client, packs); err != nil {
				t.Fatalf("first applyPacks() error: %v", err)
			}
			want := targetRevisions(t, apps, names)

			tt.change(t, apps)

			if err := applyPacks(ctx, client, packs); err != nil {
				t.Fatalf("second applyPacks() error: %v", err)
			}
			got := targetRevisions(t, apps, names)
			for _, name := range names {
				if got[name] != want[name] {
					t.Errorf("%s targetRevision = %q, want %q", name, got[name], want[name])
				}
			}
		})
	}
}

func TestApplyPacksRejectsOtherKinds(t *testing.T) {
	packs := map[string][]byte{
		"configmap.yaml": []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: x\n  namespace: argocd\n"),
	}
	err := applyPacks(context.Background(), newFakeClient(), packs)
	if err == nil || !strings.Contains(err.Error(), `kind is "ConfigMap"`) {
		t.Fatalf("applyPacks() error = %v, want one about the kind", err)
	}
}

// newFakeClient returns a fake dynamic client backed by a field-managed
// tracker, since the plain fake treats an apply as a patch of an existing
// object.
func newFakeClient() *dynamicfake.FakeDynamicClient {
	scheme := runtime.NewScheme()
	gv := argocd.ApplicationGVR.GroupVersion()
	scheme.AddKnownTypeWithName(gv.WithKind("Application"), &unstructured.Unstructured{})
	scheme.AddKnownTypeWithName(gv.WithKind("ApplicationList"), &unstructured.UnstructuredList{})
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme,
		map[schema.GroupVersionResource]string{argocd.ApplicationGVR: "ApplicationList"})
	tracker := k8stesting.NewFieldManagedObjectTracker(scheme, unstructured.UnstructuredJSONScheme, managedfields.NewDeducedTypeConverter())
	client.PrependReactor("*", "*", k8stesting.ObjectReaction(tracker))
	return client
}

// targetRevisions returns each pack's spec.source.targetRevision, failing the
// test if a pack is missing.
func targetRevisions(t *testing.T, apps dynamic.ResourceInterface, names []string) map[string]string {
	t.Helper()
	revs := make(map[string]string, len(names))
	for _, name := range names {
		app, err := apps.Get(context.Background(), name, metav1.GetOptions{})
		if err != nil {
			t.Fatalf("get %s: %v", name, err)
		}
		rev, _, err := unstructured.NestedString(app.Object, "spec", "source", "targetRevision")
		if err != nil {
			t.Fatal(err)
		}
		revs[name] = rev
	}
	return revs
}
