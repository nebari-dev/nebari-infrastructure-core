// Command imagepin inventories the images NIC's manifests and charts render,
// so they can be reviewed and scanned for vulnerabilities.
//
// It renders NIC's own GitOps output (pkg/argocd.WriteAllToGit), then renders
// every vendor Helm chart those Argo CD Applications reference, at the pinned
// chart version and with NIC's values, and collects every image reference in
// the result.
//
// This is a developer tool, like cmd/docgen. The nic binary never imports it,
// and it never changes a file in the repository.
//
// Adapted from internal/imageinventory in nebari-dev/nebari-infrastructure-core
// PR #747 (closed, unmerged).
//
// Usage:
//
//	go run ./cmd/imagepin list                       # what NIC deploys, and who set each reference
//	go run ./cmd/imagepin inventory -o images.json   # machine-readable list for scanning
//
// Rendering needs network access to the chart repositories, OCI chart
// registries and GitHub (for Git-hosted charts), but not to any image
// registry: references are listed exactly as rendered.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sort"
	"strings"
	"text/tabwriter"
)

func main() {
	os.Exit(imagepin())
}

// imagepin is main with an exit code, so its deferred cleanup runs before
// os.Exit.
func imagepin() int {
	commands := map[string]bool{"list": true, "inventory": true}
	if len(os.Args) < 2 || !commands[os.Args[1]] {
		fmt.Fprintln(os.Stderr, "usage: imagepin list|inventory [-kube-version v1.34.0] [-o file]")
		return 2
	}
	cmd := os.Args[1]

	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	kubeVersion := fs.String("kube-version", "v1.34.0", "Kubernetes version charts are rendered for")
	outPath := fs.String("o", "", "inventory: write the JSON here instead of stdout")
	_ = fs.Parse(os.Args[2:])

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	// A render failure exits before any output file is created, so a
	// pipeline never scans a partial inventory.
	inv := newInventory()
	r, err := run(ctx, inv, *kubeVersion)
	if err != nil {
		fmt.Fprintln(os.Stderr, "imagepin:", err)
		return 1
	}
	defer r.close()

	switch cmd {
	case "list":
		inv.printList(os.Stdout)
		inv.printFooter(os.Stdout)
	case "inventory":
		// JSON only on the output, so a pipeline can parse it; messages go to stderr.
		if err := writeInventoryTo(inv, *outPath); err != nil {
			fmt.Fprintln(os.Stderr, "imagepin: write inventory:", err)
			return 1
		}
	}
	return 0
}

// writeInventoryTo writes the inventory to path, or to stdout when path is
// empty. A file that could not be written completely is removed.
func writeInventoryTo(inv *inventory, path string) error {
	if path == "" {
		return inv.writeInventory(os.Stdout)
	}
	f, err := os.Create(path) //nolint:gosec // -o is the operator's chosen output path.
	if err != nil {
		return err
	}
	err = inv.writeInventory(f)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(path) //nolint:gosec // The same operator-chosen path created above.
	}
	return err
}

// Pin statuses returned by pinStatus.
const (
	statusDigest   = "digest"
	statusTag      = "tag"
	statusLatest   = "latest"
	statusUntagged = "untagged"
)

// pinStatus classifies an image reference as rendered.
func pinStatus(ref string) string {
	if strings.Contains(ref, "@sha256:") {
		return statusDigest
	}
	// A tag is a ':' after the last '/'. A ':' before it is a registry port.
	name := ref[strings.LastIndex(ref, "/")+1:]
	switch {
	case strings.HasSuffix(name, ":latest"):
		return statusLatest
	case strings.Contains(name, ":"):
		return statusTag
	default:
		return statusUntagged // the runtime will pull :latest
	}
}

func setBy(img *image) string {
	if img.setByNIC {
		return "NIC"
	}
	return "chart"
}

func (i *inventory) sortedRefs() []string {
	refs := make([]string, 0, len(i.images))
	for ref := range i.images {
		refs = append(refs, ref)
	}
	sort.Strings(refs)
	return refs
}

func (i *inventory) printList(w io.Writer) {
	counts := map[string]int{}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "STATUS\tSET BY\tIMAGE\tFOUND IN")
	for _, ref := range i.sortedRefs() {
		img := i.images[ref]
		status := pinStatus(ref)
		counts[status]++
		sort.Strings(img.sources)
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", status, setBy(img), ref, img.sources[0])
		for _, s := range img.sources[1:] {
			_, _ = fmt.Fprintf(tw, "\t\t\t%s\n", s)
		}
	}
	_ = tw.Flush()
	_, _ = fmt.Fprintf(w, "\n%d images: %d digest, %d tag only, %d latest, %d untagged\n",
		len(i.images), counts[statusDigest], counts[statusTag], counts[statusLatest], counts[statusUntagged])
}

func (i *inventory) printFooter(w io.Writer) {
	if len(i.charts) > 0 {
		_, _ = fmt.Fprintln(w, "\nCharts rendered:")
		for _, c := range i.charts {
			_, _ = fmt.Fprintln(w, "  "+c)
		}
	}
	if len(i.notes) > 0 {
		_, _ = fmt.Fprintln(w, "\nNotes (not covered by this listing):")
		for _, n := range i.notes {
			_, _ = fmt.Fprintln(w, "  - "+n)
		}
	}
}
