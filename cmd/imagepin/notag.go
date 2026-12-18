package main

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"oras.land/oras-go/v2/registry/remote"
)

// noTag is a NIC-set image pinned by digest with no tag recorded, so there is
// no tag to check against the digest. version is what the pinned image's
// org.opencontainers.image.version annotations say, for suggesting a tag.
type noTag struct {
	ref     string
	sources []string
	version versionInfo
	places  []pinEdit // where NIC writes the pin; value is the reference as written
}

// versionInfo is the version annotation found on a pinned digest. values are
// the distinct org.opencontainers.image.version values, sorted. err is set
// when the manifest could not be read.
type versionInfo struct {
	values []string
	err    string
}

const versionAnnotation = "org.opencontainers.image.version"

// annotatedManifest is the part of an image manifest or index that carries
// version annotations: on the manifest itself, or on an index's entries.
type annotatedManifest struct {
	Annotations map[string]string `json:"annotations"`
	Manifests   []struct {
		Platform struct {
			OS string `json:"os"`
		} `json:"platform"`
		Annotations map[string]string `json:"annotations"`
	} `json:"manifests"`
}

// imageVersion reads the org.opencontainers.image.version annotations of the
// manifest at digest: its own, and for an index, those of its entries. Index
// entries for other objects, such as attestations (platform "unknown"), are
// skipped. It is a read-only GET of the manifest.
func (r *resolver) imageVersion(ctx context.Context, name, digest string) versionInfo {
	repo, err := remote.NewRepository(normalizeName(name))
	if err != nil {
		return versionInfo{err: err.Error()}
	}
	repo.Client = r.client
	_, rc, err := repo.FetchReference(ctx, digest)
	if err != nil {
		return versionInfo{err: err.Error()}
	}
	defer func() { _ = rc.Close() }()
	var m annotatedManifest
	if err := json.NewDecoder(rc).Decode(&m); err != nil {
		return versionInfo{err: err.Error()}
	}
	return versionInfo{values: annotatedVersions(m)}
}

func annotatedVersions(m annotatedManifest) []string {
	seen := map[string]bool{}
	if v := m.Annotations[versionAnnotation]; v != "" {
		seen[v] = true
	}
	for _, e := range m.Manifests {
		if e.Platform.OS == "unknown" {
			continue
		}
		if v := e.Annotations[versionAnnotation]; v != "" {
			seen[v] = true
		}
	}
	out := make([]string, 0, len(seen))
	for v := range seen {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

// versionTag matches a version annotation that is a plain version number,
// with an optional leading "v".
var versionTag = regexp.MustCompile(`^v?[0-9]+(\.[0-9]+)*$`)

// suggestion says which tag to record beside a digest pinned without one.
// tag is empty when no single tag can be suggested.
type suggestion struct {
	tag, why string
}

// suggestTag turns the version annotations of a pinned digest into a tag.
//   - One value that is a plain version number is suggested as it is.
//   - Several values that all start with the same plain version number,
//     followed by "-" and a suffix, suggest that version number: the values
//     differ only by a variant suffix, as busybox's "1.37.0-glibc" and
//     "1.37.0-musl" do.
//   - Anything else suggests nothing and says what was found, because the
//     annotation may name a variant tag rather than the image's version.
func suggestTag(v versionInfo) suggestion {
	switch {
	case v.err != "":
		return suggestion{why: "the pinned manifest could not be read for a version annotation: " + v.err}
	case len(v.values) == 0:
		return suggestion{why: "the pinned manifest has no " + versionAnnotation + " annotation"}
	case len(v.values) == 1:
		if versionTag.MatchString(v.values[0]) {
			return suggestion{tag: v.values[0], why: "the pinned manifest's " + versionAnnotation + " annotation"}
		}
		return suggestion{why: fmt.Sprintf("the pinned manifest's %s annotation is %q, which is not a plain version number", versionAnnotation, v.values[0])}
	}
	prefix := v.values[0]
	if i := strings.Index(prefix, "-"); i > 0 {
		prefix = prefix[:i]
	}
	same := versionTag.MatchString(prefix)
	for _, val := range v.values {
		if !strings.HasPrefix(val, prefix+"-") {
			same = false
		}
	}
	if same {
		return suggestion{tag: prefix, why: fmt.Sprintf("the pinned manifest's %s annotations are %s, which differ only by a suffix", versionAnnotation, quoteList(v.values))}
	}
	return suggestion{why: fmt.Sprintf("the pinned manifest's %s annotations differ: %s", versionAnnotation, quoteList(v.values))}
}

func quoteList(vals []string) string {
	q := make([]string, len(vals))
	for i, v := range vals {
		q[i] = fmt.Sprintf("%q", v)
	}
	return strings.Join(q, ", ")
}

// pinPlaces finds where NIC writes the pin name@digest with no tag, in NIC's
// values files or its own manifests, and returns each place with the
// reference as written there. sources are where the rendered image was
// found; when they are all NIC's own manifests, the pin is in those files.
func pinPlaces(files []valueFile, sources []string, name, digest string) []pinEdit {
	byKey := map[string]pinEdit{}
	if allManifests(sources) {
		for _, s := range sources {
			byKey[s] = pinEdit{file: s, value: name + "@" + digest}
		}
	} else {
		for _, vf := range files {
			visitValues(vf.values, nil, func(node any, path []string) {
				p := strings.Join(path, ".")
				switch v := node.(type) {
				case string:
					n, t, d := splitRef(v)
					if d == digest && t == "" && normalizeName(n) == normalizeName(name) {
						byKey[vf.source+" "+p] = pinEdit{file: vf.source, path: p, value: v}
					}
				case map[string]any:
					repo, _ := v["repository"].(string)
					tag, _ := v["tag"].(string)
					if repo != "" && strings.Contains(repo, "/") && strings.HasSuffix(name, repo) && v["digest"] == digest && tag == "" {
						byKey[vf.source+" "+p] = pinEdit{file: vf.source, path: p, value: v["digest"].(string)}
					}
				}
			})
		}
	}
	keys := make([]string, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]pinEdit, 0, len(keys))
	for _, k := range keys {
		out = append(out, byKey[k])
	}
	return out
}

// visitValues calls fn for every node of a values tree, maps, lists and
// scalars, with the path to it. List indexes are written as "[i]".
func visitValues(node any, path []string, fn func(node any, path []string)) {
	fn(node, path)
	switch v := node.(type) {
	case map[string]any:
		for k, child := range v {
			visitValues(child, append(append([]string{}, path...), k), fn)
		}
	case []any:
		for i, child := range v {
			idx := fmt.Sprintf("[%d]", i)
			p := append([]string{}, path...)
			if len(p) > 0 {
				p[len(p)-1] += idx
			} else {
				p = append(p, idx)
			}
			visitValues(child, p, fn)
		}
	}
}
