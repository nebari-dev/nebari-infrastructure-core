package cluster

import (
	"context"
	"reflect"
	"time"

	"github.com/nebari-dev/nebari-infrastructure-core/pkg/config"
)

// Fixed NodePorts for the gateway's Envoy service when InfraSettings.
// GatewayHostAddress is set. The provider maps host ports to these values at
// cluster creation, and the ArgoCD templates pin the Envoy service to them,
// so both sides agree without runtime coordination.
const (
	// GatewayHTTPNodePort backs the gateway's HTTP listener (host port 80).
	GatewayHTTPNodePort = 30080
	// GatewayHTTPSNodePort backs the gateway's HTTPS listener (host port
	// https_port, default 443).
	GatewayHTTPSNodePort = 30443
)

// Fixed name and namespace of the gateway's Envoy service when InfraSettings.
// GatewayHostAddress is set. Envoy Gateway otherwise generates a name with a
// hash suffix; pinning it lets the provider point in-cluster DNS for the
// platform domain at the service before ArgoCD has created it.
const (
	GatewayServiceName      = "nebari-gateway"
	GatewayServiceNamespace = "envoy-gateway-system"
)

// ConfigTyped is an optional capability a cluster Provider may implement to
// expose the Go type of its configuration struct. It is deliberately NOT part
// of the Provider interface: schema generation (cmd/docgen) and config
// scaffolding (a future `nic init`) discover it via a type assertion, so a
// provider self-describes its config type without a separate registry of types
// to keep in sync, and providers that don't need it (including out-of-tree ones
// per ADR-0004) are unaffected. Mirrors the optional-interface pattern already
// used for provider capabilities (e.g. the backup-role resolver in pkg/nic).
type ConfigTyped interface {
	ConfigType() reflect.Type
}

// BackupBucketSpec describes an object-storage bucket/container the provider's
// Terraform module should provision for Longhorn backups. A nil *BackupBucketSpec
// in DeployOptions means "do not provision" (external or pre-existing bucket).
type BackupBucketSpec struct {
	// Name is the S3 bucket name (AWS) or storage container name (Azure).
	Name string
	// StorageAccount is the Azure storage account name (Azure only; empty for AWS).
	StorageAccount string
	// Create asks the module to provision the bucket/container. When false the
	// spec still carries the bucket Name for other wiring (e.g. scoping the Pod
	// Identity IAM policy to a pre-existing bucket), but no bucket is created.
	Create bool
	// PodIdentity asks the module to provision a keyless IAM-role association
	// (EKS Pod Identity) for Longhorn's service account, scoped to Name. AWS-only;
	// set when the S3 target uses keyless auth (no static credentials).
	PodIdentity bool
	// ForceDestroy allows `tofu destroy` to remove a non-empty bucket. Derived
	// from the inverse of the target's retain_on_destroy (default false => retain).
	// Only meaningful when Create is true.
	ForceDestroy bool
}

// DeployOptions holds runtime flags for infrastructure deployment.
type DeployOptions struct {
	DryRun  bool
	Timeout time.Duration

	// PlanOut, when non-empty, is the path the provider writes its
	// human-readable dry-run plan to. Only meaningful when DryRun is true and
	// InfraSettings.ProducesPlan is true; nic.Deploy rejects it otherwise.
	PlanOut string

	// TrustBundle is the resolved top-level CA bundle (base64-encoded PEM),
	// passed so providers can apply it without seeing the full NebariConfig.
	TrustBundle string

	// BackupBucket, when non-nil, asks the provider to provision a Longhorn
	// backup bucket/container in its Terraform module.
	BackupBucket *BackupBucketSpec
}

// DestroyOptions holds runtime flags for infrastructure destruction.
type DestroyOptions struct {
	DryRun  bool
	Force   bool
	Timeout time.Duration

	// TrustBundle mirrors DeployOptions.TrustBundle; destroy must compute the
	// same tofu variables as deploy for the plan to match.
	TrustBundle string

	// BackupBucket, when non-nil, describes a NIC-provisioned Longhorn backup
	// bucket/container. When its ForceDestroy is false (retain_on_destroy on),
	// providers remove it from Terraform state before destroy so it (and its
	// backups) survive teardown.
	BackupBucket *BackupBucketSpec
}

// InfraSettings describes provider-specific Kubernetes infrastructure settings.
// The ArgoCD writer and deploy command use these to configure templates
// without importing provider packages or switching on provider names.
type InfraSettings struct {
	// StorageClass is the default Kubernetes StorageClass for persistent volumes.
	// Examples: "gp3" (AWS), "hcloud-volumes" (Hetzner), "standard" (local)
	StorageClass string

	// GatewayHostAddress is the address the platform is reached at when the
	// gateway is published on host ports of a cluster node instead of a
	// LoadBalancer service. Non-empty means host-port publishing: the
	// gateway's Envoy service is pinned to the fixed NodePorts above and the
	// provider maps them to host ports on this address at cluster creation
	// (kind extraPortMappings). The ports may be published on only some of the
	// nodes, so the Envoy service also forwards across nodes
	// (externalTrafficPolicy: Cluster), which does not preserve the client
	// source IP. Empty means the gateway gets a LoadBalancer service. Only the
	// local provider sets this, to 127.0.0.1: a development cluster should not
	// be exposed to the LAN, and loopback needs no DNS.
	GatewayHostAddress string

	// KubeletDirectScrape selects how the OpenTelemetry collector scrapes
	// kubelet metrics. True means the collector scrapes each kubelet directly
	// at the node IP on port 10250, authorised by the nodes/metrics RBAC
	// resource alone (no nodes/proxy). False (the zero value) keeps the
	// API-server proxy route. A provider sets true only once its kubelet
	// serving certificate verifies against the cluster CA and port 10250 is
	// reachable from pods; until then it leaves this unset.
	KubeletDirectScrape bool

	// LoadBalancerAnnotations are added to the Gateway's provisioned LoadBalancer Service.
	// Used by providers whose cloud controller manager requires annotations
	// (e.g., {"load-balancer.hetzner.cloud/location": "ash"}).
	LoadBalancerAnnotations map[string]string

	// KeycloakBasePath is appended to the Keycloak service URL for the operator.
	// Most providers leave this empty. Providers using the Keycloak legacy chart
	// (keycloakx) need "/auth" because that chart serves under the /auth context path,
	// while the modern Bitnami chart serves at the root.
	KeycloakBasePath string

	// HTTPSPort is the port for the Gateway's HTTPS listener and HTTP-to-HTTPS redirects.
	// Leave as 0 for the standard port 443. NewTemplateData normalizes 0 to 443.
	// Providers running behind a non-standard HTTPS port (e.g., development on 8443)
	// can override this.
	HTTPSPort int

	// RWXStorageClass is the name of the NIC-managed StorageClass that provides
	// ReadWriteMany volumes on a cloud-managed shared filesystem, if the
	// cluster config enables one. Empty means NIC created no such class.
	// Examples: "efs-sc" (AWS EFS), "azurefile-nfs" (Azure Files over NFS).
	RWXStorageClass string

	// ProducesPlan indicates whether a dry run of this provider produces a
	// plan it can write to DeployOptions.PlanOut. True for providers that plan
	// infrastructure changes with OpenTofu (AWS, Azure). Providers whose dry
	// run is a no-op or a summary line leave it false so nic.Deploy can reject
	// a PlanOut that would silently produce nothing.
	ProducesPlan bool

	// SupportsLocalGitOps indicates whether this provider can use local file:// git repos.
	// True for providers where cluster nodes can access host filesystem paths (local, kind, k3s).
	// Cloud providers (AWS, GCP, Azure) return false - their nodes can't see the dev machine's FS.
	SupportsLocalGitOps bool

	// LonghornEnabled indicates whether the Longhorn distributed block storage
	// (and therefore the Longhorn UI) is deployed by this provider for the given
	// cluster config. Used by the foundational deploy flow to decide whether to
	// expose longhorn.<domain> through the gateway and provision an OIDC client.
	LonghornEnabled bool
}

// Provider defines the interface that all cloud providers must implement.
//
// This interface establishes the abstraction boundary between CLI commands and
// provider implementations. CLI commands depend only on this interface, never on
// concrete provider types, enabling new providers to be added without modifying
// CLI code (Open/Closed Principle).
//
// Methods receive only the data they need (projectName, ClusterConfig, options)
// rather than the full NebariConfig, so providers never see DNS, certificate,
// or git repository settings.
type Provider interface {
	// Name returns the short provider identifier used in CLI output, logging,
	// and OpenTelemetry span attributes (e.g., "aws", "gcp", "azure", "local").
	Name() string

	// Validate checks that the configuration is valid before any infrastructure
	// operations. This includes verifying required fields, validating formats,
	// and checking cloud-specific constraints (e.g., valid regions, instance types).
	Validate(ctx context.Context, projectName string, clusterConfig *config.ClusterConfig) error

	// Deploy creates or updates infrastructure to match the desired configuration.
	// Implementations are responsible for idempotency: running Deploy multiple times
	// with the same config should converge to the same infrastructure state. The
	// backing tool is provider-specific (e.g., OpenTofu for AWS, hetzner-k3s for
	// Hetzner). Use DeployOptions.DryRun to preview changes without applying them.
	// domain is the platform's top-level domain (empty when none is configured),
	// for providers that set up cluster-level networking for it.
	Deploy(ctx context.Context, projectName, domain string, clusterConfig *config.ClusterConfig, opts DeployOptions) error

	// Destroy tears down all infrastructure resources in the correct order,
	// respecting dependencies (e.g., node groups before cluster, cluster before VPC).
	// The backing tool is provider-specific.
	Destroy(ctx context.Context, projectName string, clusterConfig *config.ClusterConfig, opts DestroyOptions) error

	// GetKubeconfig generates a kubeconfig file for authenticating with the
	// Kubernetes cluster. The returned bytes can be written to a file or used
	// directly with Kubernetes client libraries.
	GetKubeconfig(ctx context.Context, projectName string, clusterConfig *config.ClusterConfig) ([]byte, error)

	// Summary returns key-value pairs describing provider-specific configuration
	// for display purposes. This allows CLI commands to show details like region
	// or project in confirmation prompts without importing provider packages.
	// Used in destructive operations to help users confirm they're targeting
	// the correct infrastructure (e.g., distinguishing clusters with the same
	// name in different regions).
	Summary(clusterConfig *config.ClusterConfig) map[string]string

	// InfraSettings returns provider-specific Kubernetes infrastructure settings.
	// CLI commands and the ArgoCD writer use these to configure templates
	// without importing provider packages or switching on provider names.
	InfraSettings(clusterConfig *config.ClusterConfig) InfraSettings
}
