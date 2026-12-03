package main

import (
	"bytes"
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

func TestWriteInventory(t *testing.T) {
	const digest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const (
		nicTag    = "ghcr.io/org/app:1.2.3"
		chartTag  = "busybox:1.37"
		latest    = "quay.io/org/tool:latest"
		untagged  = "docker.io/org/bare"
		pinned    = "ghcr.io/org/pinned:1.0@" + digest
		shared    = "registry.k8s.io/shared:v2"
		nicValues = "values/app/base.yaml"
	)

	inv := newInventory()
	inv.add(nicTag, origin{source: nicValues, nicValues: map[string]bool{"ghcr.io/org/app": true, "1.2.3": true}})
	inv.add(chartTag, origin{source: "chart default"}) // no NIC value names it
	inv.add(latest, origin{source: "manifests/job.yaml", nicManifest: true})
	inv.add(untagged, origin{source: "chart hard-coded"})
	inv.add(pinned, origin{source: "manifests/pinned.yaml", nicManifest: true})
	// Found in several places, and NIC set it in only one of them.
	inv.add(shared, origin{source: "z-manifest.yaml", nicManifest: true})
	inv.add(shared, origin{source: "a-chart default"})
	inv.charts = []string{"app 1.0 from https://charts.example.com"}
	inv.notes = []string{"Not covered: something."}

	var buf bytes.Buffer
	if err := inv.writeInventory(&buf); err != nil {
		t.Fatal(err)
	}

	var got inventoryFile
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", err, buf.String())
	}

	t.Run("generated is UTC RFC 3339", func(t *testing.T) {
		ts, err := time.Parse(time.RFC3339, got.Generated)
		if err != nil || !strings.HasSuffix(got.Generated, "Z") {
			t.Fatalf("generated = %q, want UTC RFC 3339 (err %v)", got.Generated, err)
		}
		if d := time.Since(ts); d < -time.Minute || d > time.Minute {
			t.Errorf("generated = %q, not now", got.Generated)
		}
	})

	t.Run("charts and notes pass through", func(t *testing.T) {
		if !reflect.DeepEqual(got.Charts, inv.charts) || !reflect.DeepEqual(got.Notes, inv.notes) {
			t.Errorf("charts = %v, notes = %v", got.Charts, got.Notes)
		}
	})

	t.Run("images sorted by ref", func(t *testing.T) {
		refs := make([]string, len(got.Images))
		for i, img := range got.Images {
			refs[i] = img.Ref
		}
		if !sort.StringsAreSorted(refs) || len(refs) != 6 {
			t.Errorf("refs = %v, want all 6, sorted", refs)
		}
	})

	byRef := map[string]inventoryImage{}
	for _, img := range got.Images {
		byRef[img.Ref] = img
	}
	tests := []struct {
		ref     string
		status  string
		setBy   string
		mutable bool
		sources []string
	}{
		{nicTag, statusTag, "nic", true, []string{nicValues}},
		{chartTag, statusTag, "chart", true, []string{"chart default"}},
		{latest, statusLatest, "nic", true, []string{"manifests/job.yaml"}},
		{untagged, statusUntagged, "chart", true, []string{"chart hard-coded"}},
		{pinned, statusDigest, "nic", false, []string{"manifests/pinned.yaml"}},
		{shared, statusTag, "chart", true, []string{"a-chart default", "z-manifest.yaml"}},
	}
	for _, tt := range tests {
		t.Run(tt.ref, func(t *testing.T) {
			img, ok := byRef[tt.ref]
			if !ok {
				t.Fatalf("%s missing from inventory", tt.ref)
			}
			want := inventoryImage{Ref: tt.ref, Status: tt.status, SetBy: tt.setBy, Mutable: tt.mutable, Sources: tt.sources}
			if !reflect.DeepEqual(img, want) {
				t.Errorf("got %+v\nwant %+v", img, want)
			}
		})
	}

	// The scan reads these exact keys; phase 1 has no registry data, so no
	// digest or platform fields may appear.
	t.Run("schema", func(t *testing.T) {
		var raw struct {
			Images []map[string]json.RawMessage `json:"images"`
		}
		if err := json.Unmarshal(buf.Bytes(), &raw); err != nil {
			t.Fatal(err)
		}
		want := []string{"mutable", "ref", "setBy", "sources", "status"}
		for _, img := range raw.Images {
			var keys []string
			for k := range img {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			if !reflect.DeepEqual(keys, want) {
				t.Errorf("image keys = %v, want %v", keys, want)
			}
		}
	})
}

func TestWriteInventory_Empty(t *testing.T) {
	var buf bytes.Buffer
	if err := newInventory().writeInventory(&buf); err != nil {
		t.Fatal(err)
	}
	// Lists are [] rather than null, so jq consumers can iterate them.
	for _, key := range []string{`"images": []`, `"charts": []`, `"notes": []`} {
		if !strings.Contains(buf.String(), key) {
			t.Errorf("output lacks %s:\n%s", key, buf.String())
		}
	}
}
