package argocd

import (
	"context"
	_ "embed" // for the Application manifests
	"encoding/json"
	"fmt"
	"path"
	"strconv"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	yamlserializer "k8s.io/apimachinery/pkg/runtime/serializer/yaml"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/nebari-dev/nebari-infrastructure-core/pkg/status"
)

// What NIC gives Argo CD to work with (ADR-0024). NIC writes what it knows
// about the cluster on Argo CD's cluster Secret and applies two Applications:
//
//   - nebari-addons installs the add-ons the cluster needs, from the chart in
//     this repository. NIC applies it at every deploy.
//   - nebari-root installs Nebari, from the nebari-charts repository. NIC
//     creates it once and never changes it again: its version and its values
//     belong to the user.
const (
	// AddonsApplicationName is the Application that installs the add-ons.
	AddonsApplicationName = "nebari-addons"

	clusterSecretName = "in-cluster"
	inClusterServer   = "https://kubernetes.default.svc"

	// Labels and annotations of the cluster Secret that the nebari-argocd chart
	// reads. They are a contract with that chart: see its README.
	clusterSecretTypeLabel    = "argocd.argoproj.io/secret-type" //nolint:gosec // Label name, not a credential
	nebariClusterLabel        = "nebari.dev/cluster"
	domainAnnotation          = "nebari.dev/domain"
	httpsPortAnnotation       = "nebari.dev/https-port"
	gatewayHostPortsAnnotaton = "nebari.dev/gateway-host-ports"
	loadBalancerAnnotation    = "nebari.dev/load-balancer-annotations"
	storageClassAnnotation    = "nebari.dev/storage-class"
	// Set only when the cluster has a repository. They make the nebari-argocd
	// chart create the Application that syncs the repository's apps directory.
	repositoryLabel              = "nebari.dev/repository"
	repositoryURLAnnotation      = "nebari.dev/repository-url"
	repositoryRevisionAnnotation = "nebari.dev/repository-revision"
	repositoryPathAnnotation     = "nebari.dev/repository-path"

	// externalDNSNamespace is where external-dns runs. The add-ons chart uses
	// the same name, in charts/nebari-addons/templates/shared/external-dns.yaml.
	externalDNSNamespace = "external-dns"

	// addonsValuesFile is the file in the cluster's repository with the user's
	// values for the add-ons, relative to the cluster's directory in it.
	addonsValuesFile = "values/addons.yaml"

	labelTrue = "true"
)

// Repository is the user's repository for a cluster. NIC never writes to it.
// Argo CD reads the user's own Applications and their values for the add-ons
// from it.
type Repository struct {
	URL string
	// Revision is the branch Argo CD follows.
	Revision string
	// Path is the cluster's directory in the repository. Empty is the root.
	Path string
}

// DNSValues is what external-dns needs to manage the cluster's DNS records.
// NIC does not create records. It tells external-dns where to work and gives it
// the credential.
type DNSValues struct {
	// Provider is the name external-dns has for the DNS provider.
	Provider string
	// ZoneName is the name of the zone the records go in.
	ZoneName string
	// Domain is the cluster's domain. external-dns only manages names under it.
	Domain string
	// SecretName and SecretData are the Secret external-dns reads its
	// credential from. Empty for a provider that needs none in the cluster.
	SecretName string
	SecretData map[string]string
}

// ClusterValues is what Nebari needs to know about the cluster it runs on.
type ClusterValues struct {
	// Domain is the platform's domain.
	Domain string
	// HTTPSPort is the port the gateway is reached on. Zero means 443.
	HTTPSPort int
	// GatewayHostPorts publishes the gateway on ports of the node, for clusters
	// without a load balancer.
	GatewayHostPorts bool
	// LoadBalancerAnnotations are set on the gateway's Service.
	LoadBalancerAnnotations map[string]string
	// StorageClass is the class for Nebari's volumes. Empty uses the default.
	StorageClass string
	// Repository is the cluster's repository, or nil when it has none.
	Repository *Repository
}

// annotations returns v as the annotations of the cluster Secret.
func (v ClusterValues) annotations() (map[string]string, error) {
	lb := v.LoadBalancerAnnotations
	if lb == nil {
		lb = map[string]string{}
	}
	lbJSON, err := json.Marshal(lb)
	if err != nil {
		return nil, fmt.Errorf("marshal load balancer annotations: %w", err)
	}
	httpsPort := v.HTTPSPort
	if httpsPort == 0 {
		httpsPort = 443
	}
	annotations := map[string]string{
		domainAnnotation:          v.Domain,
		httpsPortAnnotation:       strconv.Itoa(httpsPort),
		gatewayHostPortsAnnotaton: strconv.FormatBool(v.GatewayHostPorts),
		loadBalancerAnnotation:    string(lbJSON),
		storageClassAnnotation:    v.StorageClass,
	}
	if v.Repository != nil {
		annotations[repositoryURLAnnotation] = v.Repository.URL
		annotations[repositoryRevisionAnnotation] = v.Repository.Revision
		annotations[repositoryPathAnnotation] = v.Repository.Path
	}
	return annotations, nil
}

// WriteClusterSecret creates or updates Argo CD's Secret for the cluster it
// runs in, with values as annotations. Labels and annotations NIC does not
// own are left as they are.
func WriteClusterSecret(ctx context.Context, client kubernetes.Interface, namespace string, values ClusterValues) error {
	tracer := otel.Tracer("nebari-infrastructure-core")
	ctx, span := tracer.Start(ctx, "argocd.WriteClusterSecret")
	defer span.End()

	annotations, err := values.annotations()
	if err != nil {
		span.RecordError(err)
		return err
	}
	labels := map[string]string{
		clusterSecretTypeLabel: "cluster",
		nebariClusterLabel:     labelTrue,
	}
	if values.Repository != nil {
		labels[repositoryLabel] = labelTrue
	}
	data := map[string][]byte{
		"name":   []byte(clusterSecretName),
		"server": []byte(inClusterServer),
		"config": []byte(`{"tlsClientConfig":{"insecure":false}}`),
	}

	secrets := client.CoreV1().Secrets(namespace)
	existing, err := secrets.Get(ctx, clusterSecretName, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:        clusterSecretName,
				Namespace:   namespace,
				Labels:      labels,
				Annotations: annotations,
			},
			Type: corev1.SecretTypeOpaque,
			Data: data,
		}
		if _, err := secrets.Create(ctx, secret, metav1.CreateOptions{}); err != nil {
			span.RecordError(err)
			return fmt.Errorf("create cluster secret %s/%s: %w", namespace, clusterSecretName, err)
		}
	case err != nil:
		span.RecordError(err)
		return fmt.Errorf("get cluster secret %s/%s: %w", namespace, clusterSecretName, err)
	default:
		if existing.Labels == nil {
			existing.Labels = map[string]string{}
		}
		if existing.Annotations == nil {
			existing.Annotations = map[string]string{}
		}
		// The repository's label and annotations are NIC's too, so they go
		// when the cluster no longer has a repository.
		delete(existing.Labels, repositoryLabel)
		for _, k := range []string{repositoryURLAnnotation, repositoryRevisionAnnotation, repositoryPathAnnotation} {
			delete(existing.Annotations, k)
		}
		for k, v := range labels {
			existing.Labels[k] = v
		}
		for k, v := range annotations {
			existing.Annotations[k] = v
		}
		existing.Data = data
		if _, err := secrets.Update(ctx, existing, metav1.UpdateOptions{}); err != nil {
			span.RecordError(err)
			return fmt.Errorf("update cluster secret %s/%s: %w", namespace, clusterSecretName, err)
		}
	}

	status.Send(ctx, status.NewUpdate(status.LevelInfo, "Wrote the cluster's values on the Argo CD cluster Secret").
		WithResource("cluster-secret").
		WithAction("written"))
	return nil
}

// The two Applications, as they are applied. NIC only fills in the values that
// depend on the cluster.
var (
	//go:embed applications/nebari-addons.yaml
	addonsApplicationManifest []byte
	//go:embed applications/nebari-root.yaml
	nebariRootApplicationManifest []byte
)

// decodeApplication parses an embedded Application manifest.
func decodeApplication(manifest []byte) (*unstructured.Unstructured, error) {
	obj := &unstructured.Unstructured{}
	decoder := yamlserializer.NewDecodingSerializer(unstructured.UnstructuredJSONScheme)
	if _, _, err := decoder.Decode(manifest, nil, obj); err != nil {
		return nil, fmt.Errorf("decode Application manifest: %w", err)
	}
	return obj, nil
}

// toJSONObject converts v to the JSON object it marshals to.
func toJSONObject(v any) (map[string]any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("expected a JSON object: %w", err)
	}
	return out, nil
}

// addonsApplication returns the nebari-addons Application with infra as the
// chart's `infra` value. infra is what the cluster provider knows about the
// cluster.
//
// self is the Argo CD install NIC made, or nil. With it, the chart gets what
// it needs for Argo CD to manage itself. dnsValues says where external-dns
// works, or is nil when the cluster has no DNS provider.
//
// With a repository, the Application gets it as a second source and reads the
// user's values for the add-ons from it. A missing file is ignored, so the
// add-ons install with NIC's values until the user adds one. The repository's
// branch has to exist: Argo CD cannot sync an Application with a source it
// cannot resolve.
func addonsApplication(infra any, repo *Repository, self *Config, dnsValues *DNSValues) (*unstructured.Unstructured, error) {
	app, err := decodeApplication(addonsApplicationManifest)
	if err != nil {
		return nil, err
	}
	infraObject, err := toJSONObject(infra)
	if err != nil {
		return nil, fmt.Errorf("convert the add-ons' infra values: %w", err)
	}
	if self != nil {
		// Argo CD manages itself from the add-ons chart, at the version and
		// with the values NIC installed it with.
		values, err := toJSONObject(self.Values)
		if err != nil {
			return nil, fmt.Errorf("convert Argo CD's values: %w", err)
		}
		infraObject["argocd"] = map[string]any{
			"chartVersion": self.Version,
			"namespace":    self.Namespace,
			"values":       values,
		}
	}
	if dnsValues != nil {
		// Only where external-dns works. The credential goes in a Secret and
		// never in the Application.
		infraObject["dns"] = map[string]any{
			"provider": dnsValues.Provider,
			"zoneName": dnsValues.ZoneName,
			"domain":   dnsValues.Domain,
		}
	}
	if err := unstructured.SetNestedMap(app.Object, infraObject, "spec", "source", "helm", "valuesObject", "infra"); err != nil {
		return nil, fmt.Errorf("set the add-ons' infra values: %w", err)
	}
	if repo == nil {
		return app, nil
	}

	chart, _, err := unstructured.NestedMap(app.Object, "spec", "source")
	if err != nil {
		return nil, fmt.Errorf("read the add-ons' chart source: %w", err)
	}
	valuesFile := "$values/" + path.Join(repo.Path, addonsValuesFile)
	if err := unstructured.SetNestedField(chart, true, "helm", "ignoreMissingValueFiles"); err != nil {
		return nil, fmt.Errorf("set the add-ons' values file: %w", err)
	}
	if err := unstructured.SetNestedSlice(chart, []any{valuesFile}, "helm", "valueFiles"); err != nil {
		return nil, fmt.Errorf("set the add-ons' values file: %w", err)
	}
	values := map[string]any{
		"repoURL":        repo.URL,
		"targetRevision": repo.Revision,
		"ref":            "values",
	}
	unstructured.RemoveNestedField(app.Object, "spec", "source")
	if err := unstructured.SetNestedSlice(app.Object, []any{chart, values}, "spec", "sources"); err != nil {
		return nil, fmt.Errorf("set the add-ons' sources: %w", err)
	}
	return app, nil
}

// ApplyAddons creates or updates the nebari-addons Application. It runs at
// every deploy, so the add-ons follow the nic binary and the infrastructure.
// repo is the cluster's repository, or nil when it has none.
func ApplyAddons(ctx context.Context, client dynamic.Interface, infra any, repo *Repository, self *Config, dnsValues *DNSValues) error {
	tracer := otel.Tracer("nebari-infrastructure-core")
	ctx, span := tracer.Start(ctx, "argocd.ApplyAddons")
	defer span.End()

	app, err := addonsApplication(infra, repo, self, dnsValues)
	if err != nil {
		span.RecordError(err)
		return err
	}
	if err := ApplyApplication(ctx, client, app); err != nil {
		span.RecordError(err)
		return fmt.Errorf("apply the %s Application: %w", AddonsApplicationName, err)
	}
	return nil
}

// nebariRootApplication returns the nebari-root Application with values as its
// Helm values. With no values the manifest is used as it is.
func nebariRootApplication(values map[string]any) (*unstructured.Unstructured, error) {
	app, err := decodeApplication(nebariRootApplicationManifest)
	if err != nil {
		return nil, err
	}
	if len(values) == 0 {
		return app, nil
	}
	valuesObject, err := toJSONObject(values)
	if err != nil {
		return nil, fmt.Errorf("convert the Nebari values: %w", err)
	}
	if err := unstructured.SetNestedMap(app.Object, valuesObject, "spec", "source", "helm", "valuesObject"); err != nil {
		return nil, fmt.Errorf("set the Nebari values: %w", err)
	}
	return app, nil
}

// EnsureNebariRoot creates the nebari-root Application if the cluster does not
// have one, and reports whether it did. An existing Application is never
// changed: the user owns its version and its values, on the cluster or in
// their repository.
func EnsureNebariRoot(ctx context.Context, client dynamic.Interface, values map[string]any) (bool, error) {
	tracer := otel.Tracer("nebari-infrastructure-core")
	ctx, span := tracer.Start(ctx, "argocd.EnsureNebariRoot")
	defer span.End()

	app, err := nebariRootApplication(values)
	if err != nil {
		span.RecordError(err)
		return false, err
	}

	apps := client.Resource(ApplicationGVR).Namespace(app.GetNamespace())
	_, err = apps.Get(ctx, app.GetName(), metav1.GetOptions{})
	if err == nil {
		span.SetAttributes(attribute.Bool("created", false))
		status.Send(ctx, status.NewUpdate(status.LevelInfo, "The nebari-root Application exists, leaving it as it is").
			WithResource("argocd-application").
			WithAction("unchanged").
			WithMetadata("application", app.GetName()))
		return false, nil
	}
	if !apierrors.IsNotFound(err) {
		span.RecordError(err)
		return false, fmt.Errorf("get the %s Application: %w", app.GetName(), err)
	}

	if _, err := apps.Create(ctx, app, metav1.CreateOptions{}); err != nil {
		span.RecordError(err)
		return false, fmt.Errorf("create the %s Application: %w", app.GetName(), err)
	}
	span.SetAttributes(attribute.Bool("created", true))
	status.Send(ctx, status.NewUpdate(status.LevelSuccess, "Created the nebari-root Application").
		WithResource("argocd-application").
		WithAction("created").
		WithMetadata("application", app.GetName()))
	return true, nil
}

// WriteExternalDNSSecret creates or updates the Secret external-dns reads its
// credential from, and the namespace it lives in. It does nothing when the
// cluster has no DNS provider or the provider needs no credential in the
// cluster. It runs before the add-ons are applied. If external-dns starts
// first, its pod waits for the Secret.
func WriteExternalDNSSecret(ctx context.Context, client kubernetes.Interface, values *DNSValues) error {
	tracer := otel.Tracer("nebari-infrastructure-core")
	ctx, span := tracer.Start(ctx, "argocd.WriteExternalDNSSecret")
	defer span.End()

	if values == nil || values.SecretName == "" {
		span.SetAttributes(attribute.Bool("written", false))
		return nil
	}
	span.SetAttributes(attribute.Bool("written", true), attribute.String("secret_name", values.SecretName))

	if err := createNamespace(ctx, client, externalDNSNamespace); err != nil {
		span.RecordError(err)
		return fmt.Errorf("create namespace %s: %w", externalDNSNamespace, err)
	}

	data := make(map[string][]byte, len(values.SecretData))
	for k, v := range values.SecretData {
		data[k] = []byte(v)
	}
	secrets := client.CoreV1().Secrets(externalDNSNamespace)
	existing, err := secrets.Get(ctx, values.SecretName, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: values.SecretName, Namespace: externalDNSNamespace},
			Type:       corev1.SecretTypeOpaque,
			Data:       data,
		}
		if _, err := secrets.Create(ctx, secret, metav1.CreateOptions{}); err != nil {
			span.RecordError(err)
			return fmt.Errorf("create secret %s/%s: %w", externalDNSNamespace, values.SecretName, err)
		}
	case err != nil:
		span.RecordError(err)
		return fmt.Errorf("get secret %s/%s: %w", externalDNSNamespace, values.SecretName, err)
	default:
		existing.Data = data
		if _, err := secrets.Update(ctx, existing, metav1.UpdateOptions{}); err != nil {
			span.RecordError(err)
			return fmt.Errorf("update secret %s/%s: %w", externalDNSNamespace, values.SecretName, err)
		}
	}

	status.Send(ctx, status.NewUpdate(status.LevelInfo, "Wrote the DNS credential for external-dns").
		WithResource("external-dns-secret").
		WithAction("written"))
	return nil
}

// BootstrapParams is what Bootstrap needs.
type BootstrapParams struct {
	// Namespace is Argo CD's namespace, where the cluster Secret goes.
	Namespace string
	// Cluster is written on the cluster Secret, for Nebari.
	Cluster ClusterValues
	// AddonsInfra is the `infra` value of the nebari-addons chart: what the
	// cluster provider knows about the cluster.
	AddonsInfra any
	// NebariValues are the Helm values of the nebari-root Application when NIC
	// creates it.
	NebariValues map[string]any
	// ArgoCD is the Argo CD install NIC made: its chart version, namespace and
	// values. The add-ons chart uses it to let Argo CD manage itself. Nil
	// leaves Argo CD out of the add-ons.
	ArgoCD *Config
	// DNS says where external-dns works and holds its credential. Nil when the
	// cluster has no DNS provider, and external-dns is then not installed.
	DNS *DNSValues
}

// Bootstrap tells Argo CD what to install: it writes the cluster Secret, applies
// the nebari-addons Application and creates the nebari-root Application if it
// is missing. It reports whether it created nebari-root.
func Bootstrap(ctx context.Context, kubeconfigBytes []byte, params BootstrapParams) (bool, error) {
	tracer := otel.Tracer("nebari-infrastructure-core")
	ctx, span := tracer.Start(ctx, "argocd.Bootstrap")
	defer span.End()

	k8sClient, err := newK8sClient(kubeconfigBytes)
	if err != nil {
		span.RecordError(err)
		return false, fmt.Errorf("create Kubernetes client: %w", err)
	}
	dynamicClient, err := NewDynamicClient(kubeconfigBytes)
	if err != nil {
		span.RecordError(err)
		return false, fmt.Errorf("create dynamic client: %w", err)
	}

	if err := WriteClusterSecret(ctx, k8sClient, params.Namespace, params.Cluster); err != nil {
		span.RecordError(err)
		return false, err
	}
	if err := WriteExternalDNSSecret(ctx, k8sClient, params.DNS); err != nil {
		span.RecordError(err)
		return false, err
	}
	if err := ApplyAddons(ctx, dynamicClient, params.AddonsInfra, params.Cluster.Repository, params.ArgoCD, params.DNS); err != nil {
		span.RecordError(err)
		return false, err
	}
	created, err := EnsureNebariRoot(ctx, dynamicClient, params.NebariValues)
	if err != nil {
		span.RecordError(err)
		return false, err
	}
	return created, nil
}
