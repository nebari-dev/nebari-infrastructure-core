package main

import (
	"encoding/json"
	"io"
	"sort"
	"time"
)

// inventoryFile is the machine-readable image list the scanning pipeline
// consumes. Every image NIC's render produces is listed, pinned or not,
// exactly as rendered. Fields describe facts only; what to do about them
// (scan, fail, warn, open an issue) is the consumer's decision.
//
// No registry is contacted to build it: a reference that isn't pinned by
// digest is listed by tag, and whatever image the tag points to when it is
// pulled is what gets scanned.
type inventoryFile struct {
	Generated string           `json:"generated"` // UTC, RFC 3339: when the render ran
	Images    []inventoryImage `json:"images"`    // sorted by ref
	Charts    []string         `json:"charts"`    // every chart rendered to find them
	Notes     []string         `json:"notes"`     // known gaps in coverage
}

type inventoryImage struct {
	// Ref is the reference exactly as rendered. This is what gets scanned.
	Ref string `json:"ref"`

	// Status is how Ref is pinned: digest | tag | latest | untagged.
	Status string `json:"status"`

	// SetBy is nic when NIC's manifests or values chose the reference, chart
	// when it is the chart's default or hard-coded in the chart.
	SetBy string `json:"setBy"`

	// Mutable is true when Ref isn't pinned by digest: a later pull may
	// return a different image than the one scanned.
	Mutable bool `json:"mutable"`

	// Sources lists where the reference was found, sorted.
	Sources []string `json:"sources"`
}

// writeInventory writes the inventory as indented JSON.
func (i *inventory) writeInventory(w io.Writer) error {
	out := inventoryFile{
		Generated: time.Now().UTC().Format(time.RFC3339),
		Images:    []inventoryImage{},
		Charts:    nonNil(i.charts),
		Notes:     nonNil(i.notes),
	}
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
		out.Images = append(out.Images, e)
	}

	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

// nonNil returns s, or an empty slice for nil, so the JSON has [] not null.
func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
