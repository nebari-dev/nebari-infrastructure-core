package main

import (
	"fmt"
	"sort"
	"strings"
)

// pinEdit is one line to change so a digest pin moves to the digest its tag
// resolves to now: in a values file (path is the YAML path of the key) or in
// one of NIC's own manifests (path is empty; old is replaced by value).
type pinEdit struct {
	file, path, old, value string
}

func (e pinEdit) String() string {
	if e.path == "" {
		return fmt.Sprintf("%s\n          replace: %s\n             with: %s", e.file, e.old, e.value)
	}
	return fmt.Sprintf("%s\n          %s: %q", e.file, e.path, e.value)
}

// pinEdits finds where NIC writes the pin name:tag@pinned and returns the
// edit that replaces pinned with now in each place. sources are where the
// rendered image was found; when they are all NIC's own manifests, the
// reference is replaced in place. Otherwise the values files are searched
// for the three forms the plan writes: a digest field beside a matching
// repository, a tag of "tag@pinned" beside one, and a full reference string.
func pinEdits(files []valueFile, sources []string, name, tag, pinned, now string) []pinEdit {
	if allManifests(sources) {
		var out []pinEdit
		for _, s := range sources {
			out = append(out, pinEdit{file: s, old: name + ":" + tag + "@" + pinned, value: name + ":" + tag + "@" + now})
		}
		return out
	}
	byKey := map[string]pinEdit{}
	for _, vf := range files {
		var visit func(node map[string]any, path []string)
		visit = func(node map[string]any, path []string) {
			if repo, _ := node["repository"].(string); repo != "" && strings.Contains(repo, "/") && strings.HasSuffix(name, repo) {
				switch {
				case node["digest"] == pinned && node["tag"] == tag:
					e := pinEdit{file: vf.source, path: strings.Join(append(append([]string{}, path...), "digest"), "."), value: now}
					byKey[e.file+" "+e.path] = e
				case node["tag"] == tag+"@"+pinned:
					e := pinEdit{file: vf.source, path: strings.Join(append(append([]string{}, path...), "tag"), "."), value: tag + "@" + now}
					byKey[e.file+" "+e.path] = e
				}
			}
			for k, v := range node {
				p := append(append([]string{}, path...), k)
				switch child := v.(type) {
				case map[string]any:
					visit(child, p)
				case string:
					n, t, d := splitRef(child)
					if d == pinned && t == tag && normalizeName(n) == normalizeName(name) {
						e := pinEdit{file: vf.source, path: strings.Join(p, "."), value: n + ":" + t + "@" + now}
						byKey[e.file+" "+e.path] = e
					}
				}
			}
		}
		visit(vf.values, nil)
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
