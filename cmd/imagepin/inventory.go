package main

import (
	"context"
	"encoding/json"
	"io"
	"sort"
	"time"
)

// inventoryFile is the machine-readable image list the scanning pipeline
// consumes. Every image NIC's render produces is listed, pinned or not, with
// the digest to scan: what the registry returned for the reference when the
// file was generated, and each platform's own image under it. Fields describe
// facts only; what to do about them (scan, fail, warn, open an issue) is the
// consumer's decision.
type inventoryFile struct {
	Generated string           `json:"generated"` // UTC, RFC 3339: when digests were resolved
	Images    []inventoryImage `json:"images"`    // sorted by ref
	Charts    []string         `json:"charts"`    // every chart rendered to find them
	Notes     []string         `json:"notes"`     // known gaps in coverage
}

type inventoryImage struct {
	// Ref is the reference exactly as rendered.
	Ref string `json:"ref"`

	// Status is how Ref is pinned: digest | tag | latest | untagged.
	Status string `json:"status"`

	// SetBy is nic when NIC's manifests or values chose the reference, chart
	// when it is the chart's default or hard-coded in the chart.
	SetBy string `json:"setBy"`

	// ScanRef is the immutable reference to scan: the fully qualified name
	// plus the digest the registry returned when this file was generated.
	// For a digest-pinned image it is the pinned digest.
	ScanRef   string `json:"scanRef,omitempty"`
	Digest    string `json:"digest,omitempty"`
	MultiArch bool   `json:"multiArch,omitempty"`

	// Mutable is true when Ref isn't pinned by digest: a later pull may
	// return a different image than the one scanned.
	Mutable bool `json:"mutable"`

	// TagMismatch is set when a digest pin records a tag that resolves to a
	// different digest than the one pinned. The pinned digest is what gets
	// deployed and scanned; the tag next to it does not describe that image.
	TagMismatch string `json:"tagMismatch,omitempty"`

	// TagCheckError is set when a digest pin's tag couldn't be looked up, so
	// whether the tag matches the pinned digest is unknown.
	TagCheckError string `json:"tagCheckError,omitempty"`

	// Platforms lists the image Digest provides for each platform NIC can
	// deploy on, with that platform's own digest: the exact image a node of
	// that architecture pulls, and what gets scanned.
	Platforms []platformDigest `json:"platforms,omitempty"`

	// MissingPlatforms lists platforms NIC can deploy on that the vendor
	// doesn't publish this image for: a deployment on that architecture
	// can't run it. Recorded as a fact, not a failure.
	MissingPlatforms []string `json:"missingPlatforms,omitempty"`

	// Sources lists where the reference was found, sorted.
	Sources []string `json:"sources"`

	// Error is set when the registry lookup failed; nothing above that comes
	// from the registry is recorded, and the image can't be scanned.
	Error string `json:"error,omitempty"`
}

// digestResolver is what writeInventory needs from a registry client; the
// real one is *resolver, and tests supply canned answers.
type digestResolver interface {
	resolve(ctx context.Context, ref string) resolution
}

// writeInventory resolves every image and writes the inventory as indented
// JSON. lookupRef maps a rendered reference to the one to look up (it adds
// the tag NIC records beside a digest the chart renders alone). platforms are
// the platforms r was asked to read; each image's MissingPlatforms is
// measured against them.
//
// It returns false if any lookup failed. The file is still written, with the
// error recorded on that image, so the failure is visible to the consumer.
func (i *inventory) writeInventory(ctx context.Context, w io.Writer, r digestResolver, lookupRef func(string) string, platforms []string) (bool, error) {
	out := inventoryFile{
		Generated: time.Now().UTC().Format(time.RFC3339),
		Images:    []inventoryImage{},
		Charts:    nonNil(i.charts),
		Notes:     nonNil(i.notes),
	}
	ok := true
	for _, ref := range i.sortedRefs() {
		img := i.images[ref]
		status := pinStatus(ref)
		sources := append([]string(nil), img.sources...)
		sort.Strings(sources)
		e := inventoryImage{
			Ref:     ref,
			Status:  status,
			SetBy:   "chart",
			Mutable: status != statusDigest,
			Sources: sources,
		}
		if img.setByNIC {
			e.SetBy = "nic"
		}
		res := r.resolve(ctx, lookupRef(ref))
		if res.err != nil {
			e.Error = res.err.Error()
			ok = false
		} else {
			name, _, _ := splitRef(ref)
			e.Digest = res.digest
			e.MultiArch = res.multiArch
			e.ScanRef = normalizeName(name) + "@" + res.digest
			e.TagMismatch = res.tagMismatch
			e.TagCheckError = res.tagCheckErr
			e.Platforms = res.platforms
			e.MissingPlatforms = missingPlatforms(platforms, res.platforms)
		}
		out.Images = append(out.Images, e)
	}

	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return ok, enc.Encode(out)
}

// nonNil returns s, or an empty slice for nil, so the JSON has [] not null.
func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
