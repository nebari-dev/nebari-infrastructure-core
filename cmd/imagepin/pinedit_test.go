package main

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
)

func TestPinEdits(t *testing.T) {
	const (
		old = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
		now = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
	)
	files := []valueFile{{
		source: "pkg/argocd/templates/values/app/base.yaml",
		values: map[string]any{
			"image":   map[string]any{"repository": "otel/collector", "tag": "1.1.0", "digest": old},
			"manager": map[string]any{"image": map[string]any{"repository": "quay.io/org/op", "tag": "v2.0.0@" + old}},
			"global":  map[string]any{"images": map[string]any{"gw": map[string]any{"image": "docker.io/org/gw:v1.0.0@" + old}}},
			"other":   map[string]any{"repository": "quay.io/org/other", "tag": "1.0.0", "digest": old},
		},
	}}
	tests := []struct {
		name, ref string
		sources   []string
		want      []pinEdit
	}{
		{
			name: "digest field", ref: "otel/collector:1.1.0",
			sources: []string{"pkg/argocd/templates/apps/app.yaml -> chart 1.0.0 -> chart/templates/ds.yaml"},
			want:    []pinEdit{{file: "pkg/argocd/templates/values/app/base.yaml", path: "image.digest", value: now}},
		},
		{
			name: "tag@digest", ref: "quay.io/org/op:v2.0.0",
			sources: []string{"pkg/argocd/templates/apps/app.yaml -> chart 1.0.0 -> chart/templates/deploy.yaml"},
			want:    []pinEdit{{file: "pkg/argocd/templates/values/app/base.yaml", path: "manager.image.tag", value: "v2.0.0@" + now}},
		},
		{
			name: "full reference", ref: "docker.io/org/gw:v1.0.0",
			sources: []string{"pkg/argocd/templates/apps/app.yaml -> chart 1.0.0 -> chart/templates/deploy.yaml"},
			want:    []pinEdit{{file: "pkg/argocd/templates/values/app/base.yaml", path: "global.images.gw.image", value: "docker.io/org/gw:v1.0.0@" + now}},
		},
		{
			name: "manifest", ref: "ghcr.io/org/pg:18.4",
			sources: []string{manifestPrefix + "manifests/keycloak/db.yaml"},
			want:    []pinEdit{{file: manifestPrefix + "manifests/keycloak/db.yaml", old: "ghcr.io/org/pg:18.4@" + old, value: "ghcr.io/org/pg:18.4@" + now}},
		},
		{
			name: "tag recorded elsewhere does not match", ref: "otel/collector:9.9.9",
			sources: []string{"pkg/argocd/templates/apps/app.yaml -> chart 1.0.0 -> chart/templates/ds.yaml"},
			want:    []pinEdit{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			name, tag, _ := splitRef(tt.ref)
			got := pinEdits(files, tt.sources, name, tag, old, now)
			if len(got) == 0 && len(tt.want) == 0 {
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("pinEdits = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestPrintMismatchNamesTheEdit(t *testing.T) {
	const (
		old = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
		now = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
	)
	p := &plan{mismatched: []mismatch{{
		ref: "otel/collector:1.1.0", pinned: old, tagNow: now,
		sources: []string{"pkg/argocd/templates/apps/app.yaml -> chart 1.0.0 -> chart/templates/ds.yaml"},
		edits:   []pinEdit{{file: "pkg/argocd/templates/values/app/base.yaml", path: "image.digest", value: now}},
	}}}
	var b bytes.Buffer
	if p.print(&b) {
		t.Errorf("print returned true with a mismatch; want false (exit 1)")
	}
	out := b.String()
	for _, want := range []string{
		"to move to the tag's image, edit pkg/argocd/templates/values/app/base.yaml\n          image.digest: \"" + now + "\"",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}
