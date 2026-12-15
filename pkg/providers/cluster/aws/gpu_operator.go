package aws

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/cli"
	"helm.sh/helm/v3/pkg/storage/driver"

	"github.com/nebari-dev/nebari-infrastructure-core/pkg/helm"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/status"
)

const (
	gpuOperatorRepoName  = "nvidia"
	gpuOperatorRepoURL   = "https://helm.ngc.nvidia.com/nvidia"
	gpuOperatorChartName = "nvidia/gpu-operator"
	// gpuOperatorChartVersion pins the upstream NVIDIA gpu-operator Helm chart.
	// The NGC registry lists this chart with a leading "v" (e.g. "v26.3.2"), so
	// the prefix is intentional and required for LocateChart to resolve it -
	// unlike the bare-semver aws-load-balancer-controller chart. Check the NGC
	// catalog (https://catalog.ngc.nvidia.com/orgs/nvidia/helm-charts/gpu-operator)
	// for the current version when bumping. A bump also means re-checking
	// chartOperandTolerations and chartNFDWorkerTolerations against the new
	// chart's values.yaml: they restate its default toleration lists.
	// renovate: datasource=helm depName=gpu-operator registryUrl=https://helm.ngc.nvidia.com/nvidia
	gpuOperatorChartVersion   = "v26.3.2"
	gpuOperatorNamespace      = "gpu-operator"
	gpuOperatorReleaseName    = "gpu-operator"
	gpuOperatorInstallTimeout = 10 * time.Minute

	// enabledKey is the gpu-operator chart's per-component on/off value key.
	enabledKey = "enabled"

	// eksNoSchedule is the NoSchedule taint effect as config (and EKS) spell
	// it; k8sNoSchedule is the Kubernetes spelling tolerations use.
	eksNoSchedule = "NO_SCHEDULE"
	k8sNoSchedule = "NoSchedule"
)

// gpuOperatorHelmValues builds the Helm values for the gpu-operator chart.
//
// These are the AWS defaults: the EKS-optimized AL2023 NVIDIA AMI already ships
// the NVIDIA driver and the container toolkit, so the operator only needs to
// layer on the device plugin (what advertises nvidia.com/gpu). MOFED is
// disabled so the device plugin doesn't claim all /dev/infiniband/uverbs*
// devices and conflict with the AWS EFA device plugin on EFA-enabled nodes.
//
// When a GPU node group carries taints beyond nvidia.com/gpu (a dedicated or
// per-team pool), the operands and the NFD worker are given tolerations for
// them; see gpuNodeGroupTolerations.
//
// When the operator grows to other providers these values will need to vary by
// provider; for now they are AWS-specific.
func gpuOperatorHelmValues(cfg *Config) map[string]any {
	values := map[string]any{
		"driver":  map[string]any{enabledKey: false},
		"toolkit": map[string]any{enabledKey: false},
		"devicePlugin": map[string]any{
			enabledKey: true,
			"env": []any{
				map[string]any{"name": "MOFED_ENABLED", "value": "false"},
			},
		},
	}

	extra := gpuNodeGroupTolerations(cfg)
	if len(extra) == 0 {
		// Leave the chart's own tolerations alone: they already cover the
		// nvidia.com/gpu taint NIC applies.
		return values
	}

	// Setting a tolerations list replaces the chart's default, so restate it.
	// The operands (device plugin, validator, GFD, DCGM exporter, ...) take
	// daemonsets.tolerations through the ClusterPolicy. The NFD worker is a
	// subchart DaemonSet with its own list, and it has to run on the node too:
	// the operator schedules operands only on nodes NFD has labelled as having
	// an NVIDIA PCI device.
	values["daemonsets"] = map[string]any{
		"tolerations": append(chartOperandTolerations(), extra...),
	}
	values["node-feature-discovery"] = map[string]any{
		"worker": map[string]any{
			"tolerations": append(chartNFDWorkerTolerations(), extra...),
		},
	}
	return values
}

// chartOperandTolerations is the gpu-operator chart's default
// daemonsets.tolerations (v26.3.2).
func chartOperandTolerations() []any {
	return []any{
		toleration(gpuTaintKey, "Exists", "", k8sNoSchedule),
	}
}

// chartNFDWorkerTolerations is the gpu-operator chart's default
// node-feature-discovery.worker.tolerations (v26.3.2).
func chartNFDWorkerTolerations() []any {
	return []any{
		toleration("node-role.kubernetes.io/control-plane", "Equal", "", k8sNoSchedule),
		toleration(gpuTaintKey, "Exists", "", k8sNoSchedule),
	}
}

// toleration builds one Helm tolerations entry. An Exists toleration carries
// no value.
func toleration(key, operator, value, effect string) map[string]any {
	t := map[string]any{"key": key, "operator": operator, "effect": effect}
	if operator != "Exists" {
		t["value"] = value
	}
	return t
}

// taintEffects maps the EKS taint effect spelling used in config to the
// Kubernetes one used in tolerations.
var taintEffects = map[string]string{
	eksNoSchedule:        k8sNoSchedule,
	"NO_EXECUTE":         "NoExecute",
	"PREFER_NO_SCHEDULE": "PreferNoSchedule",
}

// gpuNodeGroupTolerations returns a toleration for each taint on a GPU node
// group that the chart's defaults don't already tolerate, matching the taint's
// key, value and effect exactly. Without them the device plugin never runs on
// such a node, so it never advertises nvidia.com/gpu, and a GPU pod loops
// through autoscaler scale-ups. The nvidia.com/gpu NoSchedule taint NIC applies
// is covered by the defaults; an nvidia.com/gpu taint with another effect is
// not, so it is included. The result is sorted so the values are the same on
// every deploy.
//
// The match is exact (Equal) rather than Exists on the key, and never a
// tolerate-all: the NFD worker has no node selector, so it runs on every node
// its tolerations admit. Exact tolerations keep it to the GPU pools and to
// nodes carrying an identical taint (a team's CPU pool, say), where it only
// adds feature labels.
func gpuNodeGroupTolerations(cfg *Config) []any {
	if cfg == nil {
		return nil
	}
	seen := map[string]Taint{}
	for _, group := range cfg.NodeGroups {
		if !group.GPU {
			continue
		}
		for _, t := range group.Taints {
			if t.Key == gpuTaintKey && t.Effect == eksNoSchedule {
				continue
			}
			seen[t.Key+"="+t.Value+":"+t.Effect] = t
		}
	}

	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	tolerations := make([]any, 0, len(ids))
	for _, id := range ids {
		t := seen[id]
		tolerations = append(tolerations, toleration(t.Key, "Equal", t.Value, taintEffects[t.Effect]))
	}
	return tolerations
}

// loadGPUOperatorChart locates and loads the gpu-operator Helm chart.
func loadGPUOperatorChart(chartPathOptions action.ChartPathOptions) (*chart.Chart, error) {
	chartPath, err := chartPathOptions.LocateChart(gpuOperatorChartName, cli.New())
	if err != nil {
		return nil, fmt.Errorf("failed to locate GPU Operator chart: %w", err)
	}

	loadedChart, err := loader.Load(chartPath)
	if err != nil {
		return nil, fmt.Errorf("failed to load GPU Operator chart: %w", err)
	}

	return loadedChart, nil
}

// installGPUOperator installs or upgrades the NVIDIA GPU Operator via Helm.
// Safe to call on every deploy; it upgrades an existing release rather than
// failing. The operator needs no cloud IAM - it manages only in-cluster
// resources - so unlike the LBC and autoscaler there is no Pod Identity here.
func installGPUOperator(ctx context.Context, kubeconfigBytes []byte, cfg *Config) error {
	tracer := otel.Tracer("nebari-infrastructure-core")
	ctx, span := tracer.Start(ctx, "aws.installGPUOperator")
	defer span.End()

	span.SetAttributes(attribute.String("chart_version", gpuOperatorChartVersion))

	kubeconfigPath, cleanup, err := helm.WriteTempKubeconfig(kubeconfigBytes)
	if err != nil {
		span.RecordError(err)
		return err
	}
	defer cleanup()

	if err := helm.AddRepo(ctx, gpuOperatorRepoName, gpuOperatorRepoURL); err != nil {
		span.RecordError(err)
		return fmt.Errorf("failed to add nvidia Helm repository: %w", err)
	}

	actionConfig, err := helm.NewActionConfig(kubeconfigPath, gpuOperatorNamespace)
	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("failed to create Helm action config: %w", err)
	}

	histClient := action.NewHistory(actionConfig)
	histClient.Max = 1
	switch _, err := histClient.Run(gpuOperatorReleaseName); {
	case err == nil:
		status.Send(ctx, status.NewUpdate(status.LevelInfo, "GPU Operator already installed, upgrading").
			WithResource("gpu-operator").
			WithAction("upgrading"))
		return upgradeGPUOperator(ctx, actionConfig, cfg)
	case errors.Is(err, driver.ErrReleaseNotFound):
		// No existing release; fall through to fresh install.
	default:
		span.RecordError(err)
		return fmt.Errorf("failed to query Helm release history for %s: %w", gpuOperatorReleaseName, err)
	}

	status.Send(ctx, status.NewUpdate(status.LevelProgress, "Installing GPU Operator").
		WithResource("gpu-operator").
		WithAction("installing").
		WithMetadata("chart_version", gpuOperatorChartVersion))

	client := action.NewInstall(actionConfig)
	client.Namespace = gpuOperatorNamespace
	client.ReleaseName = gpuOperatorReleaseName
	client.CreateNamespace = true
	client.Wait = true
	client.Timeout = gpuOperatorInstallTimeout
	client.Version = gpuOperatorChartVersion

	loadedChart, err := loadGPUOperatorChart(client.ChartPathOptions)
	if err != nil {
		span.RecordError(err)
		return err
	}

	// RunWithContext, not Run: Install.Run builds its own context.Background()
	// and ignores ours, so a cancellation/timeout during the install window
	// wouldn't propagate to Helm.
	release, err := client.RunWithContext(ctx, loadedChart, gpuOperatorHelmValues(cfg))
	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("failed to install GPU Operator: %w", err)
	}

	span.SetAttributes(
		attribute.String("release_status", string(release.Info.Status)),
		attribute.Int("release_version", release.Version),
	)

	status.Send(ctx, status.NewUpdate(status.LevelSuccess, "GPU Operator installed").
		WithResource("gpu-operator").
		WithAction("installed").
		WithMetadata("chart_version", gpuOperatorChartVersion))

	return nil
}

// upgradeGPUOperator upgrades an existing gpu-operator release.
func upgradeGPUOperator(ctx context.Context, actionConfig *action.Configuration, cfg *Config) error {
	tracer := otel.Tracer("nebari-infrastructure-core")
	ctx, span := tracer.Start(ctx, "aws.upgradeGPUOperator")
	defer span.End()

	span.SetAttributes(attribute.String("chart_version", gpuOperatorChartVersion))

	client := action.NewUpgrade(actionConfig)
	client.Namespace = gpuOperatorNamespace
	client.Wait = true
	client.Timeout = gpuOperatorInstallTimeout
	client.Version = gpuOperatorChartVersion

	loadedChart, err := loadGPUOperatorChart(client.ChartPathOptions)
	if err != nil {
		span.RecordError(err)
		return err
	}

	// RunWithContext, not Run: Upgrade.Run ignores the caller's context (it
	// builds its own context.Background()).
	release, err := client.RunWithContext(ctx, gpuOperatorReleaseName, loadedChart, gpuOperatorHelmValues(cfg))
	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("failed to upgrade GPU Operator: %w", err)
	}

	span.SetAttributes(
		attribute.String("release_status", string(release.Info.Status)),
		attribute.Int("release_version", release.Version),
	)

	status.Send(ctx, status.NewUpdate(status.LevelSuccess, "GPU Operator upgraded").
		WithResource("gpu-operator").
		WithAction("upgraded").
		WithMetadata("chart_version", gpuOperatorChartVersion))

	return nil
}

// uninstallGPUOperator removes the gpu-operator Helm release if present. A
// missing release is not an error. Called during cluster destroy, before tofu
// tears the cluster down. (Uninstall.Run has no RunWithContext in this Helm
// version, so it stays on Run.)
func uninstallGPUOperator(ctx context.Context, kubeconfigBytes []byte) error {
	tracer := otel.Tracer("nebari-infrastructure-core")
	ctx, span := tracer.Start(ctx, "aws.uninstallGPUOperator")
	defer span.End()

	kubeconfigPath, cleanup, err := helm.WriteTempKubeconfig(kubeconfigBytes)
	if err != nil {
		span.RecordError(err)
		return err
	}
	defer cleanup()

	actionConfig, err := helm.NewActionConfig(kubeconfigPath, gpuOperatorNamespace)
	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("failed to create Helm action config: %w", err)
	}

	histClient := action.NewHistory(actionConfig)
	histClient.Max = 1
	switch _, err := histClient.Run(gpuOperatorReleaseName); {
	case errors.Is(err, driver.ErrReleaseNotFound):
		// Nothing installed; nothing to do.
		return nil
	case err != nil:
		span.RecordError(err)
		return fmt.Errorf("failed to query Helm release history for %s: %w", gpuOperatorReleaseName, err)
	}

	status.Send(ctx, status.NewUpdate(status.LevelProgress, "Uninstalling GPU Operator").
		WithResource("gpu-operator").
		WithAction("uninstalling"))

	// Wait=false on teardown: this only runs during Destroy, right before tofu
	// deletes the nodes, and the operator has no cloud resources to drain, so
	// blocking on graceful removal only adds latency and a failure surface.
	client := action.NewUninstall(actionConfig)
	client.Wait = false

	if _, err := client.Run(gpuOperatorReleaseName); err != nil {
		span.RecordError(err)
		return fmt.Errorf("failed to uninstall GPU Operator: %w", err)
	}

	status.Send(ctx, status.NewUpdate(status.LevelSuccess, "GPU Operator uninstalled").
		WithResource("gpu-operator").
		WithAction("uninstalled"))

	return nil
}
