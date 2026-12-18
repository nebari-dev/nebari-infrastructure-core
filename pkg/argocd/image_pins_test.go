package argocd

import (
	"fmt"
	"regexp"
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

// pinnedImages are the images NIC pins in its own values, by tag and digest,
// instead of inheriting a chart default. TestKeycloakTemplate_ImagePin also
// asserts Keycloak's exact server tag. The images in NIC's own Keycloak
// manifests are not values; TestKeycloakManifests_ImagePin covers them.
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
	{values: "values/envoy-gateway/base.yaml", path: "global.images.ratelimit.image", repo: "docker.io/envoyproxy/ratelimit"},
	{values: "values/envoy-gateway/base.yaml", path: "global.images.envoyProxy.image", repo: "docker.io/envoyproxy/envoy"},
	{values: "values/nebari-operator/base.yaml", path: "manager.image", repo: "quay.io/nebari/nebari-operator", app: "nebari-operator"},
	{values: "values/opentelemetry-collector/base.yaml", path: "image", repo: "otel/opentelemetry-collector-k8s"},
	{values: "values/nebari-landingpage/base.yaml", path: "frontend.image", repo: "quay.io/nebari/nebari-landing", app: "nebari-landingpage"},
	{values: "values/nebari-landingpage/base.yaml", path: "webapi.image", repo: "quay.io/nebari/nebari-webapi", app: "nebari-landingpage"},
	{values: "values/keycloak/base.yaml", path: "image", repo: "quay.io/keycloak/keycloak"},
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

// sha256Digest is an image digest as NIC's pins write it.
var sha256Digest = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

// digestProblem says what is wrong with an image's pinned digest, or returns
// "" when it is a sha256 digest. It checks the form only: whether the digest
// is the one the tag resolves to needs the registry, and make images-plan
// checks that.
func digestProblem(digest string) string {
	switch {
	case digest == "":
		return "no digest: pin the image by digest as well as tag, so a re-pushed tag can't change what is deployed (make images-plan prints the digest to add)"
	case !sha256Digest.MatchString(digest):
		return fmt.Sprintf(`digest %q is not "sha256:" followed by 64 lowercase hex characters (make images-plan prints the digest to use)`, digest)
	}
	return ""
}

// TestFoundationalImages_DigestPinned verifies that every image in
// pinnedImages carries a sha256 digest next to its tag, in whichever form its
// chart reads: a digest field, tag@digest, or a full reference. Removing or
// mangling a digest fails here instead of silently deploying by tag alone.
func TestFoundationalImages_DigestPinned(t *testing.T) {
	for _, tt := range pinnedImages {
		t.Run(tt.values+":"+tt.path, func(t *testing.T) {
			_, tag := imageTagAt(t, renderValuesMap(t, tt.values), tt.path)
			_, digest, _ := strings.Cut(tag, "@")
			if problem := digestProblem(digest); problem != "" {
				t.Error(problem)
			}
		})
	}
}

func TestDigestProblem(t *testing.T) {
	const valid = "sha256:a8b1a7279538af1f88faacac41132ce72d1ba389f6fb7d1a4b4c524044a5e801"
	tests := []struct {
		name, digest, want string
	}{
		{name: "valid", digest: valid},
		{name: "missing", digest: "", want: "no digest"},
		{name: "truncated", digest: "sha256:a8b1", want: "is not"},
		{name: "uppercase", digest: strings.ToUpper(valid), want: "is not"},
		{name: "no algorithm", digest: strings.TrimPrefix(valid, "sha256:"), want: "is not"},
		{name: "other algorithm", digest: "sha512:" + strings.TrimPrefix(valid, "sha256:"), want: "is not"},
		{name: "trailing text", digest: valid + "@" + valid, want: "is not"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := digestProblem(tt.digest)
			if tt.want == "" && got != "" || !strings.Contains(got, tt.want) {
				t.Errorf("digestProblem(%q) = %q, want it to contain %q", tt.digest, got, tt.want)
			}
		})
	}
}

// TestKeycloakManifests_ImagePin verifies that the images NIC writes straight
// into its own Keycloak manifests, the database Cluster's imageName and the
// realm setup Job's container, are pinned by version tag and sha256 digest.
// They are Kubernetes resources rather than chart values, so pinnedImages
// can't describe them.
func TestKeycloakManifests_ImagePin(t *testing.T) {
	tests := []struct {
		manifest, repo string
		image          func(t *testing.T, m map[string]any) string
	}{
		{
			manifest: "manifests/keycloak/keycloak-db-cluster.yaml",
			repo:     "ghcr.io/cloudnative-pg/postgresql",
			image: func(t *testing.T, m map[string]any) string {
				v, err := lookupPath(m, "spec.imageName")
				if err != nil {
					t.Fatalf("%v", err)
				}
				s, _ := v.(string)
				return s
			},
		},
		{
			manifest: "manifests/keycloak/realm-setup-job.yaml",
			repo:     "quay.io/keycloak/keycloak",
			image: func(t *testing.T, m map[string]any) string {
				v, err := lookupPath(m, "spec.template.spec.containers")
				if err != nil {
					t.Fatalf("%v", err)
				}
				containers, _ := v.([]any)
				for _, c := range containers {
					if c, ok := c.(map[string]any); ok && c["name"] == "realm-setup" {
						s, _ := c["image"].(string)
						return s
					}
				}
				t.Fatalf("no realm-setup container")
				return ""
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.manifest, func(t *testing.T) {
			ref := tt.image(t, renderValuesMap(t, tt.manifest))
			repo, tag, digest := splitImageRef(ref)
			if repo != tt.repo {
				t.Errorf("repository of %q = %q, want %q", ref, repo, tt.repo)
			}
			if tag == "" || tag == "latest" {
				t.Errorf("tag of %q is %q: a pin must name a version", ref, tag)
			}
			if problem := digestProblem(digest); problem != "" {
				t.Error(problem)
			}
		})
	}
}

// TestCollectorInitContainer_DigestPinned verifies that the OpenTelemetry
// Collector's ensure-overrides init container, which copies a software
// pack's collector override into place, stays pinned by sha256 digest. Its
// image (busybox:1.37.0@sha256:...) sits in the initContainers list, which
// the dotted map paths in pinnedImages can't reach, so it is checked here.
// Like the other digest tests, this checks the digest's form only.
func TestCollectorInitContainer_DigestPinned(t *testing.T) {
	v, err := lookupPath(renderValuesMap(t, "values/opentelemetry-collector/base.yaml"), "initContainers")
	if err != nil {
		t.Fatalf("%v", err)
	}
	containers, _ := v.([]any)
	for _, c := range containers {
		c, ok := c.(map[string]any)
		if !ok || c["name"] != "ensure-overrides" {
			continue
		}
		ref, _ := c["image"].(string)
		_, tag, digest := splitImageRef(ref)
		if tag == "" || tag == "latest" {
			t.Errorf("image %q: tag is %q; record a version tag beside the digest", ref, tag)
		}
		if problem := digestProblem(digest); problem != "" {
			t.Errorf("image %q: %s", ref, problem)
		}
		return
	}
	t.Error("no ensure-overrides init container in values/opentelemetry-collector/base.yaml")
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
// their charts, as are Envoy's ratelimit and proxy images (their own
// release trains; each Envoy Gateway release names the defaults to pin).
// The CloudNativePG, trust-pkg, collector, Keycloak, ratelimit and proxy
// entries leave app empty and are skipped here.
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

// TestEnvoyProxy_MergesOverDefault verifies that NIC's EnvoyProxy merges
// over Envoy Gateway's default EnvoyProxy. The chart sets the pinned proxy
// image (global.images.envoyProxy.image) on that default; with mergeType
// unset or Replace, NIC's EnvoyProxy replaces the default and the proxy pods
// fall back to the image built into the controller, so the pin would be
// silently ignored.
func TestEnvoyProxy_MergesOverDefault(t *testing.T) {
	m := renderValuesMap(t, "manifests/networking/envoyproxy.yaml")
	v, err := lookupPath(m, "spec.mergeType")
	if err != nil {
		t.Fatalf("%v: set spec.mergeType: StrategicMerge so the pinned proxy image applies", err)
	}
	if v != "StrategicMerge" {
		t.Errorf("spec.mergeType = %v, want StrategicMerge so the pinned proxy image applies", v)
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
