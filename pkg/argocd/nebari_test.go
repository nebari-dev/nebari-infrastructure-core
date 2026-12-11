package argocd

import (
	"context"
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

func TestClusterValuesAnnotations(t *testing.T) {
	tests := []struct {
		name   string
		values ClusterValues
		want   map[string]string
	}{
		{
			name:   "defaults",
			values: ClusterValues{Domain: "nebari.example.com"},
			want: map[string]string{
				"nebari.dev/domain":                    "nebari.example.com",
				"nebari.dev/https-port":                "443",
				"nebari.dev/gateway-host-ports":        "false",
				"nebari.dev/load-balancer-annotations": "{}",
				"nebari.dev/storage-class":             "",
			},
		},
		{
			name: "everything set",
			values: ClusterValues{
				Domain:                  "nebari.example.com",
				HTTPSPort:               8443,
				GatewayHostPorts:        true,
				LoadBalancerAnnotations: map[string]string{"a": "b"},
				StorageClass:            "gp3",
			},
			want: map[string]string{
				"nebari.dev/domain":                    "nebari.example.com",
				"nebari.dev/https-port":                "8443",
				"nebari.dev/gateway-host-ports":        "true",
				"nebari.dev/load-balancer-annotations": `{"a":"b"}`,
				"nebari.dev/storage-class":             "gp3",
			},
		},
	}
	tests = append(tests, struct {
		name   string
		values ClusterValues
		want   map[string]string
	}{
		name: "with a repository",
		values: ClusterValues{
			Domain:     "nebari.example.com",
			Repository: &Repository{URL: "git@example.com:org/repo.git", Revision: "main", Path: "clusters/prod"},
		},
		want: map[string]string{
			"nebari.dev/domain":                    "nebari.example.com",
			"nebari.dev/https-port":                "443",
			"nebari.dev/gateway-host-ports":        "false",
			"nebari.dev/load-balancer-annotations": "{}",
			"nebari.dev/storage-class":             "",
			"nebari.dev/repository-url":            "git@example.com:org/repo.git",
			"nebari.dev/repository-revision":       "main",
			"nebari.dev/repository-path":           "clusters/prod",
		},
	})
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.values.annotations()
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("annotations mismatch\n got: %v\nwant: %v", got, tt.want)
			}
		})
	}
}

func TestWriteClusterSecret(t *testing.T) {
	tests := []struct {
		name     string
		existing *corev1.Secret
		// wantKept are a label and an annotation NIC does not own.
		wantKept bool
	}{
		{name: "creates the secret"},
		{
			name: "updates the secret and keeps what it does not own",
			existing: &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
				Name:        "in-cluster",
				Namespace:   "argocd",
				Labels:      map[string]string{"team": "platform"},
				Annotations: map[string]string{"nebari.dev/domain": "old.example.com", "example.com/note": "kept"},
			}},
			wantKept: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := fake.NewClientset()
			if tt.existing != nil {
				client = fake.NewClientset(tt.existing)
			}
			if err := WriteClusterSecret(context.Background(), client, "argocd", ClusterValues{Domain: "new.example.com", StorageClass: "gp3"}); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			got, err := client.CoreV1().Secrets("argocd").Get(context.Background(), "in-cluster", metav1.GetOptions{})
			if err != nil {
				t.Fatalf("get secret: %v", err)
			}
			if got.Labels["argocd.argoproj.io/secret-type"] != "cluster" || got.Labels["nebari.dev/cluster"] != "true" {
				t.Errorf("labels = %v", got.Labels)
			}
			if got.Annotations["nebari.dev/domain"] != "new.example.com" || got.Annotations["nebari.dev/storage-class"] != "gp3" {
				t.Errorf("annotations = %v", got.Annotations)
			}
			if string(got.Data["server"]) != "https://kubernetes.default.svc" || string(got.Data["name"]) != "in-cluster" {
				t.Errorf("data = %v", got.Data)
			}
			if tt.wantKept {
				if got.Labels["team"] != "platform" {
					t.Errorf("labels NIC does not own were lost: %v", got.Labels)
				}
				if got.Annotations["example.com/note"] != "kept" {
					t.Errorf("annotations NIC does not own were lost: %v", got.Annotations)
				}
			}
		})
	}
}

func newFakeApplicationClient(objs ...runtime.Object) *dynamicfake.FakeDynamicClient {
	scheme := runtime.NewScheme()
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme,
		map[schema.GroupVersionResource]string{ApplicationGVR: "ApplicationList"}, objs...)
}

func TestAddonsApplication(t *testing.T) {
	type infra struct {
		Provider string `json:"provider"`
		VPCID    string `json:"vpcId,omitempty"`
		Enabled  bool   `json:"clusterAutoscaler"`
	}

	app, err := addonsApplication(infra{Provider: "aws", VPCID: "vpc-1", Enabled: true}, nil, nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if app.GetKind() != "Application" || app.GetName() != AddonsApplicationName || app.GetNamespace() != "argocd" {
		t.Errorf("got %s %s/%s", app.GetKind(), app.GetNamespace(), app.GetName())
	}
	gotInfra, _, _ := unstructured.NestedMap(app.Object, "spec", "source", "helm", "valuesObject", "infra")
	wantInfra := map[string]any{"provider": "aws", "vpcId": "vpc-1", "clusterAutoscaler": true}
	if !reflect.DeepEqual(gotInfra, wantInfra) {
		t.Errorf("infra = %v, want %v", gotInfra, wantInfra)
	}
	if path, _, _ := unstructured.NestedString(app.Object, "spec", "source", "path"); path != "charts/nebari-addons" {
		t.Errorf("path = %q", path)
	}
	if prune, _, _ := unstructured.NestedBool(app.Object, "spec", "syncPolicy", "automated", "prune"); !prune {
		t.Error("the add-ons Application must prune, so a disabled add-on loses its Application")
	}
	if limit, _, _ := unstructured.NestedInt64(app.Object, "spec", "syncPolicy", "retry", "limit"); limit != -1 {
		t.Errorf("retry limit = %d, want -1", limit)
	}

	if _, err := addonsApplication("not an object", nil, nil, nil); err == nil {
		t.Error("expected an error for infra values that are not an object")
	}
}

func TestNebariRootApplication(t *testing.T) {
	tests := []struct {
		name       string
		values     map[string]any
		wantValues map[string]any
	}{
		{name: "without values the manifest is used as it is"},
		{
			name:       "values become the Application's Helm values",
			values:     map[string]any{"nebari": map[string]any{"a": "b"}},
			wantValues: map[string]any{"nebari": map[string]any{"a": "b"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app, err := nebariRootApplication(tt.values)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if app.GetName() != "nebari-root" || app.GetNamespace() != "argocd" {
				t.Errorf("got %s/%s", app.GetNamespace(), app.GetName())
			}
			params, _, _ := unstructured.NestedSlice(app.Object, "spec", "source", "helm", "parameters")
			wantParams := []any{map[string]any{"name": "charts.revision", "value": "$ARGOCD_APP_SOURCE_TARGET_REVISION"}}
			if !reflect.DeepEqual(params, wantParams) {
				t.Errorf("parameters = %v, want %v", params, wantParams)
			}
			gotValues, found, _ := unstructured.NestedMap(app.Object, "spec", "source", "helm", "valuesObject")
			if found != (tt.wantValues != nil) || (found && !reflect.DeepEqual(gotValues, tt.wantValues)) {
				t.Errorf("valuesObject = %v (found %v), want %v", gotValues, found, tt.wantValues)
			}
			if prune, _, _ := unstructured.NestedBool(app.Object, "spec", "syncPolicy", "automated", "prune"); prune {
				t.Error("nebari-root must not prune")
			}
		})
	}
}

func TestEnsureNebariRoot(t *testing.T) {
	existing := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Application",
		"metadata":   map[string]any{"name": "nebari-root", "namespace": "argocd"},
		"spec":       map[string]any{"source": map[string]any{"targetRevision": "v0.14.0"}},
	}}

	tests := []struct {
		name         string
		existing     *unstructured.Unstructured
		wantCreated  bool
		wantRevision string
	}{
		{name: "creates it when missing", wantCreated: true, wantRevision: "main"},
		{name: "never changes an existing one", existing: existing, wantCreated: false, wantRevision: "v0.14.0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := newFakeApplicationClient()
			if tt.existing != nil {
				client = newFakeApplicationClient(tt.existing.DeepCopy())
			}
			created, err := EnsureNebariRoot(context.Background(), client, map[string]any{"nebari": map[string]any{"a": "b"}})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if created != tt.wantCreated {
				t.Errorf("created = %v, want %v", created, tt.wantCreated)
			}
			got, err := client.Resource(ApplicationGVR).Namespace("argocd").Get(context.Background(), "nebari-root", metav1.GetOptions{})
			if err != nil {
				t.Fatalf("get application: %v", err)
			}
			if rev, _, _ := unstructured.NestedString(got.Object, "spec", "source", "targetRevision"); rev != tt.wantRevision {
				t.Errorf("targetRevision = %q, want %q", rev, tt.wantRevision)
			}
		})
	}
}

func TestAddonsApplicationWithRepository(t *testing.T) {
	tests := []struct {
		name          string
		repo          Repository
		wantValueFile string
	}{
		{
			name:          "a directory in the repository",
			repo:          Repository{URL: "git@example.com:org/repo.git", Revision: "main", Path: "clusters/prod"},
			wantValueFile: "$values/clusters/prod/values/addons.yaml",
		},
		{
			name:          "the root of the repository",
			repo:          Repository{URL: "https://example.com/org/repo.git", Revision: "release"},
			wantValueFile: "$values/values/addons.yaml",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app, err := addonsApplication(map[string]any{"provider": "aws"}, &tt.repo, nil, nil)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if _, found, _ := unstructured.NestedMap(app.Object, "spec", "source"); found {
				t.Error("spec.source must be replaced by spec.sources")
			}
			sources, _, _ := unstructured.NestedSlice(app.Object, "spec", "sources")
			if len(sources) != 2 {
				t.Fatalf("got %d sources, want 2", len(sources))
			}
			chart, _ := sources[0].(map[string]any)
			if p, _, _ := unstructured.NestedString(chart, "path"); p != "charts/nebari-addons" {
				t.Errorf("chart path = %q", p)
			}
			if infra, _, _ := unstructured.NestedMap(chart, "helm", "valuesObject", "infra"); !reflect.DeepEqual(infra, map[string]any{"provider": "aws"}) {
				t.Errorf("infra = %v", infra)
			}
			if ignore, _, _ := unstructured.NestedBool(chart, "helm", "ignoreMissingValueFiles"); !ignore {
				t.Error("a missing values file must be ignored")
			}
			if files, _, _ := unstructured.NestedStringSlice(chart, "helm", "valueFiles"); !reflect.DeepEqual(files, []string{tt.wantValueFile}) {
				t.Errorf("valueFiles = %v, want %v", files, tt.wantValueFile)
			}
			wantRepo := map[string]any{"repoURL": tt.repo.URL, "targetRevision": tt.repo.Revision, "ref": "values"}
			if !reflect.DeepEqual(sources[1], wantRepo) {
				t.Errorf("repository source = %v, want %v", sources[1], wantRepo)
			}
		})
	}
}

func TestWriteClusterSecretRepository(t *testing.T) {
	ctx := context.Background()
	client := fake.NewClientset()
	repo := &Repository{URL: "git@example.com:org/repo.git", Revision: "main", Path: "clusters/prod"}

	if err := WriteClusterSecret(ctx, client, "argocd", ClusterValues{Domain: "nebari.example.com", Repository: repo}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got, _ := client.CoreV1().Secrets("argocd").Get(ctx, "in-cluster", metav1.GetOptions{})
	if got.Labels["nebari.dev/repository"] != "true" || got.Annotations["nebari.dev/repository-url"] != repo.URL {
		t.Errorf("repository not written: labels %v annotations %v", got.Labels, got.Annotations)
	}

	// A later deploy without a repository removes what the first one wrote.
	if err := WriteClusterSecret(ctx, client, "argocd", ClusterValues{Domain: "nebari.example.com"}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got, _ = client.CoreV1().Secrets("argocd").Get(ctx, "in-cluster", metav1.GetOptions{})
	if _, ok := got.Labels["nebari.dev/repository"]; ok {
		t.Errorf("repository label was kept: %v", got.Labels)
	}
	for _, k := range []string{"nebari.dev/repository-url", "nebari.dev/repository-revision", "nebari.dev/repository-path"} {
		if _, ok := got.Annotations[k]; ok {
			t.Errorf("annotation %s was kept", k)
		}
	}
}

func TestAddonsApplicationWithArgoCD(t *testing.T) {
	self := &Config{
		Version:   "9.7.1",
		Namespace: "argocd",
		Values:    map[string]any{"dex": map[string]any{"enabled": false}},
	}
	app, err := addonsApplication(map[string]any{"provider": "aws"}, nil, self, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got, _, _ := unstructured.NestedMap(app.Object, "spec", "source", "helm", "valuesObject", "infra")
	want := map[string]any{
		"provider": "aws",
		"argocd": map[string]any{
			"chartVersion": "9.7.1",
			"namespace":    "argocd",
			"values":       map[string]any{"dex": map[string]any{"enabled": false}},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("infra = %v, want %v", got, want)
	}
}

func TestAddonsApplicationWithDNS(t *testing.T) {
	dnsValues := &DNSValues{
		Provider:   "cloudflare",
		ZoneName:   "example.com",
		Domain:     "nebari.example.com",
		SecretName: "external-dns-cloudflare",
		SecretData: map[string]string{"api-token": "test-token"},
	}
	app, err := addonsApplication(map[string]any{"provider": "aws"}, nil, nil, dnsValues)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got, _, _ := unstructured.NestedMap(app.Object, "spec", "source", "helm", "valuesObject", "infra", "dns")
	want := map[string]any{"provider": "cloudflare", "zoneName": "example.com", "domain": "nebari.example.com"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("infra.dns = %v, want %v", got, want)
	}
	// The credential must never be in the Application.
	raw, err := app.MarshalJSON()
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(raw), "test-token") {
		t.Error("the DNS credential is in the Application")
	}
}

func TestWriteExternalDNSSecret(t *testing.T) {
	ctx := context.Background()
	values := func(token string) *DNSValues {
		return &DNSValues{SecretName: "external-dns-cloudflare", SecretData: map[string]string{"api-token": token}}
	}
	tests := []struct {
		name      string
		values    []*DNSValues
		wantToken string
		wantNone  bool
	}{
		{name: "no DNS provider writes nothing", values: []*DNSValues{nil}, wantNone: true},
		{name: "a provider with no credential writes nothing", values: []*DNSValues{{Provider: "route53"}}, wantNone: true},
		{name: "creates the namespace and the secret", values: []*DNSValues{values("first")}, wantToken: "first"},
		{name: "a later deploy updates the secret", values: []*DNSValues{values("first"), values("second")}, wantToken: "second"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := fake.NewClientset()
			for _, v := range tt.values {
				if err := WriteExternalDNSSecret(ctx, client, v); err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
			}
			secret, err := client.CoreV1().Secrets("external-dns").Get(ctx, "external-dns-cloudflare", metav1.GetOptions{})
			if tt.wantNone {
				if err == nil {
					t.Fatal("a secret was written")
				}
				if _, nsErr := client.CoreV1().Namespaces().Get(ctx, "external-dns", metav1.GetOptions{}); nsErr == nil {
					t.Error("the namespace was created")
				}
				return
			}
			if err != nil {
				t.Fatalf("get secret: %v", err)
			}
			if got := string(secret.Data["api-token"]); got != tt.wantToken {
				t.Errorf("api-token = %q, want %q", got, tt.wantToken)
			}
		})
	}
}
