package nic

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/nebari-dev/nebari-infrastructure-core/pkg/argocd"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/config"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/endpoint"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/providers/cluster"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/providers/repository"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/registry"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/status"
)

// DeployOptions configures a Deploy call.
type DeployOptions struct {
	// DryRun previews changes without applying them.
	DryRun bool

	// PlanOut, when non-empty, saves the human-readable plan of a dry run to
	// this path. Deploy rejects it unless DryRun is true and the cluster
	// provider produces a plan (InfraSettings.ProducesPlan).
	PlanOut string

	// Timeout overrides the provider's default deploy timeout. Zero means
	// the provider chooses.
	Timeout time.Duration

	// RegenApps forces regeneration of ArgoCD application manifests even
	// when the GitOps repository is already bootstrapped.
	RegenApps bool
}

// DeployResult contains useful information from the deploy process that
// can be used by callers after Deploy completes.
type DeployResult struct {
	// ArgoCDInstalled is true when the Argo CD Helm install completed.
	// False when skipped (dry-run) or when installation failed.
	ArgoCDInstalled bool

	// KeycloakInstalled is true when foundational services (including
	// Keycloak) were installed successfully via Argo CD.
	KeycloakInstalled bool

	// LBEndpoint is the load balancer address for the deployed cluster, if
	// lookup succeeded. Nil when no domain is configured, during dry-run,
	// or when the endpoint was not ready in time.
	LBEndpoint *endpoint.LoadBalancerEndpoint
}

// Deploy creates or updates Nebari infrastructure and installs foundational
// software on top. It provisions the cluster described in cfg, installs the
// foundational software, and (optionally) sets up external-dns when a domain
// and DNS provider are configured.
func (c *Client) Deploy(ctx context.Context, cfg *config.NebariConfig, opts DeployOptions) (*DeployResult, error) {
	tracer := otel.Tracer("nebari-infrastructure-core")
	ctx, span := tracer.Start(ctx, "nic.Deploy")
	defer span.End()

	span.SetAttributes(attribute.Bool("dry_run", opts.DryRun))

	if opts.DryRun {
		status.Info(ctx, "Starting deployment (dry-run)")
	} else {
		status.Info(ctx, "Starting deployment")
	}

	reg := c.registry

	// Handle context cancellation (from signal interrupt)
	defer func() {
		if ctx.Err() == context.Canceled {
			status.Warning(ctx, "Deployment interrupted by user")
		}
	}()

	// Reject unfilled CHANGEME placeholders before provisioning anything, so a
	// deploy against an unedited starter config fails fast instead of creating
	// real infrastructure from nonsense values.
	if err := rejectPlaceholders(cfg); err != nil {
		span.RecordError(err)
		return nil, err
	}

	// Validate configuration with registered providers
	if err := cfg.Validate(validateOptions(ctx, reg)); err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("configuration validation failed: %w", err)
	}

	// Offline DNS provider validation (zone consistency), so a missing
	// domain/zone_name or a domain outside the zone fails before any
	// infrastructure is provisioned.
	if err := validateDNSProvider(ctx, cfg, reg); err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("configuration validation failed: %w", err)
	}

	// Offline repository provider validation, so a malformed repository config
	// (e.g. missing url or ambiguous auth) fails here instead of after the
	// cluster has been provisioned. Runs in dry-run too, unlike Provision.
	if err := validateRepositoryProvider(ctx, cfg, reg); err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("configuration validation failed: %w", err)
	}

	status.Send(ctx, status.NewUpdate(status.LevelInfo, "Configuration parsed successfully").
		WithResource("config").
		WithAction("validated").
		WithMetadata("provider", cfg.Cluster.ProviderName()).
		WithMetadata("project_name", cfg.ProjectName))

	// For user-supplied certificates sourced from files/env, validate the
	// material is readable and a valid keypair before provisioning anything.
	// This turns a local config error into a fast failure instead of a silently
	// broken gateway discovered after the cluster is up.
	if err := argocd.PreflightGatewayTLS(cfg); err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("gateway TLS certificate: %w", err)
	}

	if opts.Timeout > 0 {
		span.SetAttributes(attribute.String("timeout", opts.Timeout.String()))
		status.Send(ctx, status.NewUpdate(status.LevelInfo, "Using custom timeout").
			WithMetadata("timeout", opts.Timeout.String()))
	}

	// Get the appropriate provider
	clusterProvider, err := reg.ClusterProviders.Get(ctx, cfg.Cluster.ProviderName())
	if err != nil {
		span.RecordError(err)
		status.Send(ctx, status.NewUpdate(status.LevelError, "Failed to get provider").
			WithMetadata("provider", cfg.Cluster.ProviderName()).
			WithMetadata("error", err.Error()))
		return nil, fmt.Errorf("get cluster provider %q: %w", cfg.Cluster.ProviderName(), err)
	}

	status.Send(ctx, status.NewUpdate(status.LevelInfo, "Provider selected").
		WithMetadata("provider", clusterProvider.Name()))

	// Get provider infrastructure settings up front. InfraSettings is a pure
	// getter, so it is safe to compute before Deploy and lets us fail fast on
	// misconfiguration before provisioning anything.
	infraSettings := clusterProvider.InfraSettings(cfg.Cluster)

	// Reject Longhorn backups on a cluster whose storage layer is not Longhorn
	// (e.g. Azure, or AWS with longhorn disabled). Without Longhorn installed the
	// longhorn.io CRDs are absent and the backups ArgoCD app would never sync.
	if err := ensureBackupsHaveLonghorn(cfg, infraSettings); err != nil {
		span.RecordError(err)
		status.Send(ctx, status.NewUpdate(status.LevelError, "Backups configuration is invalid for this provider").
			WithMetadata("provider", cfg.Cluster.ProviderName()).
			WithMetadata("error", err.Error()))
		return nil, fmt.Errorf("validate backups configuration: %w", err)
	}

	// Reject the local repository provider on a cluster that cannot host it
	// before provisioning any infrastructure. The source-kind check after
	// repository provisioning below remains the backstop for providers whose
	// LocalSource cannot be predicted from the config alone.
	if err := ensureLocalRepositorySupported(cfg, infraSettings.SupportsLocalGitOps); err != nil {
		span.RecordError(err)
		status.Send(ctx, status.NewUpdate(status.LevelError, "Incompatible repository and cluster providers").
			WithMetadata("error", err.Error()))
		return nil, err
	}

	// Reject a dns block on a loopback host-port gateway before provisioning
	// any infrastructure, mirroring the validate path for library callers
	// that skip Validate.
	if err := ensureDNSSupported(cfg, infraSettings.GatewayHostAddress); err != nil {
		span.RecordError(err)
		status.Send(ctx, status.NewUpdate(status.LevelError, "Incompatible dns and cluster providers").
			WithMetadata("error", err.Error()))
		return nil, err
	}

	// Get what external-dns needs before provisioning any infrastructure, so a
	// DNS credential that is not set fails here and not after the cluster
	// exists. Skipped in dry-run, which needs no credentials.
	var dnsValues *argocd.DNSValues
	if !opts.DryRun {
		dnsValues, err = c.externalDNSValues(ctx, cfg)
		if err != nil {
			span.RecordError(err)
			status.Send(ctx, status.NewUpdate(status.LevelError, "DNS settings for external-dns are not usable").
				WithMetadata("error", err.Error()))
			return nil, err
		}
	}

	// Reject a PlanOut the run could never honor before provisioning any
	// infrastructure: without DryRun it would be a real apply with no file,
	// and on a provider with no plan it would exit 0 and write nothing.
	if err := ensurePlanOutSupported(opts, infraSettings.ProducesPlan, cfg.Cluster.ProviderName()); err != nil {
		span.RecordError(err)
		status.Send(ctx, status.NewUpdate(status.LevelError, "PlanOut not supported for this deploy").
			WithMetadata("error", err.Error()))
		return nil, err
	}

	// Resolve the top-level trust bundle once, here at the orchestration layer.
	// The raw PEM feeds trust-manager via the GitOps repo (threaded into
	// bootstrapGitOps) and its base64 form feeds the cluster provider's OS trust
	// store. Resolving once avoids a second disk read and the TOCTOU window
	// between two reads.
	trustPEM, err := cfg.TrustBundle.ResolvePEM()
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("resolve trust_bundle: %w", err)
	}
	var caBundle string
	if trustPEM != "" {
		caBundle = base64.StdEncoding.EncodeToString([]byte(trustPEM))
	}

	// Deploy infrastructure
	if err := clusterProvider.Deploy(ctx, cfg.ProjectName, cfg.Domain, cfg.Cluster, cluster.DeployOptions{
		DryRun:       opts.DryRun,
		PlanOut:      opts.PlanOut,
		Timeout:      opts.Timeout,
		TrustBundle:  caBundle,
		BackupBucket: backupBucketSpec(cfg),
	}); err != nil {
		span.RecordError(err)
		status.Send(ctx, status.NewUpdate(status.LevelError, "Deployment failed").
			WithMetadata("provider", clusterProvider.Name()).
			WithMetadata("error", err.Error()))
		return nil, fmt.Errorf("deploy infrastructure: %w", err)
	}

	status.Send(ctx, status.NewUpdate(status.LevelSuccess, "Infrastructure deployment completed").
		WithMetadata("provider", clusterProvider.Name()))

	// Resolve the repository. Skipped in dry-run because provisioning has side
	// effects (e.g. creating a directory). NIC does not write to it: the source
	// only tells the Argo CD install below how to reach it.
	var repoSource repository.Source
	if !opts.DryRun {
		repoSource, err = c.resolveRepositorySource(ctx, cfg, reg)
		if err != nil {
			span.RecordError(err)
			status.Send(ctx, status.NewUpdate(status.LevelError, "GitOps repository resolution failed").
				WithMetadata("error", err.Error()))
			return nil, fmt.Errorf("resolve repository source: %w", err)
		}
		// A local repository requires a local cluster that can host it (e.g. a kind cluster).
		if _, isLocal := repoSource.(repository.LocalSource); isLocal && !infraSettings.SupportsLocalGitOps {
			err := fmt.Errorf("a local repository is not supported by cluster provider %q; use a remote repository provider", cfg.Cluster.ProviderName())
			span.RecordError(err)
			status.Send(ctx, status.NewUpdate(status.LevelError, "Incompatible repository and cluster providers").
				WithMetadata("error", err.Error()))
			return nil, err
		}
	}

	status.Send(ctx, status.NewUpdate(status.LevelSuccess, "Deployment completed successfully").
		WithMetadata("provider", clusterProvider.Name()))

	result := &DeployResult{}

	// Install Argo CD (skip in dry-run mode)
	if !opts.DryRun {
		status.Progress(ctx, "Installing Argo CD on cluster")

		// Install fills in the values that depend on this cluster (the
		// organisation's CA, a local repository's mount), so the same config is
		// handed to the add-ons afterwards.
		argoCDCfg := argocd.DefaultConfig()
		if err := argocd.Install(ctx, cfg, clusterProvider, repoSource, trustPEM, argoCDCfg); err != nil {
			// Log error but don't fail deployment
			status.Send(ctx, status.NewUpdate(status.LevelWarning, "Failed to install Argo CD").
				WithMetadata("error", err.Error()))
			status.Warning(ctx, "You can install Argo CD manually with: helm install argocd argo/argo-cd --namespace argocd --create-namespace")
		} else {
			status.Success(ctx, "Argo CD installed successfully")
			result.ArgoCDInstalled = true

			// From here Argo CD installs the add-ons and Nebari. NIC only tells
			// it about the cluster and creates the two Applications.
			status.Progress(ctx, "Creating the add-ons and Nebari Applications")
			if err := c.bootstrapArgoCD(ctx, cfg, clusterProvider, infraSettings, repoSource, trustPEM, argoCDCfg, dnsValues); err != nil {
				span.RecordError(err)
				status.Send(ctx, status.NewUpdate(status.LevelError, "Failed to create the add-ons and Nebari Applications").
					WithMetadata("error", err.Error()))
				return nil, fmt.Errorf("bootstrap Argo CD: %w", err)
			}
			status.Success(ctx, "Argo CD is installing the add-ons and Nebari")
			result.KeycloakInstalled = true
		}
	} else {
		status.Info(ctx, "Would install Argo CD and foundational services (dry-run mode)")
	}

	// Look up the LB endpoint, to report it. NIC creates no DNS records:
	// external-dns does, from the cluster. With a host-port gateway (local kind
	// clusters) there is no load balancer: the platform is published on the
	// provider's host address, so report that directly.
	if cfg.Domain != "" && !opts.DryRun {
		if addr := infraSettings.GatewayHostAddress; addr != "" {
			result.LBEndpoint = &endpoint.LoadBalancerEndpoint{IP: addr, Port: infraSettings.HTTPSPort}
		} else {
			result.LBEndpoint = c.lookupEndpoint(ctx, cfg, clusterProvider)
		}
	}

	return result, nil
}

// resolveRepositorySource provisions the GitOps repository via the configured repo
// provider. The repository block is mandatory (enforced by config validation), so
// cfg.Repository is non-nil here. Provision may have side effects (e.g. creating a
// local directory), so callers run it only outside dry-run.
// ensurePlanOutSupported rejects DeployOptions.PlanOut when the run cannot
// produce the file: PlanOut requires DryRun, and a cluster provider whose dry
// run produces no plan (InfraSettings.ProducesPlan false).
func ensurePlanOutSupported(opts DeployOptions, producesPlan bool, providerName string) error {
	if opts.PlanOut == "" {
		return nil
	}
	if !opts.DryRun {
		return errors.New("PlanOut requires DryRun")
	}
	if !producesPlan {
		return fmt.Errorf("cluster provider %q does not produce a plan on dry run; PlanOut is only supported for OpenTofu-backed providers", providerName)
	}
	return nil
}

func (c *Client) resolveRepositorySource(ctx context.Context, cfg *config.NebariConfig, reg *registry.Registry) (repository.Source, error) {
	provider, err := reg.RepositoryProviders.Get(ctx, cfg.Repository.ProviderName())
	if err != nil {
		return nil, fmt.Errorf("get repository provider %q: %w", cfg.Repository.ProviderName(), err)
	}
	src, err := provider.Provision(ctx, cfg.ProjectName, cfg.Repository)
	if err != nil {
		return nil, fmt.Errorf("provision repository %q: %w", cfg.Repository.ProviderName(), err)
	}
	return src, nil
}

// lookupEndpoint gets the load balancer endpoint from the cluster, for the
// deploy result and for manual DNS guidance. It returns nil if the lookup
// failed.
func (c *Client) lookupEndpoint(ctx context.Context, cfg *config.NebariConfig, clusterProvider cluster.Provider) *endpoint.LoadBalancerEndpoint {
	kubeconfigBytes, err := clusterProvider.GetKubeconfig(ctx, cfg.ProjectName, cfg.Cluster)
	if err != nil {
		status.Send(ctx, status.NewUpdate(status.LevelWarning, "Could not get kubeconfig for endpoint lookup").
			WithMetadata("error", err.Error()))
		return nil
	}

	restConfig, err := clientcmd.RESTConfigFromKubeConfig(kubeconfigBytes)
	if err != nil {
		status.Send(ctx, status.NewUpdate(status.LevelWarning, "Could not parse kubeconfig for endpoint lookup").
			WithMetadata("error", err.Error()))
		return nil
	}

	k8sClient, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		status.Send(ctx, status.NewUpdate(status.LevelWarning, "Could not create k8s client for endpoint lookup").
			WithMetadata("error", err.Error()))
		return nil
	}

	status.Progress(ctx, "Waiting for load balancer endpoint...")
	lbEndpoint, err := endpoint.GetLoadBalancerEndpoint(ctx, k8sClient)
	if err != nil {
		status.Send(ctx, status.NewUpdate(status.LevelWarning, "Could not retrieve load balancer endpoint").
			WithMetadata("error", err.Error()))
		return nil
	}

	return lbEndpoint
}

// backupBucketSpec derives the provider bucket-provisioning request from config.
// Returns nil unless the module has work to do: creating a cloud-native
// bucket/container (create_bucket/create_container set and no external endpoint)
// or provisioning a keyless Pod Identity association for an AWS S3 target.
func backupBucketSpec(cfg *config.NebariConfig) *cluster.BackupBucketSpec {
	if !cfg.Backups.LonghornEnabled() {
		return nil
	}
	provider := cfg.Cluster.ProviderName()
	lh := cfg.Backups.LonghornConfig()
	if s3 := lh.S3; s3 != nil {
		create := s3.CreateBucket && s3.Endpoint == ""
		podIdentity := s3.PodIdentityAuth(provider)
		if !create && !podIdentity {
			// External/pre-existing bucket with static keys: nothing for the module.
			return nil
		}
		return &cluster.BackupBucketSpec{
			Name:         s3.Bucket,
			Create:       create,
			PodIdentity:  podIdentity,
			ForceDestroy: !s3.RetainOnDestroyEnabled(),
		}
	}
	if az := lh.Azure; az != nil && az.CreateContainer && az.Endpoint == "" {
		return &cluster.BackupBucketSpec{
			Name:           az.Container,
			StorageAccount: az.StorageAccount,
			Create:         true,
			ForceDestroy:   !az.RetainOnDestroyEnabled(),
		}
	}
	return nil
}

// generateSecurePassword generates a cryptographically secure random password.
// It accepts an io.Reader to allow for deterministic testing with known bytes.
// Callers must propagate the error rather than substituting a weaker fallback:
// these strings end up as Keycloak admin / Redis credentials on the
// installed cluster.
func generateSecurePassword(r io.Reader) (string, error) {
	b := make([]byte, 32)
	if _, err := io.ReadFull(r, b); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}
	// Encode to base64 and take first 43 characters (removes padding)
	return base64.URLEncoding.EncodeToString(b)[:43], nil
}

// addonValues returns what the cluster provider knows about the cluster, for
// the nebari-addons chart. A provider with no add-ons only reports its name,
// which turns every add-on off.
func addonValues(ctx context.Context, cfg *config.NebariConfig, clusterProvider cluster.Provider) (any, error) {
	provider, ok := clusterProvider.(cluster.AddonValuesProvider)
	if !ok {
		return map[string]any{"provider": clusterProvider.Name()}, nil
	}
	return provider.AddonValues(ctx, cfg.ProjectName, cfg.Cluster)
}

// nebariRootValues returns the Helm values the nebari-root Application is
// created with: the settings of config.yaml that belong to Nebari and not to
// the cluster. They are only used when NIC creates the Application. After
// that they are the user's, so a later change to these settings in
// config.yaml does not reach an existing cluster.
func nebariRootValues(cfg *config.NebariConfig, trustPEM, redisPassword string) map[string]any {
	nebari := map[string]any{
		// TEMPORARY, see bootstrapArgoCD.
		"nebari-landing": map[string]any{
			"redis": map[string]any{
				"auth": map[string]any{"existingSecret": "", "password": redisPassword},
			},
		},
	}

	// The operator issues a certificate for each app it exposes, and has to use
	// the issuer that matches the certificate type. The operator is in the
	// nebari-controllers chart, so the type has to be set in two charts. The
	// charts should take it from one place.
	operatorIssuer := ""
	if cert := cfg.Certificate; cert != nil {
		switch cert.Type {
		case config.CertificateTypeLetsEncrypt:
			certificate := map[string]any{"type": config.CertificateTypeLetsEncrypt}
			if cert.ACME != nil {
				acme := map[string]any{"email": cert.ACME.Email}
				if cert.ACME.Server != "" {
					acme["server"] = cert.ACME.Server
				}
				certificate["acme"] = acme
			}
			nebari["certificate"] = certificate
			operatorIssuer = "letsencrypt-issuer"
		case config.CertificateTypeExisting:
			name, namespace := cert.GatewaySecretRef()
			nebari["certificate"] = map[string]any{
				"type":           config.CertificateTypeExisting,
				"existingSecret": map[string]any{"name": name, "namespace": namespace},
			}
			operatorIssuer = "selfsigned-issuer"
		}
	}

	if trustPEM != "" {
		nebari["trust"] = map[string]any{"extraCAs": trustPEM}
	}

	values := map[string]any{"nebari": nebari}
	if operatorIssuer != "" {
		values["nebari-controllers"] = map[string]any{
			"nebari-operator": map[string]any{
				"manager": map[string]any{
					"envOverrides": map[string]any{"TLS_CLUSTER_ISSUER_NAME": operatorIssuer},
				},
			},
		}
	}
	return values
}

// argoCDRepository returns the cluster's repository for Argo CD to read, or
// nil when there is none to wire in. Only a remote repository is wired in for
// now: a local one is a directory NIC no longer puts a first commit in, and
// Argo CD cannot sync from a repository without one.
func argoCDRepository(src repository.Source) *argocd.Repository {
	remote, ok := src.(repository.RemoteSource)
	if !ok {
		return nil
	}
	return &argocd.Repository{URL: remote.RepoURL(), Revision: remote.GetBranch(), Path: remote.RepoPath()}
}

// bootstrapArgoCD tells a freshly installed Argo CD what to install: the
// cluster's values go on the cluster Secret, the add-ons Application is
// applied, and the Nebari Application is created if the cluster has none.
func (c *Client) bootstrapArgoCD(ctx context.Context, cfg *config.NebariConfig, clusterProvider cluster.Provider, infraSettings cluster.InfraSettings, repoSource repository.Source, trustPEM string, argoCDCfg argocd.Config, dnsValues *argocd.DNSValues) error {
	tracer := otel.Tracer("nebari-infrastructure-core")
	ctx, span := tracer.Start(ctx, "nic.bootstrapArgoCD")
	defer span.End()

	kubeconfigBytes, err := clusterProvider.GetKubeconfig(ctx, cfg.ProjectName, cfg.Cluster)
	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("get kubeconfig: %w", err)
	}

	infra, err := addonValues(ctx, cfg, clusterProvider)
	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("get the add-ons' values from the cluster provider: %w", err)
	}

	// TEMPORARY: the landing page chart creates its Redis password with a hook,
	// which can deadlock the sync of the nebari chart under Argo CD. Until that
	// chart changes, give Redis a password here so the hook is not rendered.
	redisPassword, err := generateSecurePassword(rand.Reader)
	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("generate the Redis password: %w", err)
	}

	params := argocd.BootstrapParams{
		Namespace: argoCDCfg.Namespace,
		ArgoCD:    &argoCDCfg,
		DNS:       dnsValues,
		Cluster: argocd.ClusterValues{
			Domain:                  cfg.Domain,
			HTTPSPort:               infraSettings.HTTPSPort,
			GatewayHostPorts:        infraSettings.GatewayHostAddress != "",
			LoadBalancerAnnotations: gatewayServiceAnnotations(infraSettings.LoadBalancerAnnotations, dnsValues),
			StorageClass:            infraSettings.StorageClass,
			Repository:              argoCDRepository(repoSource),
		},
		AddonsInfra:  infra,
		NebariValues: nebariRootValues(cfg, trustPEM, redisPassword),
	}
	created, err := argocd.Bootstrap(ctx, kubeconfigBytes, params)
	if err != nil {
		span.RecordError(err)
		return err
	}
	span.SetAttributes(attribute.Bool("nebari_root_created", created))
	return nil
}

// externalDNSValues asks the DNS provider where external-dns works and for the
// credential it needs. It returns nil when the cluster has no DNS provider, and
// external-dns is then not installed.
//
// It makes no network call, so Deploy runs it before the cluster is
// provisioned: a credential that is not set fails the deploy at the start.
// Whether the credential works is only known once external-dns runs.
func (c *Client) externalDNSValues(ctx context.Context, cfg *config.NebariConfig) (*argocd.DNSValues, error) {
	tracer := otel.Tracer("nebari-infrastructure-core")
	ctx, span := tracer.Start(ctx, "nic.externalDNSValues")
	defer span.End()

	if cfg.DNS == nil {
		return nil, nil
	}
	name := cfg.DNS.ProviderName()
	span.SetAttributes(attribute.String("dns_provider", name))

	provider, err := c.registry.DNSProviders.Get(ctx, name)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("get dns provider %q: %w", name, err)
	}
	settings, err := provider.ExternalDNS(ctx, cfg.Domain, cfg.DNS.ProviderConfig())
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("dns provider %q: %w", name, err)
	}
	return &argocd.DNSValues{
		Provider:   settings.Provider,
		ZoneName:   settings.ZoneName,
		Domain:     cfg.Domain,
		SecretName: settings.SecretName,
		SecretData: settings.SecretData,
	}, nil
}

// externalDNSHostnameAnnotation tells external-dns which names to create for a
// Service. The add-ons chart runs external-dns with the service source, so it
// only acts on Services that carry it. Since external-dns v0.22.0 the prefix is
// external-dns.kubernetes.io/, and the older external-dns.alpha.kubernetes.io/
// is ignored unless legacy support is turned on.
const externalDNSHostnameAnnotation = "external-dns.kubernetes.io/hostname"

// gatewayServiceAnnotations returns the annotations for the gateway's Service:
// the cluster provider's, plus, when external-dns is set up, the names it should
// create. Those are the cluster's domain and a wildcard under it, so every
// app's hostname resolves as soon as the gateway has an address.
func gatewayServiceAnnotations(provider map[string]string, dnsValues *argocd.DNSValues) map[string]string {
	if dnsValues == nil || dnsValues.Domain == "" {
		return provider
	}
	out := make(map[string]string, len(provider)+1)
	for k, v := range provider {
		out[k] = v
	}
	out[externalDNSHostnameAnnotation] = fmt.Sprintf("%s,*.%s", dnsValues.Domain, dnsValues.Domain)
	return out
}
