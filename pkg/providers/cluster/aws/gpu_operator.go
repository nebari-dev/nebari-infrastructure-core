package aws

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"go.opentelemetry.io/otel"
	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/storage/driver"

	"github.com/nebari-dev/nebari-infrastructure-core/pkg/helm"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/status"
)

const (
	gpuOperatorNamespace   = "gpu-operator"
	gpuOperatorReleaseName = "gpu-operator"

	// eksNoSchedule is the NoSchedule taint effect as config (and EKS) spell
	// it; k8sNoSchedule is the Kubernetes spelling tolerations use.
	eksNoSchedule = "NO_SCHEDULE"
	k8sNoSchedule = "NoSchedule"
)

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
