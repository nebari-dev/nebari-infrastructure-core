package nic

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/nebari-dev/nebari-infrastructure-core/pkg/argocd"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/config"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/providers/cluster"
	repositorylocal "github.com/nebari-dev/nebari-infrastructure-core/pkg/providers/repository/local"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/status"
)

// DestroySummary describes the infrastructure a Destroy is about to tear
// down. It is passed to DestroyOptions.Confirm so callers can render a
// confirmation prompt without reaching into provider internals themselves.
type DestroySummary struct {
	// Provider is the cluster provider identifier (e.g., "aws", "gcp").
	Provider string

	// ProjectName is the Nebari project name from the config.
	ProjectName string

	// Details is the provider-specific key/value summary returned by
	// Provider.Summary (region, cluster name, node group sizes, etc.).
	Details map[string]string
}

// DestroyOptions configures a Destroy call.
type DestroyOptions struct {
	// DryRun previews deletions without applying them.
	DryRun bool

	// Force continues destruction even when the provider reports errors on
	// individual resources. Partial failures are logged as they happen, and
	// Destroy still returns a non-nil error at the end so callers can tell a
	// forced teardown that leaked resources apart from a clean one.
	Force bool

	// Timeout overrides the provider's default destroy timeout. Zero means
	// the provider chooses.
	Timeout time.Duration

	// Confirm, when non-nil, is invoked after the provider has been resolved
	// but before any destructive call. Returning a non-nil error aborts
	// Destroy with that error, allowing callers to implement interactive
	// confirmation prompts or policy checks. Skipped when DryRun is true.
	// Leave nil for programmatic callers that do not need a prompt.
	Confirm func(ctx context.Context, summary DestroySummary) error
}

// Destroy tears down the cluster described by cfg. The caller owns any
// confirmation prompt via opts.Confirm; Destroy assumes consent has already
// been granted by the time it is invoked.
//
// NIC does not delete DNS records. external-dns created them and removes them
// when the Gateways they point at are deleted, which Destroy does before the
// cluster is torn down. Provider errors abort the run unless Force is
// true, in which case they are logged, execution continues, and the error
// is still returned at the end so a partial teardown never looks clean.
func (c *Client) Destroy(ctx context.Context, cfg *config.NebariConfig, opts DestroyOptions) error {
	tracer := otel.Tracer("nebari-infrastructure-core")
	ctx, span := tracer.Start(ctx, "nic.Destroy")
	defer span.End()

	span.SetAttributes(
		attribute.Bool("dry_run", opts.DryRun),
		attribute.Bool("force", opts.Force),
	)
	if opts.Timeout > 0 {
		span.SetAttributes(attribute.String("timeout", opts.Timeout.String()))
	}

	if opts.DryRun {
		status.Info(ctx, "Starting destruction (dry-run)")
	} else {
		status.Info(ctx, "Starting destruction")
	}

	reg := c.registry

	if err := cfg.Validate(validateOptions(ctx, reg)); err != nil {
		span.RecordError(err)
		return fmt.Errorf("configuration validation failed: %w", err)
	}

	status.Send(ctx, status.NewUpdate(status.LevelInfo, "Configuration validated").
		WithResource("config").
		WithAction("validated").
		WithMetadata("provider", cfg.Cluster.ProviderName()).
		WithMetadata("project_name", cfg.ProjectName))

	clusterProvider, err := reg.ClusterProviders.Get(ctx, cfg.Cluster.ProviderName())
	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("get cluster provider: %w", err)
	}

	status.Send(ctx, status.NewUpdate(status.LevelInfo, "Provider selected").
		WithMetadata("provider", clusterProvider.Name()))

	if opts.Confirm != nil && !opts.DryRun {
		summary := DestroySummary{
			Provider:    cfg.Cluster.ProviderName(),
			ProjectName: cfg.ProjectName,
			Details:     clusterProvider.Summary(cfg.Cluster),
		}
		if err := opts.Confirm(ctx, summary); err != nil {
			span.RecordError(err)
			return err
		}
	}

	// Halt Argo CD reconciliation before anything is deleted. With the
	// application controller running, self-heal recreates deleted resources
	// mid-teardown. An unreachable cluster is skipped, since nothing is
	// running that could recreate resources. A reachable cluster that cannot
	// be suspended aborts the destroy unless Force is set. This runs first
	// because it is the most failure-prone fatal step: aborting here leaves
	// everything intact.
	if !opts.DryRun {
		kubeconfigBytes, kcErr := clusterProvider.GetKubeconfig(ctx, cfg.ProjectName, cfg.Cluster)
		if kcErr != nil {
			status.Send(ctx, status.NewUpdate(status.LevelWarning, fmt.Sprintf("Cluster unreachable; skipping Argo CD suspension: %v", kcErr)).
				WithResource("argocd").WithAction("suspending"))
		} else {
			if err := argocd.SuspendReconciliation(ctx, kubeconfigBytes); err != nil {
				span.RecordError(err)
				if !opts.Force {
					return fmt.Errorf("suspend Argo CD reconciliation: %w", err)
				}
				status.Send(ctx, status.NewUpdate(status.LevelWarning, fmt.Sprintf("Failed to suspend Argo CD reconciliation, continuing with --force; deleted resources may be recreated during teardown: %v", err)).
					WithResource("argocd").WithAction("suspending"))
			}

			// Delete the Gateways, so what was created for them goes away while
			// the cluster still runs: external-dns removes the DNS records and
			// the load balancer is released. NIC does not wait for either. A
			// failure is warned about and never fails the teardown. A record
			// left behind costs nothing, and each provider's own teardown
			// handles the load balancers it has to.
			if err := deleteGateways(ctx, kubeconfigBytes); err != nil {
				span.RecordError(err)
				status.Send(ctx, status.NewUpdate(status.LevelWarning, fmt.Sprintf("Failed to delete the Gateways, continuing; DNS records may be left behind: %v", err)).
					WithResource("gateway").WithAction("deleting"))
			}
		}
	}

	// Re-resolve the bundle so the destroy plan matches what was deployed. The
	// applied value already lives in TF state, so a source PEM that was deleted
	// or moved after deploy must not block teardown: downgrade a missing file to
	// an empty bundle and warn rather than fail.
	caBundle, err := cfg.TrustBundle.ResolveBase64()
	if errors.Is(err, fs.ErrNotExist) {
		status.Send(ctx, status.NewUpdate(status.LevelWarning,
			"trust_bundle PEM file is no longer present; continuing destroy with the value already in Terraform state").
			WithResource("trust_bundle"))
		caBundle, err = "", nil
	}
	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("resolve trust_bundle: %w", err)
	}

	var destroyErr error
	if err := clusterProvider.Destroy(ctx, cfg.ProjectName, cfg.Cluster, cluster.DestroyOptions{
		DryRun:       opts.DryRun,
		Force:        opts.Force,
		Timeout:      opts.Timeout,
		TrustBundle:  caBundle,
		BackupBucket: backupBucketSpec(cfg),
	}); err != nil {
		span.RecordError(err)
		if !opts.Force {
			return fmt.Errorf("provider destroy: %w", err)
		}
		destroyErr = err
		status.Send(ctx, status.NewUpdate(status.LevelWarning, "Continuing despite errors due to Force=true").
			WithMetadata("error", err.Error()))
	}

	if destroyErr == nil {
		status.Send(ctx, status.NewUpdate(status.LevelSuccess, "Destruction completed successfully").
			WithMetadata("provider", clusterProvider.Name()))
	} else {
		status.Send(ctx, status.NewUpdate(status.LevelWarning, "Destruction finished with errors; some resources may not have been deleted").
			WithMetadata("provider", clusterProvider.Name()))
	}

	if !opts.DryRun {
		reportRetainedGitOpsDir(ctx, cfg)
	}

	if destroyErr != nil {
		return fmt.Errorf("provider destroy (continued with Force): %w", destroyErr)
	}
	return nil
}

// reportRetainedGitOpsDir logs a reminder that the local GitOps directory is
// left in place after a destroy so the user knows it exists and where to find
// it. Cluster teardown does not remove this directory: it may hold local
// commits or edits the user still wants, and it is cheap to delete manually.
// Only the local repository provider retains a host directory; remote git
// repositories have nothing to report. Nothing is logged when the directory no
// longer exists on disk.
func reportRetainedGitOpsDir(ctx context.Context, cfg *config.NebariConfig) {
	tracer := otel.Tracer("nebari-infrastructure-core")
	ctx, span := tracer.Start(ctx, "nic.reportRetainedGitOpsDir")
	defer span.End()

	if cfg.Repository == nil || cfg.Repository.ProviderName() != repositorylocal.ProviderName {
		return
	}

	localPath, err := repositorylocal.ResolveDir(ctx, cfg.ProjectName, cfg.Repository)
	if err != nil {
		span.RecordError(err)
		return
	}

	if _, err := os.Stat(localPath); err != nil {
		if !os.IsNotExist(err) {
			// Some other problem (e.g. a permission error on an ancestor
			// directory) means we can't tell whether the directory is
			// actually gone, so record it instead of silently assuming so.
			span.RecordError(err)
		}
		return
	}

	status.Send(ctx, status.NewUpdate(status.LevelInfo,
		fmt.Sprintf("The local GitOps directory was left in place and can be removed manually: %s", localPath)).
		WithResource("gitops").
		WithMetadata("path", localPath))
}

// gatewayResource is the Gateway API's Gateway.
var gatewayResource = schema.GroupVersionResource{
	Group:    "gateway.networking.k8s.io",
	Version:  "v1",
	Resource: "gateways",
}

// deleteGateways deletes every Gateway in the cluster.
func deleteGateways(ctx context.Context, kubeconfig []byte) error {
	restConfig, err := clientcmd.RESTConfigFromKubeConfig(kubeconfig)
	if err != nil {
		return fmt.Errorf("parse kubeconfig: %w", err)
	}
	client, err := dynamic.NewForConfig(restConfig)
	if err != nil {
		return fmt.Errorf("build kubernetes client: %w", err)
	}
	return deleteAllGateways(ctx, client)
}

// deleteAllGateways runs the deletion against a pre-built client. A cluster
// without the Gateway API has nothing to delete.
func deleteAllGateways(ctx context.Context, client dynamic.Interface) error {
	tracer := otel.Tracer("nebari-infrastructure-core")
	ctx, span := tracer.Start(ctx, "nic.deleteAllGateways")
	defer span.End()

	gateways, err := client.Resource(gatewayResource).List(ctx, metav1.ListOptions{})
	if apierrors.IsNotFound(err) {
		span.SetAttributes(attribute.Int("gateways_deleted", 0))
		return nil
	}
	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("list Gateways: %w", err)
	}

	var errs []error
	deleted := 0
	for _, gateway := range gateways.Items {
		namespace, name := gateway.GetNamespace(), gateway.GetName()
		err := client.Resource(gatewayResource).Namespace(namespace).Delete(ctx, name, metav1.DeleteOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("delete Gateway %s/%s: %w", namespace, name, err))
			continue
		}
		deleted++
		status.Send(ctx, status.NewUpdate(status.LevelInfo, fmt.Sprintf("Deleted Gateway %s/%s", namespace, name)).
			WithResource("gateway").WithAction("deleting"))
	}
	span.SetAttributes(attribute.Int("gateways_deleted", deleted))
	if err := errors.Join(errs...); err != nil {
		span.RecordError(err)
		return err
	}
	return nil
}
