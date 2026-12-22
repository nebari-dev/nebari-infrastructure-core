package argocd

import (
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/goccy/go-yaml"
)

// renderOtelBase renders the collector's base.yaml with the shared test data
// and parses it, so tests read the file only after template rendering. direct
// sets TemplateData.KubeletDirectScrape, selecting the per-provider kubelet
// scrape branch.
func renderOtelBase(t *testing.T, direct bool) (raw string, values map[string]any) {
	t.Helper()
	const path = "values/opentelemetry-collector/base.yaml"
	content, err := templates.ReadFile("templates/" + path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	data := seamTemplateData()
	data.KubeletDirectScrape = direct
	processed, err := processTemplate(path, content, data)
	if err != nil {
		t.Fatalf("processTemplate(%s): %v", path, err)
	}
	if err := yaml.Unmarshal(processed, &values); err != nil {
		t.Fatalf("%s is not valid YAML after rendering: %v", path, err)
	}
	return string(processed), values
}

func TestOtelBase_RendersValidValues(t *testing.T) {
	tests := []struct {
		name   string
		direct bool
	}{
		{"proxied kubelet scrape", false},
		{"direct kubelet scrape", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, values := renderOtelBase(t, tt.direct)
			if strings.TrimSpace(raw) == "" {
				t.Fatal("rendered base.yaml is empty")
			}
			if len(values) == 0 {
				t.Fatal("rendered base.yaml parsed to no values")
			}
		})
	}
}

// otelProxyRoute is the kubelet scrape route base.yaml rendered before the
// route became provider-dependent: the ClusterRole rules and the two kubelet
// scrape jobs, copied from base.yaml at 86c517f3. The one difference is that
// the `node` label replaced the labelmap that copied the node's own labels
// (#853). A provider that leaves InfraSettings.KubeletDirectScrape unset must
// keep rendering exactly these.
const otelProxyRoute = `
rules:
    - apiGroups: [""]
      resources: ["nodes"]
      verbs: ["get", "list", "watch"]
    - apiGroups: [""]
      resources: ["nodes/proxy"]
      verbs: ["get"]
jobs:
          - job_name: 'kubernetes-cadvisor'
            scheme: https
            tls_config:
              ca_file: /var/run/secrets/kubernetes.io/serviceaccount/ca.crt
            bearer_token_file: /var/run/secrets/kubernetes.io/serviceaccount/token
            kubernetes_sd_configs:
              - role: node
            relabel_configs:
              - source_labels: [__meta_kubernetes_node_name]
                regex: ${env:K8S_NODE_NAME}
                action: keep
              - source_labels: [__meta_kubernetes_node_name]
                target_label: node
              - target_label: __address__
                replacement: kubernetes.default.svc:443
              - source_labels: [__meta_kubernetes_node_name]
                regex: (.+)
                target_label: __metrics_path__
                replacement: /api/v1/nodes/$${1}/proxy/metrics/cadvisor
          - job_name: 'kubernetes-kubelet'
            scheme: https
            tls_config:
              ca_file: /var/run/secrets/kubernetes.io/serviceaccount/ca.crt
            bearer_token_file: /var/run/secrets/kubernetes.io/serviceaccount/token
            kubernetes_sd_configs:
              - role: node
            relabel_configs:
              - source_labels: [__meta_kubernetes_node_name]
                regex: ${env:K8S_NODE_NAME}
                action: keep
              - source_labels: [__meta_kubernetes_node_name]
                target_label: node
              - target_label: __address__
                replacement: kubernetes.default.svc:443
              - source_labels: [__meta_kubernetes_node_name]
                regex: (.+)
                target_label: __metrics_path__
                replacement: /api/v1/nodes/$${1}/proxy/metrics
`

// otelKubeletJobs are the scrape jobs whose route depends on the provider.
var otelKubeletJobs = []string{"kubernetes-cadvisor", "kubernetes-kubelet"}

// dig walks nested YAML maps by key and fails the test if a step is missing.
func dig(t *testing.T, v any, keys ...string) any {
	t.Helper()
	for i, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			t.Fatalf("%s is %T, want a map", strings.Join(keys[:i], "."), v)
		}
		if v, ok = m[k]; !ok {
			t.Fatalf("%s not found", strings.Join(keys[:i+1], "."))
		}
	}
	return v
}

// otelRules returns the rendered clusterRole.rules.
func otelRules(t *testing.T, values map[string]any) []any {
	t.Helper()
	rules, ok := dig(t, values, "clusterRole", "rules").([]any)
	if !ok {
		t.Fatal("clusterRole.rules is not a list")
	}
	return rules
}

// otelRuleResources returns every resource named by any rendered rule.
func otelRuleResources(t *testing.T, values map[string]any) []string {
	t.Helper()
	var out []string
	for _, r := range otelRules(t, values) {
		res, ok := dig(t, r, "resources").([]any)
		if !ok {
			t.Fatalf("rule %v: resources is not a list", r)
		}
		for _, x := range res {
			out = append(out, fmt.Sprint(x))
		}
	}
	return out
}

// otelJobs returns the rendered prometheus scrape jobs keyed by job_name.
func otelJobs(t *testing.T, values map[string]any) map[string]map[string]any {
	t.Helper()
	list, ok := dig(t, values, "config", "receivers", "prometheus", "config", "scrape_configs").([]any)
	if !ok {
		t.Fatal("scrape_configs is not a list")
	}
	jobs := map[string]map[string]any{}
	for _, j := range list {
		m, ok := j.(map[string]any)
		if !ok {
			t.Fatalf("scrape config is %T, want a map", j)
		}
		jobs[fmt.Sprint(m["job_name"])] = m
	}
	return jobs
}

// relabelReplacement returns the replacement of the job's relabel step that
// writes targetLabel, or "" if no step does.
func relabelReplacement(t *testing.T, job map[string]any, targetLabel string) string {
	t.Helper()
	steps, ok := dig(t, job, "relabel_configs").([]any)
	if !ok {
		t.Fatalf("job %v: relabel_configs is not a list", job["job_name"])
	}
	for _, s := range steps {
		m, _ := s.(map[string]any)
		if fmt.Sprint(m["target_label"]) == targetLabel {
			return fmt.Sprint(m["replacement"])
		}
	}
	return ""
}

// otelRuleVerbs returns the verbs of the rendered rule whose resources name
// resource, failing the test if no rule does.
func otelRuleVerbs(t *testing.T, values map[string]any, resource string) []any {
	t.Helper()
	for _, r := range otelRules(t, values) {
		res, _ := dig(t, r, "resources").([]any)
		if slices.Contains(res, any(resource)) {
			verbs, _ := dig(t, r, "verbs").([]any)
			return verbs
		}
	}
	t.Fatalf("no clusterRole rule names %q", resource)
	return nil
}

// proxyJob returns the named job from the parsed otelProxyRoute.
func proxyJob(t *testing.T, proxy map[string]any, name string) map[string]any {
	t.Helper()
	jobs, _ := proxy["jobs"].([]any)
	for _, j := range jobs {
		if m, _ := j.(map[string]any); fmt.Sprint(m["job_name"]) == name {
			return m
		}
	}
	t.Fatalf("otelProxyRoute has no job %q", name)
	return nil
}

// checkSharedKubeletSteps asserts that job keeps what both routes share with
// the pre-change proxy job: scheme, TLS CA, bearer token, `role: node`
// discovery, the `keep` on the collector's own node and the `node` label.
func checkSharedKubeletSteps(t *testing.T, name string, job, proxyJob map[string]any) {
	t.Helper()
	for _, key := range []string{"scheme", "tls_config", "bearer_token_file", "kubernetes_sd_configs"} {
		if !reflect.DeepEqual(job[key], proxyJob[key]) {
			t.Errorf("%s %s = %v, want %v", name, key, job[key], proxyJob[key])
		}
	}
	steps, _ := job["relabel_configs"].([]any)
	proxySteps, _ := proxyJob["relabel_configs"].([]any)
	shared := 0
	for _, want := range proxySteps {
		m, _ := want.(map[string]any)
		if m["action"] != "keep" && m["target_label"] != "node" {
			continue
		}
		shared++
		if !slices.ContainsFunc(steps, func(s any) bool { return reflect.DeepEqual(s, want) }) {
			t.Errorf("%s relabel_configs = %v, missing shared step %v", name, steps, want)
		}
	}
	if shared != 2 {
		t.Fatalf("otelProxyRoute job %s has %d keep/node steps, want 2", name, shared)
	}
}

func TestOtelCollectorBase_KubeletRoute(t *testing.T) {
	var proxy map[string]any
	if err := yaml.Unmarshal([]byte(otelProxyRoute), &proxy); err != nil {
		t.Fatalf("parse otelProxyRoute: %v", err)
	}

	tests := []struct {
		name          string
		direct        bool
		wantResources []string          // each must appear in some rule
		denyResources []string          // none may appear in any rule
		denyRaw       []string          // none may appear anywhere in the render
		wantAddress   string            // __address__ replacement on both kubelet jobs; "" skips
		wantPaths     map[string]string // job name to __metrics_path__ replacement; nil skips
		wantVerbs     map[string][]any  // resource to the exact verbs of the rule naming it; nil skips
		wantShared    bool              // kubelet jobs keep the steps shared by both routes
		wantProxy     bool              // rules and kubelet jobs deep-equal otelProxyRoute
	}{
		{
			name:          "direct route",
			direct:        true,
			wantResources: []string{"nodes", "nodes/metrics"},
			denyResources: []string{"nodes/proxy", "secrets"},
			denyRaw:       []string{"insecure_skip_verify", "/proxy/"},
			wantAddress:   "${env:K8S_NODE_IP}:10250",
			wantPaths: map[string]string{
				"kubernetes-cadvisor": "/metrics/cadvisor",
				"kubernetes-kubelet":  "/metrics",
			},
			wantVerbs:  map[string][]any{"nodes/metrics": {"get"}},
			wantShared: true,
		},
		{
			name:          "proxy route",
			direct:        false,
			denyResources: []string{"secrets"},
			denyRaw:       []string{"insecure_skip_verify"},
			wantProxy:     true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, values := renderOtelBase(t, tt.direct)

			resources := otelRuleResources(t, values)
			for _, r := range tt.wantResources {
				if !slices.Contains(resources, r) {
					t.Errorf("clusterRole.rules resources = %v, missing %q", resources, r)
				}
			}
			for _, r := range tt.denyResources {
				if slices.Contains(resources, r) {
					t.Errorf("clusterRole.rules resources = %v, must not contain %q", resources, r)
				}
			}
			for _, s := range tt.denyRaw {
				if strings.Contains(raw, s) {
					t.Errorf("rendered base.yaml contains %q", s)
				}
			}
			for res, want := range tt.wantVerbs {
				if got := otelRuleVerbs(t, values, res); !reflect.DeepEqual(got, want) {
					t.Errorf("verbs of the rule naming %q = %v, want exactly %v", res, got, want)
				}
			}

			jobs := otelJobs(t, values)
			for _, name := range otelKubeletJobs {
				job, ok := jobs[name]
				if !ok {
					t.Errorf("scrape job %q missing", name)
					continue
				}
				if tt.wantAddress != "" {
					if got := relabelReplacement(t, job, "__address__"); got != tt.wantAddress {
						t.Errorf("%s __address__ replacement = %q, want %q", name, got, tt.wantAddress)
					}
				}
				if want, ok := tt.wantPaths[name]; ok {
					if got := relabelReplacement(t, job, "__metrics_path__"); got != want {
						t.Errorf("%s __metrics_path__ replacement = %q, want %q", name, got, want)
					}
				}
				if tt.wantShared {
					checkSharedKubeletSteps(t, name, job, proxyJob(t, proxy, name))
				}
			}

			receivers := dig(t, values, "config", "service", "pipelines", "logs", "receivers")
			if !reflect.DeepEqual(receivers, []any{"otlp"}) {
				t.Errorf("config.service.pipelines.logs.receivers = %v, want [otlp]", receivers)
			}

			if tt.wantProxy {
				if got := otelRules(t, values); !reflect.DeepEqual(got, proxy["rules"]) {
					t.Errorf("clusterRole.rules = %v, want %v", got, proxy["rules"])
				}
				var got []any
				for _, name := range otelKubeletJobs {
					got = append(got, jobs[name])
				}
				if want := proxy["jobs"]; !reflect.DeepEqual(got, want) {
					t.Errorf("kubelet scrape jobs = %v, want %v", got, want)
				}
			}
		})
	}
}

// TestOtelCollectorBase_NodeLabel checks that the kubelet jobs put the node's
// name on every series as `node` and copy none of the node's own labels. Those
// come in any number, and a backend that limits labels per series (Mimir
// allows 30 by default) rejects the series that go over.
func TestOtelCollectorBase_NodeLabel(t *testing.T) {
	want := map[string]any{
		"source_labels": []any{"__meta_kubernetes_node_name"},
		"target_label":  "node",
	}
	tests := []struct {
		name   string
		direct bool
	}{
		{"proxy route", false},
		{"direct route", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, values := renderOtelBase(t, tt.direct)
			jobs := otelJobs(t, values)
			for _, name := range otelKubeletJobs {
				steps, _ := dig(t, jobs[name], "relabel_configs").([]any)
				if !slices.ContainsFunc(steps, func(s any) bool { return reflect.DeepEqual(s, want) }) {
					t.Errorf("%s relabel_configs = %v, missing %v", name, steps, want)
				}
				for _, s := range steps {
					if m, _ := s.(map[string]any); m["action"] == "labelmap" {
						t.Errorf("%s copies labels with a labelmap: %v", name, m)
					}
				}
			}
		})
	}
}

// TestOtelCollectorBase_DumpProxy prints base.yaml rendered with the proxy
// route (KubeletDirectScrape false) between ---BEGIN and ---END lines, so the
// render can be diffed against an earlier base.yaml:
//
//	NIC_DUMP_OTEL=1 go test ./pkg/argocd/ -run TestOtelCollectorBase_DumpProxy -v |
//	  sed -n '/^---BEGIN/,/^---END/p' | sed '1d;$d'
//
// It writes to stdout rather than t.Log, whose file:line prefix and
// indentation would change every line. It is skipped unless NIC_DUMP_OTEL=1,
// so CI output stays quiet.
func TestOtelCollectorBase_DumpProxy(t *testing.T) {
	if os.Getenv("NIC_DUMP_OTEL") != "1" {
		t.Skip("set NIC_DUMP_OTEL=1 to print the proxy-route render")
	}
	raw, _ := renderOtelBase(t, false)
	fmt.Print("---BEGIN\n" + raw)
	if !strings.HasSuffix(raw, "\n") {
		fmt.Println()
	}
	fmt.Println("---END")
}

// TestOtelCollectorBase_ContainerLogs checks the values that make the collector
// read every container's log files: the logsCollection preset with
// checkpoints, a container security context that can read the root-only log files
// and nothing more, tolerations that put the daemonset on control-plane nodes
// too, and a debug exporter that no longer prints every log body. None of it
// depends on the kubelet scrape route, so both routes must render the same.
func TestOtelCollectorBase_ContainerLogs(t *testing.T) {
	// want maps a dotted path in the rendered values to the YAML it must
	// deep-equal. Expected values go through the same decoder as the render,
	// so integer and list types match.
	want := []struct {
		path string
		yaml string
	}{
		{"presets.logsCollection.enabled", `true`},
		{"presets.logsCollection.storeCheckpoints", `true`},
		{"securityContext", `
runAsUser: 0
runAsGroup: 0
allowPrivilegeEscalation: false
readOnlyRootFilesystem: true
capabilities:
  drop: [ALL]
`},
		{"tolerations", `
- key: node-role.kubernetes.io/master
  operator: Exists
  effect: NoSchedule
- key: node-role.kubernetes.io/control-plane
  operator: Exists
  effect: NoSchedule
`},
		{"config.exporters.debug.verbosity", `basic`},
		// The preset appends filelog to the logs pipeline at chart render
		// time, so the values leave the receivers at otlp alone.
		{"config.service.pipelines.logs.receivers", `[otlp]`},
	}

	routes := []struct {
		name   string
		direct bool
	}{
		{"proxy route", false},
		{"direct route", true},
	}
	for _, rt := range routes {
		t.Run(rt.name, func(t *testing.T) {
			_, values := renderOtelBase(t, rt.direct)
			for _, w := range want {
				t.Run(w.path, func(t *testing.T) {
					var exp any
					if err := yaml.Unmarshal([]byte(w.yaml), &exp); err != nil {
						t.Fatalf("parse expected %s: %v", w.path, err)
					}
					got := dig(t, values, strings.Split(w.path, ".")...)
					if !reflect.DeepEqual(got, exp) {
						t.Errorf("%s = %#v, want %#v", w.path, got, exp)
					}
				})
			}
		})
	}
}
