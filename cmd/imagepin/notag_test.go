package main

import (
	"bytes"
	"context"
	"reflect"
	"strings"
	"testing"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

func TestSuggestTag(t *testing.T) {
	tests := []struct {
		name    string
		v       versionInfo
		wantTag string
		wantWhy string
	}{
		{name: "one plain version", v: versionInfo{values: []string{"1.2.3"}}, wantTag: "1.2.3", wantWhy: "annotation"},
		{name: "one plain version with v", v: versionInfo{values: []string{"v1.2.3"}}, wantTag: "v1.2.3", wantWhy: "annotation"},
		{name: "variants differ only by suffix", v: versionInfo{values: []string{"1.37.0-glibc", "1.37.0-musl"}}, wantTag: "1.37.0", wantWhy: "differ only by a suffix"},
		{name: "one value with a suffix", v: versionInfo{values: []string{"1.37.0-glibc"}}, wantWhy: "not a plain version number"},
		{name: "different versions", v: versionInfo{values: []string{"1.36.1-glibc", "1.37.0-musl"}}, wantWhy: "annotations differ"},
		{name: "prefix is not a version", v: versionInfo{values: []string{"stable-glibc", "stable-musl"}}, wantWhy: "annotations differ"},
		{name: "no annotation", v: versionInfo{}, wantWhy: "no org.opencontainers.image.version annotation"},
		{name: "read failed", v: versionInfo{err: "boom"}, wantWhy: "could not be read"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := suggestTag(tt.v)
			if got.tag != tt.wantTag {
				t.Errorf("tag = %q, want %q", got.tag, tt.wantTag)
			}
			if !strings.Contains(got.why, tt.wantWhy) {
				t.Errorf("why = %q, want it to contain %q", got.why, tt.wantWhy)
			}
		})
	}
}

type indexEntry = struct {
	Platform struct {
		OS string `json:"os"`
	} `json:"platform"`
	Annotations map[string]string `json:"annotations"`
}

func TestAnnotatedVersions(t *testing.T) {
	platform := indexEntry{Annotations: map[string]string{versionAnnotation: "1.37.0-glibc"}}
	platform.Platform.OS = "linux"
	attestation := indexEntry{Annotations: map[string]string{versionAnnotation: "attestation"}}
	attestation.Platform.OS = "unknown"
	m := annotatedManifest{Manifests: []indexEntry{platform, attestation}}
	if got, want := annotatedVersions(m), []string{"1.37.0-glibc"}; !reflect.DeepEqual(got, want) {
		t.Errorf("annotatedVersions = %q, want %q", got, want)
	}

	single := annotatedManifest{Annotations: map[string]string{versionAnnotation: "2.0.0"}}
	if got, want := annotatedVersions(single), []string{"2.0.0"}; !reflect.DeepEqual(got, want) {
		t.Errorf("annotatedVersions = %q, want %q", got, want)
	}
}

func TestImageVersion(t *testing.T) {
	reg := &fakeRegistry{repo: "library/busybox", tags: map[string]string{}, manifests: map[string]manifest{}}
	idx := reg.addManifest(ocispec.MediaTypeImageIndex, `{"schemaVersion":2,"manifests":[
		{"digest":"sha256:a","platform":{"os":"linux","architecture":"amd64"},"annotations":{"org.opencontainers.image.version":"1.37.0-glibc"}},
		{"digest":"sha256:b","platform":{"os":"linux","architecture":"arm","variant":"v6"},"annotations":{"org.opencontainers.image.version":"1.37.0-musl"}},
		{"digest":"sha256:c","platform":{"os":"unknown","architecture":"unknown"},"annotations":{"org.opencontainers.image.version":"9.9.9"}}]}`)
	name, r := startRegistry(t, reg)
	ctx := context.Background()

	got := r.imageVersion(ctx, name, idx)
	if want := []string{"1.37.0-glibc", "1.37.0-musl"}; !reflect.DeepEqual(got.values, want) || got.err != "" {
		t.Errorf("imageVersion = %+v, want values %q", got, want)
	}
	if s := suggestTag(got); s.tag != "1.37.0" {
		t.Errorf("suggested tag = %q, want 1.37.0", s.tag)
	}

	missing := r.imageVersion(ctx, name, "sha256:"+strings.Repeat("0", 64))
	if missing.err == "" {
		t.Errorf("imageVersion of a missing digest: err is empty, want an error")
	}
}

func TestPinPlacesAndListEdits(t *testing.T) {
	const (
		pinned = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
		now    = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
	)
	files := []valueFile{{
		source: "pkg/argocd/templates/values/collector/base.yaml",
		values: map[string]any{
			"initContainers": []any{
				map[string]any{"name": "other", "image": "busybox:1.36"},
				map[string]any{"name": "ensure-overrides", "image": "busybox@" + pinned},
			},
			"sidecars": []any{map[string]any{"image": "busybox:1.37.0@" + pinned}},
		},
	}}
	sources := []string{"pkg/argocd/templates/apps/collector.yaml -> chart 1.0.0 -> chart/templates/ds.yaml"}

	got := pinPlaces(files, sources, "busybox", pinned)
	want := []pinEdit{{file: "pkg/argocd/templates/values/collector/base.yaml", path: "initContainers[1].image", value: "busybox@" + pinned}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("pinPlaces = %+v, want %+v", got, want)
	}

	edits := pinEdits(files, sources, "busybox", "1.37.0", pinned, now)
	wantEdits := []pinEdit{{file: "pkg/argocd/templates/values/collector/base.yaml", path: "sidecars[0].image", value: "busybox:1.37.0@" + now}}
	if !reflect.DeepEqual(edits, wantEdits) {
		t.Errorf("pinEdits in a list = %+v, want %+v", edits, wantEdits)
	}
}

func TestPrintNoTag(t *testing.T) {
	const pinned = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	p := &plan{noTag: []noTag{{
		ref:     "busybox@" + pinned,
		sources: []string{"pkg/argocd/templates/apps/collector.yaml -> chart 1.0.0 -> chart/templates/ds.yaml"},
		version: versionInfo{values: []string{"1.37.0-glibc", "1.37.0-musl"}},
		places:  []pinEdit{{file: "pkg/argocd/templates/values/collector/base.yaml", path: "initContainers[1].image", value: "busybox@" + pinned}},
	}}}
	var b bytes.Buffer
	if p.print(&b) {
		t.Errorf("print returned true with a digest pin without a tag; want false (exit 1)")
	}
	for _, want := range []string{
		"DIGEST WITHOUT TAG (1)",
		"suggested tag: 1.37.0",
		"edit pkg/argocd/templates/values/collector/base.yaml\n          initContainers[1].image: \"busybox:1.37.0@" + pinned + "\"",
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, b.String())
		}
	}

	p.noTag[0].version = versionInfo{}
	b.Reset()
	p.print(&b)
	if !strings.Contains(b.String(), "no tag suggested") || !strings.Contains(b.String(), `initContainers[1].image: "busybox:<tag>@`+pinned+`"`) {
		t.Errorf("output without an annotation lacks the placeholder:\n%s", b.String())
	}
}
