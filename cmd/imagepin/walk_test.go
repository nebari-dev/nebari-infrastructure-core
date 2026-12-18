package main

import (
	"reflect"
	"sort"
	"testing"
)

func TestSplitRef(t *testing.T) {
	const d = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
	tests := []struct {
		ref, name, tag, digest string
	}{
		{"busybox", "busybox", "", ""},
		{"busybox:1.37", "busybox", "1.37", ""},
		{"ghcr.io/org/app:1.2.3@" + d, "ghcr.io/org/app", "1.2.3", d},
		{"ghcr.io/org/app@" + d, "ghcr.io/org/app", "", d},
		// A ':' before the last '/' is a registry port, not a tag.
		{"localhost:5000/app", "localhost:5000/app", "", ""},
		{"localhost:5000/app:1.0", "localhost:5000/app", "1.0", ""},
		{"localhost:5000/org/app:1.0@" + d, "localhost:5000/org/app", "1.0", d},
	}
	for _, tt := range tests {
		t.Run(tt.ref, func(t *testing.T) {
			name, tag, digest := splitRef(tt.ref)
			if name != tt.name || tag != tt.tag || digest != tt.digest {
				t.Errorf("splitRef(%q) = (%q, %q, %q), want (%q, %q, %q)",
					tt.ref, name, tag, digest, tt.name, tt.tag, tt.digest)
			}
		})
	}
}

func TestManifest(t *testing.T) {
	const src = "manifests/test.yaml"
	envoyNote := src + ": EnvoyProxy envoy-gateway-system/nebari-proxy-config sets no proxy image, so the data-plane proxy runs the Envoy Gateway controller's built-in default image, which is not in this inventory and is not scanned."
	cnpgNote := src + ": CNPG Cluster without imageName uses the operator's built-in Postgres default."

	tests := []struct {
		name      string
		doc       string
		wantRefs  []string
		wantNotes []string
	}{
		{
			name: "image key in a Deployment",
			doc: `apiVersion: apps/v1
kind: Deployment
metadata: {name: app}
spec:
  template:
    spec:
      initContainers: [{name: init, image: busybox:1.37}]
      containers: [{name: app, image: ghcr.io/org/app:1.0}]
`,
			wantRefs: []string{"busybox:1.37", "ghcr.io/org/app:1.0"},
		},
		{
			name: "CNPG Cluster with imageName",
			doc: `apiVersion: postgresql.cnpg.io/v1
kind: Cluster
metadata: {name: db}
spec: {imageName: ghcr.io/cloudnative-pg/postgresql:17.5}
`,
			wantRefs: []string{"ghcr.io/cloudnative-pg/postgresql:17.5"},
		},
		{
			name: "CNPG Cluster without imageName",
			doc: `apiVersion: postgresql.cnpg.io/v1
kind: Cluster
metadata: {name: db}
spec: {instances: 1}
`,
			wantNotes: []string{cnpgNote},
		},
		{
			name: "EnvoyProxy that sets only resources",
			doc: `apiVersion: gateway.envoyproxy.io/v1alpha1
kind: EnvoyProxy
metadata: {name: nebari-proxy-config, namespace: envoy-gateway-system}
spec:
  provider:
    type: Kubernetes
    kubernetes:
      envoyDeployment:
        container:
          resources: {requests: {cpu: 100m}}
`,
			wantNotes: []string{envoyNote},
		},
		{
			name: "EnvoyProxy with no provider at all",
			doc: `apiVersion: gateway.envoyproxy.io/v1alpha1
kind: EnvoyProxy
metadata: {name: nebari-proxy-config, namespace: envoy-gateway-system}
spec: {}
`,
			wantNotes: []string{envoyNote},
		},
		{
			name: "EnvoyProxy with a Deployment image",
			doc: `apiVersion: gateway.envoyproxy.io/v1alpha1
kind: EnvoyProxy
metadata: {name: nebari-proxy-config, namespace: envoy-gateway-system}
spec:
  provider:
    kubernetes:
      envoyDeployment:
        container: {image: docker.io/envoyproxy/envoy:distroless-v1.39.1}
`,
			wantRefs: []string{"docker.io/envoyproxy/envoy:distroless-v1.39.1"},
		},
		{
			name: "EnvoyProxy with a DaemonSet image",
			doc: `apiVersion: gateway.envoyproxy.io/v1alpha1
kind: EnvoyProxy
metadata: {name: nebari-proxy-config, namespace: envoy-gateway-system}
spec:
  provider:
    kubernetes:
      envoyDaemonSet:
        container: {image: docker.io/envoyproxy/envoy:distroless-v1.39.1}
`,
			wantRefs: []string{"docker.io/envoyproxy/envoy:distroless-v1.39.1"},
		},
		{
			name: "reference inside a flag string",
			doc: `apiVersion: apps/v1
kind: Deployment
metadata: {name: controller}
spec:
  template:
    spec:
      containers:
        - name: controller
          image: ghcr.io/org/controller:2.0
          args: ["--image=quay.io/org/app:1.0", "--verbose"]
`,
			wantRefs: []string{"ghcr.io/org/controller:2.0", "quay.io/org/app:1.0"},
		},
		{
			name: "repository, image and version triple",
			doc: `apiVersion: nvidia.com/v1
kind: ClusterPolicy
metadata: {name: cluster-policy}
spec:
  driver: {enabled: true, repository: nvcr.io/nvidia, image: driver, version: "570.1"}
  vgpuManager: {enabled: false, image: vgpu-manager}
`,
			wantRefs: []string{"nvcr.io/nvidia/driver:570.1"},
		},
		{
			name: "helm test pod is skipped",
			doc: `apiVersion: v1
kind: Pod
metadata:
  name: app-test
  annotations: {helm.sh/hook: test}
spec:
  containers: [{name: test, image: busybox:1.37}]
`,
		},
		{
			name: "CustomResourceDefinition is skipped",
			doc: `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata: {name: things.example.com}
spec:
  versions:
    - schema:
        openAPIV3Schema:
          properties:
            image: {type: string, default: ghcr.io/org/default:1.0}
`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inv := newInventory()
			if err := inv.manifest([]byte(tt.doc), origin{source: src, nicManifest: true}); err != nil {
				t.Fatal(err)
			}
			inv.finishNotes()
			refs := []string{}
			for ref := range inv.images {
				refs = append(refs, ref)
			}
			sort.Strings(refs)
			if want := append([]string{}, tt.wantRefs...); !reflect.DeepEqual(refs, want) {
				t.Errorf("refs = %v, want %v", refs, want)
			}
			if !reflect.DeepEqual(inv.notes, tt.wantNotes) {
				t.Errorf("notes = %q, want %q", inv.notes, tt.wantNotes)
			}
		})
	}
}

// TestEnvoyProxyMergedOverDefault covers an EnvoyProxy that sets no proxy
// image but merges over Envoy Gateway's default EnvoyProxy: it needs no note
// when the Envoy Gateway configuration (rendered from the chart, in either
// order) names the default's image, and still gets one when it doesn't or
// when the EnvoyProxy replaces the default.
func TestEnvoyProxyMergedOverDefault(t *testing.T) {
	const src = "manifests/test.yaml"
	const image = "docker.io/envoyproxy/envoy:distroless-v1.39.6"
	proxy := func(mergeType string) string {
		return `apiVersion: gateway.envoyproxy.io/v1alpha1
kind: EnvoyProxy
metadata: {name: nebari-proxy-config, namespace: envoy-gateway-system}
spec:
  mergeType: ` + mergeType + `
  provider:
    kubernetes:
      envoyDeployment:
        container:
          resources: {requests: {cpu: 100m}}
`
	}
	config := func(kind, proxyImage string) string {
		container := "{}"
		if proxyImage != "" {
			container = "{image: " + proxyImage + "}"
		}
		return `apiVersion: v1
kind: ConfigMap
metadata: {name: envoy-gateway-config, namespace: envoy-gateway-system}
data:
  envoy-gateway.yaml: |
    apiVersion: gateway.envoyproxy.io/v1alpha1
    kind: ` + kind + `
    envoyProxy:
      provider:
        type: Kubernetes
        kubernetes:
          envoyDeployment:
            container: ` + container + `
    provider:
      type: Kubernetes
`
	}
	replaceNote := src + ": EnvoyProxy envoy-gateway-system/nebari-proxy-config sets no proxy image, so the data-plane proxy runs the Envoy Gateway controller's built-in default image, which is not in this inventory and is not scanned."
	mergedNote := src + ": EnvoyProxy envoy-gateway-system/nebari-proxy-config sets no proxy image and merges over Envoy Gateway's default EnvoyProxy, which sets none either, so the data-plane proxy runs the Envoy Gateway controller's built-in default image, which is not in this inventory and is not scanned."

	tests := []struct {
		name      string
		docs      []string
		wantRefs  []string
		wantNotes []string
	}{
		{
			name:     "StrategicMerge over a default that names the image",
			docs:     []string{proxy("StrategicMerge"), config("EnvoyGateway", image)},
			wantRefs: []string{image},
		},
		{
			name:     "configuration rendered before the EnvoyProxy",
			docs:     []string{config("EnvoyGateway", image), proxy("JSONMerge")},
			wantRefs: []string{image},
		},
		{
			name:      "Replace drops the default's image",
			docs:      []string{proxy("Replace"), config("EnvoyGateway", image)},
			wantRefs:  []string{image},
			wantNotes: []string{replaceNote},
		},
		{
			name:      "default names no image",
			docs:      []string{proxy("StrategicMerge"), config("EnvoyGateway", "")},
			wantNotes: []string{mergedNote},
		},
		{
			name:      "no Envoy Gateway configuration rendered",
			docs:      []string{proxy("StrategicMerge")},
			wantNotes: []string{mergedNote},
		},
		{
			name:      "ConfigMap that is not an Envoy Gateway configuration",
			docs:      []string{proxy("StrategicMerge"), config("SomethingElse", image)},
			wantRefs:  []string{image},
			wantNotes: []string{mergedNote},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inv := newInventory()
			for _, doc := range tt.docs {
				if err := inv.manifest([]byte(doc), origin{source: src, nicManifest: true}); err != nil {
					t.Fatal(err)
				}
			}
			inv.finishNotes()
			refs := []string{}
			for ref := range inv.images {
				refs = append(refs, ref)
			}
			sort.Strings(refs)
			if want := append([]string{}, tt.wantRefs...); !reflect.DeepEqual(refs, want) {
				t.Errorf("refs = %v, want %v", refs, want)
			}
			if !reflect.DeepEqual(inv.notes, tt.wantNotes) {
				t.Errorf("notes = %q, want %q", inv.notes, tt.wantNotes)
			}
		})
	}
}
