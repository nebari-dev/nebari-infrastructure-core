package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

// cannedResolver answers each reference with a fixed resolution.
type cannedResolver map[string]resolution

func (c cannedResolver) resolve(_ context.Context, ref string) resolution {
	if res, ok := c[ref]; ok {
		return res
	}
	return resolution{err: errors.New("unexpected lookup of " + ref)}
}

func identity(ref string) string { return ref }

func TestWriteInventory(t *testing.T) {
	digest := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }
	platforms := []string{"linux/amd64", "linux/arm64"}
	amd64 := platformDigest{Platform: "linux/amd64", Digest: digest("1")}
	arm64 := platformDigest{Platform: "linux/arm64", Digest: digest("2")}

	const (
		nicTag    = "ghcr.io/org/app:1.2.3"
		chartTag  = "busybox:1.37"
		latest    = "quay.io/org/tool:latest"
		untagged  = "docker.io/org/bare"
		shared    = "registry.k8s.io/shared:v2"
		broken    = "ghcr.io/org/broken:2.0"
		matched   = "ghcr.io/org/matched:1.0@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		mismatch  = "ghcr.io/org/mismatch:1.0@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		unchecked = "ghcr.io/org/unchecked:1.0@sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
		nicValues = "values/app/base.yaml"
	)

	inv := newInventory()
	inv.add(nicTag, origin{source: nicValues, nicValues: map[string]bool{"ghcr.io/org/app": true, "1.2.3": true}})
	inv.add(chartTag, origin{source: "chart default"}) // no NIC value names it
	inv.add(latest, origin{source: "manifests/job.yaml", nicManifest: true})
	inv.add(untagged, origin{source: "chart hard-coded"})
	// Found in several places, and NIC set it in only one of them.
	inv.add(shared, origin{source: "z-manifest.yaml", nicManifest: true})
	inv.add(shared, origin{source: "a-chart default"})
	for _, ref := range []string{broken, matched, mismatch, unchecked} {
		inv.add(ref, origin{source: "manifests/" + strings.SplitN(ref, ":", 2)[0], nicManifest: true})
	}
	inv.charts = []string{"app 1.0 from https://charts.example.com"}
	inv.notes = []string{"Not covered: something."}

	r := cannedResolver{
		nicTag:    {digest: digest("f"), multiArch: true, platforms: []platformDigest{amd64, arm64}},
		chartTag:  {digest: digest("d"), multiArch: true, platforms: []platformDigest{amd64, arm64}},
		latest:    {digest: digest("9"), platforms: []platformDigest{arm64}},
		untagged:  {digest: digest("8"), platforms: []platformDigest{amd64}},
		shared:    {digest: digest("7"), multiArch: true, platforms: []platformDigest{amd64, arm64}},
		broken:    {err: errors.New("registry said no")},
		matched:   {digest: digest("a"), tagNow: digest("a"), platforms: []platformDigest{amd64}},
		mismatch:  {digest: digest("b"), tagNow: digest("e"), tagMismatch: "tag \"1.0\" resolves to x, but the pin records y"},
		unchecked: {digest: digest("c"), tagCheckErr: "could not look up tag \"1.0\""},
	}

	var buf bytes.Buffer
	ok, err := inv.writeInventory(context.Background(), &buf, r, identity, platforms)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Error("ok = true, want false: one image could not be resolved")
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
		if !sort.StringsAreSorted(refs) || len(refs) != 9 {
			t.Errorf("refs = %v, want all 9, sorted", refs)
		}
	})

	images := map[string]inventoryImage{}
	for _, img := range got.Images {
		images[img.Ref] = img
	}

	// Who set each reference and how it is pinned, as rendered.
	attribution := []struct {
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
		{matched, statusDigest, "nic", false, []string{"manifests/ghcr.io/org/matched"}},
		{shared, statusTag, "chart", true, []string{"a-chart default", "z-manifest.yaml"}},
	}
	for _, tt := range attribution {
		t.Run("attribution "+tt.ref, func(t *testing.T) {
			img, ok := images[tt.ref]
			if !ok {
				t.Fatalf("%s missing from inventory", tt.ref)
			}
			if img.Status != tt.status || img.SetBy != tt.setBy || img.Mutable != tt.mutable || !reflect.DeepEqual(img.Sources, tt.sources) {
				t.Errorf("status = %q, setBy = %q, mutable = %v, sources = %v; want %q, %q, %v, %v",
					img.Status, img.SetBy, img.Mutable, img.Sources, tt.status, tt.setBy, tt.mutable, tt.sources)
			}
		})
	}

	t.Run("tag set by the chart: scanned by the digest its tag resolved to", func(t *testing.T) {
		img := images[chartTag]
		if !img.MultiArch {
			t.Error("multiArch = false, want true")
		}
		if want := "docker.io/library/busybox@" + digest("d"); img.ScanRef != want {
			t.Errorf("scanRef = %q, want %q", img.ScanRef, want)
		}
		if !reflect.DeepEqual(img.Platforms, []platformDigest{amd64, arm64}) || img.MissingPlatforms != nil {
			t.Errorf("platforms = %v, missingPlatforms = %v; want both platforms and none missing", img.Platforms, img.MissingPlatforms)
		}
	})

	t.Run("platform the vendor doesn't publish", func(t *testing.T) {
		if got := images[latest].MissingPlatforms; !reflect.DeepEqual(got, []string{"linux/amd64"}) {
			t.Errorf("missingPlatforms = %v, want [linux/amd64]", got)
		}
		if got := images[untagged].ScanRef; got != "docker.io/org/bare@"+digest("8") {
			t.Errorf("scanRef = %q, want the normalized name with the digest", got)
		}
	})

	t.Run("lookup failed: recorded, nothing claimed", func(t *testing.T) {
		img := images[broken]
		if img.Error != "registry said no" {
			t.Errorf("error = %q, want the resolver's error", img.Error)
		}
		if img.ScanRef != "" || img.Digest != "" || img.Platforms != nil || img.MissingPlatforms != nil {
			t.Errorf("scanRef = %q, digest = %q, platforms = %v, missingPlatforms = %v: nothing should be recorded for a failed lookup",
				img.ScanRef, img.Digest, img.Platforms, img.MissingPlatforms)
		}
	})

	t.Run("digest pin, tag agrees", func(t *testing.T) {
		img := images[matched]
		if want := "ghcr.io/org/matched@" + digest("a"); img.ScanRef != want {
			t.Errorf("scanRef = %q, want %q", img.ScanRef, want)
		}
		if img.TagMismatch != "" || img.TagCheckError != "" {
			t.Errorf("tagMismatch = %q, tagCheckError = %q, want both empty", img.TagMismatch, img.TagCheckError)
		}
		if !reflect.DeepEqual(img.MissingPlatforms, []string{"linux/arm64"}) {
			t.Errorf("missingPlatforms = %v, want [linux/arm64]", img.MissingPlatforms)
		}
	})

	t.Run("digest pin, tag disagrees", func(t *testing.T) {
		img := images[mismatch]
		if img.TagMismatch != r[mismatch].tagMismatch {
			t.Errorf("tagMismatch = %q, want %q", img.TagMismatch, r[mismatch].tagMismatch)
		}
		if img.Error != "" || img.ScanRef == "" {
			t.Errorf("error = %q, scanRef = %q: a mismatch is recorded, not a lookup failure", img.Error, img.ScanRef)
		}
	})

	t.Run("digest pin, tag not checked", func(t *testing.T) {
		img := images[unchecked]
		if img.TagCheckError != r[unchecked].tagCheckErr || img.TagMismatch != "" {
			t.Errorf("tagCheckError = %q, tagMismatch = %q; want the check error and no mismatch",
				img.TagCheckError, img.TagMismatch)
		}
	})

	// The scan reads these exact keys.
	t.Run("schema", func(t *testing.T) {
		var raw struct {
			Images []map[string]json.RawMessage `json:"images"`
		}
		if err := json.Unmarshal(buf.Bytes(), &raw); err != nil {
			t.Fatal(err)
		}
		keysOf := func(img map[string]json.RawMessage) []string {
			var keys []string
			for k := range img {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			return keys
		}
		for _, img := range raw.Images {
			var ref string
			_ = json.Unmarshal(img["ref"], &ref)
			var want []string
			switch ref {
			case broken:
				want = []string{"error", "mutable", "ref", "setBy", "sources", "status"}
			case chartTag:
				want = []string{"digest", "multiArch", "mutable", "platforms", "ref", "scanRef", "setBy", "sources", "status"}
			case mismatch:
				want = []string{"digest", "missingPlatforms", "mutable", "ref", "scanRef", "setBy", "sources", "status", "tagMismatch"}
			case unchecked:
				want = []string{"digest", "missingPlatforms", "mutable", "ref", "scanRef", "setBy", "sources", "status", "tagCheckError"}
			default:
				continue
			}
			if got := keysOf(img); !reflect.DeepEqual(got, want) {
				t.Errorf("%s: keys = %v, want %v", ref, got, want)
			}
		}
		if strings.Contains(buf.String(), `"drift"`) {
			t.Error(`inventory has the old "drift" key`)
		}
	})
}

func TestWriteInventory_AllResolved(t *testing.T) {
	inv := newInventory()
	inv.add("busybox:1.37", origin{source: "chart default"})
	r := cannedResolver{"busybox:1.37": {digest: "sha256:" + strings.Repeat("d", 64)}}
	ok, err := inv.writeInventory(context.Background(), &bytes.Buffer{}, r, identity, defaultPlatforms)
	if err != nil || !ok {
		t.Errorf("ok = %v, err = %v; want true, nil", ok, err)
	}
}

func TestWriteInventory_LookupRef(t *testing.T) {
	// The chart rendered the digest alone; the lookup adds the recorded tag.
	const rendered = "quay.io/org/app@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const withTag = "quay.io/org/app:1.0@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	inv := newInventory()
	inv.add(rendered, origin{source: "chart", nicManifest: true})
	r := cannedResolver{withTag: {digest: "sha256:" + strings.Repeat("a", 64), tagMismatch: "checked with the tag"}}
	var buf bytes.Buffer
	ok, err := inv.writeInventory(context.Background(), &buf, r, func(string) string { return withTag }, defaultPlatforms)
	if err != nil || !ok {
		t.Fatalf("ok = %v, err = %v; want the lookup made with the recorded tag", ok, err)
	}
	if !strings.Contains(buf.String(), "checked with the tag") {
		t.Errorf("the tag check result is missing:\n%s", buf.String())
	}
}

func TestWriteInventory_Empty(t *testing.T) {
	var buf bytes.Buffer
	if _, err := newInventory().writeInventory(context.Background(), &buf, cannedResolver{}, identity, defaultPlatforms); err != nil {
		t.Fatal(err)
	}
	// Lists are [] rather than null, so jq consumers can iterate them.
	for _, key := range []string{`"images": []`, `"charts": []`, `"notes": []`} {
		if !strings.Contains(buf.String(), key) {
			t.Errorf("output lacks %s:\n%s", key, buf.String())
		}
	}
}

func TestWriteInventoryTo(t *testing.T) {
	inv := newInventory()
	inv.add("ghcr.io/org/broken:2.0", origin{source: "chart default"})
	path := filepath.Join(t.TempDir(), "inventory.json")
	resolved, err := writeInventoryTo(context.Background(), inv, path, cannedResolver{}, identity, defaultPlatforms)
	if err != nil {
		t.Fatal(err)
	}
	if resolved {
		t.Error("resolved = true, want false: the lookup failed")
	}
	data, err := os.ReadFile(path) //nolint:gosec // The test's own temporary file.
	if err != nil {
		t.Fatalf("a failed lookup must still leave the inventory, with the error recorded: %v", err)
	}
	if !strings.Contains(string(data), `"error": "unexpected lookup of ghcr.io/org/broken:2.0"`) {
		t.Errorf("the lookup error is not recorded:\n%s", data)
	}

	if _, err := writeInventoryTo(context.Background(), inv, filepath.Join(t.TempDir(), "missing", "inventory.json"), cannedResolver{}, identity, defaultPlatforms); err == nil {
		t.Error("err = nil, want an error for a path that can't be created")
	}
}

func TestSplitPlatforms(t *testing.T) {
	tests := []struct {
		in   string
		want []string
	}{
		{"linux/amd64,linux/arm64", []string{"linux/amd64", "linux/arm64"}},
		{" linux/amd64 , ,linux/arm64,", []string{"linux/amd64", "linux/arm64"}},
		{"linux/arm64", []string{"linux/arm64"}},
		{"", nil},
		{" , ", nil},
	}
	for _, tt := range tests {
		if got := splitPlatforms(tt.in); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("splitPlatforms(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}
