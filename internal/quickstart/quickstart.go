// Package quickstart renders the config and software pack Applications that
// `nic quickstart` deploys: a local kind cluster with Nebi and the Data
// Science Pack installed on top.
//
// The pack Applications are applied directly to the cluster, not committed to
// the GitOps repository. See ApplyPacks.
package quickstart

import (
	"bytes"
	"context"
	"embed"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
	"text/template"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	yamlserializer "k8s.io/apimachinery/pkg/runtime/serializer/yaml"
	"k8s.io/client-go/dynamic"

	"github.com/nebari-dev/nebari-infrastructure-core/pkg/argocd"
)

const (
	// ProjectName is the project_name of the quickstart cluster. It is fixed so
	// re-running the quickstart reuses the same kind cluster.
	ProjectName = "nebari-quickstart"
	// DefaultDomain resolves every subdomain to 127.0.0.1 through public DNS, so
	// no /etc/hosts edits are needed.
	DefaultDomain = "nebari.lvh.me"

	packsDir = "templates/packs"
	// fieldManager owns the pack fields quickstart applies.
	fieldManager = "nic-quickstart"
)

//go:embed templates
var templates embed.FS

// Options are the values the quickstart config is rendered from.
type Options struct {
	Domain    string
	HTTPPort  int
	HTTPSPort int
}

const (
	defaultHTTPPort  = 80
	defaultHTTPSPort = 443
)

// Validate checks the ports, so a bad flag fails before the config is written.
// The local provider runs the same checks, but only inside Deploy, after the
// file exists. Remove this once `nic validate` runs the cluster provider's
// checks (https://github.com/nebari-dev/nebari-infrastructure-core/issues/520).
func (o Options) Validate() error {
	for _, p := range []struct {
		flag string
		port int
	}{
		{"--http-port", o.HTTPPort},
		{"--https-port", o.HTTPSPort},
	} {
		if p.port < 0 || p.port > 65535 {
			return fmt.Errorf("%s must be between 1 and 65535, got %d", p.flag, p.port)
		}
	}

	httpPort, httpsPort := o.HTTPPort, o.HTTPSPort
	if httpPort == 0 {
		httpPort = defaultHTTPPort
	}
	if httpsPort == 0 {
		httpsPort = defaultHTTPSPort
	}
	if httpPort == httpsPort {
		return fmt.Errorf("--http-port and --https-port must differ, both are %d", httpPort)
	}
	return nil
}

// RenderConfig validates opts and renders the NIC config for the quickstart
// cluster.
func RenderConfig(opts Options) ([]byte, error) {
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	data := struct {
		Options
		ProjectName string
	}{Options: opts, ProjectName: ProjectName}
	return render("templates/config.yaml.tmpl", data)
}

// RenderPacks renders the pack Applications for domain, keyed by file name.
func RenderPacks(domain string) (map[string][]byte, error) {
	entries, err := fs.ReadDir(templates, packsDir)
	if err != nil {
		return nil, fmt.Errorf("read pack templates: %w", err)
	}
	packs := make(map[string][]byte, len(entries))
	for _, e := range entries {
		name := strings.TrimSuffix(e.Name(), ".tmpl")
		content, err := render(path.Join(packsDir, e.Name()), struct{ Domain string }{domain})
		if err != nil {
			return nil, err
		}
		packs[name] = content
	}
	return packs, nil
}

// PackNames returns the names of the packs the quickstart installs.
func PackNames() ([]string, error) {
	entries, err := fs.ReadDir(templates, packsDir)
	if err != nil {
		return nil, fmt.Errorf("read pack templates: %w", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, strings.TrimSuffix(e.Name(), ".yaml.tmpl"))
	}
	return names, nil
}

// ApplyPacks server-side applies the pack Applications to the cluster that
// kubeconfig points at. They are applied directly rather than committed to the
// GitOps repository: a quickstart cluster is throwaway, and Argo CD still syncs
// each pack from its pinned chart under the nebari-apps project. The apply
// forces ownership of the fields the templates set, so a rerun resets edits
// made to them in the cluster and re-creates a deleted pack.
func ApplyPacks(ctx context.Context, kubeconfig []byte, packs map[string][]byte) error {
	tracer := otel.Tracer("nebari-infrastructure-core")
	ctx, span := tracer.Start(ctx, "quickstart.ApplyPacks")
	defer span.End()

	span.SetAttributes(attribute.Int("pack_count", len(packs)))

	client, err := argocd.NewDynamicClient(kubeconfig)
	if err != nil {
		span.RecordError(err)
		return err
	}
	if err := applyPacks(ctx, client, packs); err != nil {
		span.RecordError(err)
		return err
	}
	return nil
}

func applyPacks(ctx context.Context, client dynamic.Interface, packs map[string][]byte) error {
	decoder := yamlserializer.NewDecodingSerializer(unstructured.UnstructuredJSONScheme)
	for _, name := range slices.Sorted(maps.Keys(packs)) {
		obj := &unstructured.Unstructured{}
		if _, _, err := decoder.Decode(packs[name], nil, obj); err != nil {
			return fmt.Errorf("decode %s: %w", name, err)
		}
		if obj.GetKind() != "Application" {
			return fmt.Errorf("%s: kind is %q, want Application", name, obj.GetKind())
		}
		if _, err := client.Resource(argocd.ApplicationGVR).Namespace(obj.GetNamespace()).
			Apply(ctx, obj.GetName(), obj, metav1.ApplyOptions{FieldManager: fieldManager, Force: true}); err != nil {
			return fmt.Errorf("apply %s: %w", name, err)
		}
	}
	return nil
}

func render(name string, data any) ([]byte, error) {
	raw, err := templates.ReadFile(name)
	if err != nil {
		return nil, fmt.Errorf("read template %s: %w", name, err)
	}
	tmpl, err := template.New(path.Base(name)).Option("missingkey=error").Parse(string(raw))
	if err != nil {
		return nil, fmt.Errorf("parse template %s: %w", name, err)
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return nil, fmt.Errorf("render template %s: %w", name, err)
	}
	return buf.Bytes(), nil
}
