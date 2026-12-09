package aws

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/hashicorp/terraform-exec/tfexec"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"

	"github.com/nebari-dev/nebari-infrastructure-core/pkg/config"
)

// addonValues is what the AWS provider knows about a cluster it created, for
// the nebari-addons chart. It holds facts only: settings from config.yaml that
// describe the infrastructure, and outputs of the infrastructure. Which chart
// an add-on uses and which values it gets is decided by the chart's templates
// (charts/nebari-addons/templates), which read these fields from .Values.infra.
type addonValues struct {
	Provider          string `json:"provider"`
	ClusterName       string `json:"clusterName"`
	Region            string `json:"region"`
	KubernetesVersion string `json:"kubernetesVersion,omitempty"`
	VPCID             string `json:"vpcId,omitempty"`

	LoadBalancerController bool `json:"loadBalancerController"`
	ClusterAutoscaler      bool `json:"clusterAutoscaler"`

	EBS addonEBS  `json:"ebs"`
	EFS *addonEFS `json:"efs,omitempty"`
	GPU *addonGPU `json:"gpu,omitempty"`
}

// addonEBS describes the EBS StorageClass.
type addonEBS struct {
	StorageClassName string `json:"storageClassName"`
	Type             string `json:"type"`
	IOPS             *int   `json:"iops,omitempty"`
	Throughput       *int   `json:"throughput,omitempty"`
	KMSKeyID         string `json:"kmsKeyId,omitempty"`
	// Default is false when another class NIC installs is the cluster's default.
	Default bool `json:"default"`
}

// addonEFS describes the EFS file system the EFS StorageClass points at.
type addonEFS struct {
	ID               string `json:"id"`
	StorageClassName string `json:"storageClassName"`
}

// addonGPU says the cluster has GPU node groups, and which taints they add to
// the one NIC puts on every GPU node group.
type addonGPU struct {
	Enabled     bool  `json:"enabled"`
	Tolerations []any `json:"tolerations,omitempty"`
}

// addonOutputs are the infrastructure outputs the add-ons need. Deploy records
// them after the apply, so AddonValues does not have to set OpenTofu up again.
type addonOutputs struct {
	vpcID string
	efsID string
}

// recordAddonOutputs reads the outputs the add-ons need and keeps them for
// AddonValues.
func (p *Provider) recordAddonOutputs(ctx context.Context, projectName string, awsCfg *Config, outputs map[string]tfexec.OutputMeta) error {
	tracer := otel.Tracer("nebari-infrastructure-core")
	_, span := tracer.Start(ctx, "aws.recordAddonOutputs")
	defer span.End()

	var out addonOutputs
	if awsCfg.LoadBalancerControllerEnabled() {
		vpcID, err := stringOutput(outputs, "vpc_id")
		if err != nil {
			span.RecordError(err)
			return err
		}
		out.vpcID = vpcID
	}
	if awsCfg.EFS != nil && awsCfg.EFS.Enabled {
		efsID, err := stringOutput(outputs, "efs_id")
		if err != nil {
			span.RecordError(err)
			return err
		}
		out.efsID = efsID
	}

	p.kubeconfigMu.Lock()
	p.addonOutputs[kubeconfigCacheKey{projectName: projectName, region: awsCfg.Region}] = out
	p.kubeconfigMu.Unlock()
	return nil
}

// stringOutput returns a non-empty string output of the infrastructure.
func stringOutput(outputs map[string]tfexec.OutputMeta, name string) (string, error) {
	output, ok := outputs[name]
	if !ok {
		return "", fmt.Errorf("%s not found in terraform outputs", name)
	}
	var value string
	if err := json.Unmarshal(output.Value, &value); err != nil {
		return "", fmt.Errorf("failed to unmarshal %s: %w", name, err)
	}
	if value == "" {
		return "", fmt.Errorf("%s is empty in terraform outputs", name)
	}
	return value, nil
}

// AddonValues returns what the provider knows about the cluster, for the
// nebari-addons chart. It must run after Deploy in the same process, because
// it uses the infrastructure outputs Deploy recorded.
func (p *Provider) AddonValues(ctx context.Context, projectName string, clusterConfig *config.ClusterConfig) (any, error) {
	tracer := otel.Tracer("nebari-infrastructure-core")
	ctx, span := tracer.Start(ctx, "aws.AddonValues")
	defer span.End()

	awsCfg, err := extractAWSConfig(ctx, clusterConfig)
	if err != nil {
		span.RecordError(err)
		return nil, err
	}

	p.kubeconfigMu.RLock()
	outputs, ok := p.addonOutputs[kubeconfigCacheKey{projectName: projectName, region: awsCfg.Region}]
	p.kubeconfigMu.RUnlock()
	if !ok {
		err := fmt.Errorf("the infrastructure outputs for %q are not available: AddonValues runs after Deploy", projectName)
		span.RecordError(err)
		return nil, err
	}

	values := buildAddonValues(projectName, awsCfg, outputs)
	span.SetAttributes(
		attribute.Bool("load_balancer_controller", values.LoadBalancerController),
		attribute.Bool("cluster_autoscaler", values.ClusterAutoscaler),
		attribute.Bool("efs", values.EFS != nil),
		attribute.Bool("gpu", values.GPU != nil),
	)
	return values, nil
}

// buildAddonValues puts the config and the infrastructure outputs together.
func buildAddonValues(projectName string, awsCfg *Config, outputs addonOutputs) addonValues {
	values := addonValues{
		Provider:               ProviderName,
		ClusterName:            projectName,
		Region:                 awsCfg.Region,
		KubernetesVersion:      awsCfg.KubernetesVersion,
		VPCID:                  outputs.vpcID,
		LoadBalancerController: awsCfg.LoadBalancerControllerEnabled(),
		ClusterAutoscaler:      awsCfg.ClusterAutoscalerEnabled(),
		EBS: addonEBS{
			StorageClassName: awsCfg.EBSStorageClassName(),
			Type:             awsCfg.EBSVolumeType(),
			// Longhorn claims the default class when it is installed as such.
			Default: !awsCfg.LonghornEnabled() || !awsCfg.Longhorn.IsDefaultClass(),
		},
	}
	if awsCfg.EBS != nil {
		values.EBS.IOPS = awsCfg.EBS.IOPS
		values.EBS.Throughput = awsCfg.EBS.Throughput
		values.EBS.KMSKeyID = awsCfg.EBS.KMSKeyARN
	}
	if outputs.efsID != "" {
		values.EFS = &addonEFS{ID: outputs.efsID, StorageClassName: awsCfg.EFSStorageClassName()}
	}
	if awsCfg.HasGPUNodeGroups() {
		values.GPU = &addonGPU{Enabled: true, Tolerations: gpuNodeGroupTolerations(awsCfg)}
	}
	return values
}
