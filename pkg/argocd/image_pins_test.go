package argocd

import (
	"fmt"
	"strings"
	"testing"

	"github.com/goccy/go-yaml"
)

// renderValuesMap renders a template under templates/ with the shared test
// data and parses it into a generic map, so tests can walk YAML paths.
func renderValuesMap(t *testing.T, path string) map[string]any {
	t.Helper()
	content, err := templates.ReadFile("templates/" + path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	processed, err := processTemplate(path, content, seamTemplateData())
	if err != nil {
		t.Fatalf("processTemplate(%s): %v", path, err)
	}
	var m map[string]any
	if err := yaml.Unmarshal(processed, &m); err != nil {
		t.Fatalf("%s is not valid YAML: %v", path, err)
	}
	return m
}

// lookupPath walks a dotted key path ("webhook.image") through nested maps.
func lookupPath(m map[string]any, path string) (any, error) {
	var cur any = m
	for _, key := range strings.Split(path, ".") {
		next, ok := cur.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s: %q is not a map", path, key)
		}
		if cur, ok = next[key]; !ok {
			return nil, fmt.Errorf("%s: key %q not set", path, key)
		}
	}
	return cur, nil
}

// splitImageRef splits a full image reference into repository, tag and
// digest. It accepts "repo:tag", "repo:tag@sha256:...", "repo@sha256:..." and
// registries with a port ("host:5000/img:tag"): the digest is cut off first,
// then the tag is the part after the last ":" that follows the last "/".
func splitImageRef(ref string) (repo, tag, digest string) {
	ref, digest, _ = strings.Cut(ref, "@")
	slash := strings.LastIndex(ref, "/")
	if colon := strings.LastIndex(ref, ":"); colon > slash {
		return ref[:colon], ref[colon+1:], digest
	}
	return ref, "", digest
}

// imageTagAt returns the repository and tag of the image at path. It accepts
// both forms NIC's values use: a map with repository, tag and an optional
// digest, and a full image reference string. When the image carries a digest
// the tag comes back as "tag@digest" (or "@digest" with no tag), so callers
// can check the tag part and still see that a digest is present.
func imageTagAt(t *testing.T, values map[string]any, path string) (repo, tag string) {
	t.Helper()
	v, err := lookupPath(values, path)
	if err != nil {
		t.Fatalf("%v", err)
	}
	switch img := v.(type) {
	case map[string]any:
		repo, _ = img["repository"].(string)
		tag, _ = img["tag"].(string)
		if digest, _ := img["digest"].(string); digest != "" {
			tag += "@" + digest
		}
	case string:
		var digest string
		repo, tag, digest = splitImageRef(img)
		if digest != "" {
			tag += "@" + digest
		}
	default:
		t.Fatalf("%s: unexpected image value %T", path, v)
	}
	return repo, tag
}

// targetRevisionOf returns the first targetRevision in apps/<app>.yaml, which
// is the chart source in every foundational Application.
func targetRevisionOf(t *testing.T, app string) string {
	t.Helper()
	path := "apps/" + app + ".yaml"
	content, err := templates.ReadFile("templates/" + path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	processed, err := processTemplate(path, content, seamTemplateData())
	if err != nil {
		t.Fatalf("processTemplate(%s): %v", path, err)
	}
	for _, line := range strings.Split(string(processed), "\n") {
		if rev, ok := strings.CutPrefix(strings.TrimSpace(line), "targetRevision:"); ok {
			return strings.Trim(strings.TrimSpace(rev), `"`)
		}
	}
	t.Fatalf("%s has no targetRevision", path)
	return ""
}

// pinnedImage is one image NIC pins in its own values.
type pinnedImage struct {
	values string // values file under templates/, e.g. "values/cert-manager/base.yaml"
	path   string // dotted path to the image in that file, e.g. "webhook.image"
	repo   string // expected image repository
	// app names the Argo CD Application (apps/<app>.yaml) whose chart version
	// this image must match. Leave it empty only when the image is versioned
	// apart from its chart; TestChartAppVersionMatchesImageTag skips those.
	app string
}

// pinnedImages are the images NIC pins by tag in its own values, instead of
// inheriting a chart default. Keycloak's server image has its own test,
// TestKeycloakTemplate_ImagePin.
var pinnedImages = []pinnedImage{
	{values: "values/cert-manager/base.yaml", path: "image", repo: "quay.io/jetstack/cert-manager-controller", app: "cert-manager"},
	{values: "values/cert-manager/base.yaml", path: "webhook.image", repo: "quay.io/jetstack/cert-manager-webhook", app: "cert-manager"},
	{values: "values/cert-manager/base.yaml", path: "cainjector.image", repo: "quay.io/jetstack/cert-manager-cainjector", app: "cert-manager"},
	{values: "values/cert-manager/base.yaml", path: "acmesolver.image", repo: "quay.io/jetstack/cert-manager-acmesolver", app: "cert-manager"},
	{values: "values/cert-manager/base.yaml", path: "startupapicheck.image", repo: "quay.io/jetstack/cert-manager-startupapicheck", app: "cert-manager"},
	{values: "values/trust-manager/base.yaml", path: "image", repo: "quay.io/jetstack/trust-manager", app: "trust-manager"},
	{values: "values/trust-manager/base.yaml", path: "defaultPackageImage", repo: "quay.io/jetstack/trust-pkg-debian-bookworm"},
	{values: "values/cloudnative-pg/base.yaml", path: "image", repo: "ghcr.io/cloudnative-pg/cloudnative-pg"},
	{values: "values/envoy-gateway/base.yaml", path: "global.images.envoyGateway.image", repo: "docker.io/envoyproxy/gateway", app: "envoy-gateway"},
	{values: "values/nebari-operator/base.yaml", path: "manager.image", repo: "quay.io/nebari/nebari-operator", app: "nebari-operator"},
	{values: "values/opentelemetry-collector/base.yaml", path: "image", repo: "otel/opentelemetry-collector-k8s"},
	{values: "values/nebari-landingpage/base.yaml", path: "frontend.image", repo: "quay.io/nebari/nebari-landing", app: "nebari-landingpage"},
	{values: "values/nebari-landingpage/base.yaml", path: "webapi.image", repo: "quay.io/nebari/nebari-webapi", app: "nebari-landingpage"},
}

// TestFoundationalImages_TagPinned verifies that every image NIC pins is set
// in NIC's values with its repository and an explicit version tag, so the
// version a cluster runs is reviewed here and never falls back to a chart
// default or to latest. It checks the form of each pin, not the version, so a
// bump stays a one-file change; TestChartAppVersionMatchesImageTag ties the
// chart-versioned ones to their chart.
func TestFoundationalImages_TagPinned(t *testing.T) {
	for _, tt := range pinnedImages {
		t.Run(tt.values+":"+tt.path, func(t *testing.T) {
			repo, tag := imageTagAt(t, renderValuesMap(t, tt.values), tt.path)
			if repo != tt.repo {
				t.Errorf("repository = %q, want %q", repo, tt.repo)
			}
			switch {
			case tag == "":
				t.Errorf("tag is empty: the image would inherit the chart's default version")
			case strings.HasPrefix(tag, "@"):
				t.Errorf("image has a digest but no tag (%q): set the version tag too, so the version stays readable", tag)
			case tag == "latest" || strings.HasPrefix(tag, "latest@"):
				t.Errorf("tag is %q: a pin must name a version", tag)
			}
		})
	}
}

// TestChartAppVersionMatchesImageTag verifies that images whose version is
// tied to their chart are pinned to that chart's version. A controller pinned
// ahead of or behind its chart and CRDs (as happened to Envoy Gateway in
// #789) fails here instead of on a cluster. Leading "v"s are ignored, since
// some charts and images differ only in that. The images it checks are the
// pinnedImages entries with an app set. CloudNativePG (chart 0.29.0 ships
// operator 1.30.0), Keycloak (chart 7.1.6), trust-pkg (its own release
// train) and the OpenTelemetry Collector (chart version equals appVersion
// only for some releases from 0.136.0 to 0.149.0) are versioned apart from
// their charts.
// The CloudNativePG, trust-pkg and collector entries leave app empty and are
// skipped here; Keycloak's server image has its own test.
func TestChartAppVersionMatchesImageTag(t *testing.T) {
	for _, tt := range pinnedImages {
		if tt.app == "" {
			continue
		}
		t.Run(tt.values+":"+tt.path, func(t *testing.T) {
			want := strings.TrimPrefix(targetRevisionOf(t, tt.app), "v")
			_, tag := imageTagAt(t, renderValuesMap(t, tt.values), tt.path)
			tag, _, _ = strings.Cut(tag, "@")
			if got := strings.TrimPrefix(tag, "v"); got != want {
				t.Errorf("%s tag %q does not match apps/%s.yaml targetRevision %q: bump the image and the chart together", tt.path, tag, tt.app, want)
			}
		})
	}
}

func TestSplitImageRef(t *testing.T) {
	const sum = "sha256:defcc385af0998a5e879d56c2760825cd6f107b2ddd62002166c3731f8173164"
	tests := []struct {
		ref, repo, tag, digest string
	}{
		{"docker.io/envoyproxy/gateway:v1.9.4", "docker.io/envoyproxy/gateway", "v1.9.4", ""},
		{"docker.io/envoyproxy/gateway:v1.9.4@" + sum, "docker.io/envoyproxy/gateway", "v1.9.4", sum},
		{"docker.io/envoyproxy/gateway@" + sum, "docker.io/envoyproxy/gateway", "", sum},
		{"registry.local:5000/team/img:1.2.3", "registry.local:5000/team/img", "1.2.3", ""},
		{"registry.local:5000/team/img", "registry.local:5000/team/img", "", ""},
		{"registry.local:5000/team/img@" + sum, "registry.local:5000/team/img", "", sum},
		{"registry.local:5000/team/img:latest@" + sum, "registry.local:5000/team/img", "latest", sum},
		{"busybox", "busybox", "", ""},
		{"busybox:1.36", "busybox", "1.36", ""},
	}
	for _, tt := range tests {
		t.Run(tt.ref, func(t *testing.T) {
			repo, tag, digest := splitImageRef(tt.ref)
			if repo != tt.repo || tag != tt.tag || digest != tt.digest {
				t.Errorf("splitImageRef(%q) = (%q, %q, %q), want (%q, %q, %q)", tt.ref, repo, tag, digest, tt.repo, tt.tag, tt.digest)
			}
		})
	}
}
