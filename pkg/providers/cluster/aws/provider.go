package aws

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/hashicorp/terraform-exec/tfexec"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"k8s.io/client-go/kubernetes"

	"github.com/nebari-dev/nebari-infrastructure-core/pkg/config"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/providers/cluster"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/status"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/storage/longhorn"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/tofu"
)

const (
	// ProviderName is the identifier for the AWS provider.
	ProviderName = "aws"

	// ReconcileTimeout is the maximum time allowed for a complete reconciliation operation
	// This includes VPC, IAM, EKS cluster, and node group operations
	ReconcileTimeout = 30 * time.Minute
	AWS              = "aws"

	// attrKeyRegion is the attribute / Helm value key for AWS region.
	attrKeyRegion = "region"
)

// Provider implements the AWS provider. Not safe to copy once constructed
// (embeds a mutex). Always pass *Provider.
type Provider struct {
	kubeconfigMu    sync.RWMutex
	kubeconfigCache map[kubeconfigCacheKey][]byte
}

// kubeconfigCacheKey identifies a cached kubeconfig within a single process.
// (projectName, region) is sufficient since one Provider instance can be
// reused across clusters in different regions or with different project names.
type kubeconfigCacheKey struct {
	projectName string
	region      string
}

// NewProvider creates a new AWS provider
func NewProvider() *Provider {
	return &Provider{
		kubeconfigCache: make(map[kubeconfigCacheKey][]byte),
	}
}

// Name returns the provider name
func (p *Provider) Name() string {
	return ProviderName
}

// contains checks if a string slice contains a string
func contains(slice []string, str string) bool {
	for _, s := range slice {
		if s == str {
			return true
		}
	}
	return false
}

// validateTaints checks that every node group taint has a key and a valid EKS
// effect. EKS managed node group taint effects use the API enum spelling
// (NO_SCHEDULE/NO_EXECUTE/PREFER_NO_SCHEDULE), which is what the
// terraform-aws-eks-cluster module expects and what config taints carry; EKS
// maps these to the Kubernetes taint effects.
func validateTaints(nodeGroupName string, taints []Taint) error {
	validEffects := []string{eksNoSchedule, "NO_EXECUTE", "PREFER_NO_SCHEDULE"}
	for i, taint := range taints {
		if taint.Key == "" {
			return fmt.Errorf("node group %s: taint %d is missing key", nodeGroupName, i)
		}
		if !contains(validEffects, taint.Effect) {
			return fmt.Errorf("node group %s: taint %d has invalid effect %s (must be one of: %v)", nodeGroupName, i, taint.Effect, validEffects)
		}
	}
	return nil
}

// validateNodeGroupAvailabilityZones checks that a node group's AZs are among
// the cluster's availability_zones when NIC creates the VPC and they are set.
// Otherwise NIC can't see the AZs: the module picks them when they are unset,
// and existing subnets carry their own. The module checks those at plan.
func validateNodeGroupAvailabilityZones(nodeGroupName string, nodeGroup NodeGroup, cfg *Config) error {
	if len(nodeGroup.AvailabilityZones) == 0 || !cfg.createsVPC() || len(cfg.AvailabilityZones) == 0 {
		return nil
	}
	for _, az := range nodeGroup.AvailabilityZones {
		if !contains(cfg.AvailabilityZones, az) {
			return fmt.Errorf("node group %s: availability zone %s is not one of the cluster's availability_zones %v", nodeGroupName, az, cfg.AvailabilityZones)
		}
	}
	return nil
}

// validateExistingControlPlaneSubnets rejects control plane subnets unless both
// existing_vpc_id and existing_private_subnet_ids are set, since the module only
// uses them with an existing VPC.
func validateExistingControlPlaneSubnets(cfg *Config) error {
	if len(cfg.ExistingControlPlaneSubnetIDs) > 0 && (cfg.ExistingVPCID == "" || len(cfg.ExistingPrivateSubnetIDs) == 0) {
		return fmt.Errorf("existing_control_plane_subnet_ids is only used with an existing VPC: also set existing_vpc_id and existing_private_subnet_ids")
	}
	return nil
}

// containsSubstring checks if any string in the slice contains the substring
func containsSubstring(slice []string, substr string) bool {
	for _, s := range slice {
		if len(s) >= len(substr) {
			for i := 0; i <= len(s)-len(substr); i++ {
				if s[i:i+len(substr)] == substr {
					return true
				}
			}
		}
	}
	return false
}

// invalidateKubeconfigCache removes any cached kubeconfig for the given
// project/region. Called on Destroy so a follow-up Deploy in the same process
// doesn't return stale data for a cluster that has been torn down and recreated.
func (p *Provider) invalidateKubeconfigCache(projectName, region string) {
	p.kubeconfigMu.Lock()
	delete(p.kubeconfigCache, kubeconfigCacheKey{projectName: projectName, region: region})
	p.kubeconfigMu.Unlock()
}

// extractAWSConfig converts the any provider config to AWS Config type
func extractAWSConfig(ctx context.Context, clusterConfig *config.ClusterConfig) (*Config, error) {
	tracer := otel.Tracer("nebari-infrastructure-core")
	ctx, span := tracer.Start(ctx, "aws.extractAWSConfig")
	defer span.End()

	rawCfg := clusterConfig.ProviderConfig()
	if rawCfg == nil {
		err := fmt.Errorf("AWS configuration is required")
		span.RecordError(err)
		return nil, err
	}

	var awsCfg Config
	if err := config.UnmarshalProviderConfig(ctx, rawCfg, &awsCfg); err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("failed to unmarshal AWS config: %w", err)
	}

	return &awsCfg, nil
}

// Validate validates the AWS configuration with pre-flight checks
func (p *Provider) Validate(ctx context.Context, projectName string, clusterConfig *config.ClusterConfig) error {
	tracer := otel.Tracer("nebari-infrastructure-core")
	ctx, span := tracer.Start(ctx, "aws.Validate")
	defer span.End()

	span.SetAttributes(
		attribute.String("provider", ProviderName),
		attribute.String("project_name", projectName),
	)

	// Extract and validate AWS configuration
	awsCfg, err := extractAWSConfig(ctx, clusterConfig)
	if err != nil {
		span.RecordError(err)
		return err
	}

	// Validate required fields
	if awsCfg.Region == "" {
		err := fmt.Errorf("AWS region is required")
		span.RecordError(err)
		return err
	}

	// Validate Kubernetes version format
	if awsCfg.KubernetesVersion != "" {
		// Basic validation - should be like "1.34", "1.29", etc.
		if len(awsCfg.KubernetesVersion) < 3 {
			err := fmt.Errorf("invalid Kubernetes version format: %s", awsCfg.KubernetesVersion)
			span.RecordError(err)
			return err
		}
	}

	// Validate VPC CIDR block if specified
	if awsCfg.VPCCIDRBlock != "" {
		// Basic CIDR validation
		if !containsSubstring([]string{awsCfg.VPCCIDRBlock}, "/") {
			err := fmt.Errorf("invalid VPC CIDR block format: %s (must include /prefix)", awsCfg.VPCCIDRBlock)
			span.RecordError(err)
			return err
		}
	}

	if err := validateExistingControlPlaneSubnets(awsCfg); err != nil {
		span.RecordError(err)
		return err
	}

	if err := validateKMSKeyARNs(awsCfg.EBSKMSKeyARNs); err != nil {
		span.RecordError(err)
		return err
	}

	if err := validateEBSConfig(awsCfg); err != nil {
		span.RecordError(err)
		return err
	}

	// Validate load_balancer_scheme if specified
	if awsCfg.LoadBalancerScheme != "" && !contains(validLoadBalancerSchemes, awsCfg.LoadBalancerScheme) {
		err := fmt.Errorf("invalid load_balancer_scheme %q (must be one of: %v)",
			awsCfg.LoadBalancerScheme, validLoadBalancerSchemes)
		span.RecordError(err)
		return err
	}

	// Validate node groups
	if len(awsCfg.NodeGroups) == 0 {
		err := fmt.Errorf("at least one node group is required")
		span.RecordError(err)
		return err
	}

	for nodeGroupName, nodeGroup := range awsCfg.NodeGroups {
		// Validate instance type is specified
		if nodeGroup.Instance == "" {
			err := fmt.Errorf("node group %s: instance type is required", nodeGroupName)
			span.RecordError(err)
			return err
		}

		// Validate scaling configuration
		if nodeGroup.MinNodes < 0 {
			err := fmt.Errorf("node group %s: min_nodes cannot be negative", nodeGroupName)
			span.RecordError(err)
			return err
		}

		if nodeGroup.MaxNodes < 0 {
			err := fmt.Errorf("node group %s: max_nodes cannot be negative", nodeGroupName)
			span.RecordError(err)
			return err
		}

		if nodeGroup.MinNodes > 0 && nodeGroup.MaxNodes > 0 && nodeGroup.MinNodes > nodeGroup.MaxNodes {
			err := fmt.Errorf("node group %s: min_nodes (%d) cannot be greater than max_nodes (%d)", nodeGroupName, nodeGroup.MinNodes, nodeGroup.MaxNodes)
			span.RecordError(err)
			return err
		}

		// Validate taints
		if err := validateTaints(nodeGroupName, nodeGroup.Taints); err != nil {
			span.RecordError(err)
			return err
		}

		if err := validateNodeGroupAvailabilityZones(nodeGroupName, nodeGroup, awsCfg); err != nil {
			span.RecordError(err)
			return err
		}
	}

	// Validate AWS credentials
	sdkCfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(awsCfg.Region))
	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("failed to load AWS config: %w", err)
	}
	if _, err := sdkCfg.Credentials.Retrieve(ctx); err != nil {
		span.RecordError(err)
		return fmt.Errorf("failed to retrieve AWS credentials: %w", err)
	}

	span.SetAttributes(
		attribute.Bool("validation_passed", true),
		attribute.String("aws.region", awsCfg.Region),
	)

	return nil
}

// Deploy deploys AWS infrastructure using stateless reconciliation
func (p *Provider) Deploy(ctx context.Context, projectName, _ string, clusterConfig *config.ClusterConfig, opts cluster.DeployOptions) error {
	tracer := otel.Tracer("nebari-infrastructure-core")
	ctx, span := tracer.Start(ctx, "aws.Deploy")
	defer span.End()

	span.SetAttributes(
		attribute.String("provider", ProviderName),
		attribute.String("project_name", projectName),
		attribute.Bool("dry_run", opts.DryRun),
	)

	// Fail fast on a bad NIC_TOFU_PATH before any cloud resources (like the
	// state bucket) are created; the check is purely local.
	if err := tofu.ValidateOverride(ctx); err != nil {
		span.RecordError(err)
		return err
	}

	// Extract AWS configuration
	awsCfg, err := extractAWSConfig(ctx, clusterConfig)
	if err != nil {
		span.RecordError(err)
		return err
	}

	// The ebs block is only read after the cluster is up, so check it before
	// anything is created. This duplicates the check in Validate because
	// Validate never runs on deploy; drop it once that is fixed in
	// https://github.com/nebari-dev/nebari-infrastructure-core/issues/520.
	if err := validateEBSConfig(awsCfg); err != nil {
		span.RecordError(err)
		return err
	}

	if err := validateExistingControlPlaneSubnets(awsCfg); err != nil {
		span.RecordError(err)
		return err
	}

	// Sent from Deploy, not Validate, because Validate never runs on deploy
	// (https://github.com/nebari-dev/nebari-infrastructure-core/issues/520).
	sendNetworkPolicyWarnings(ctx, awsCfg)

	region := awsCfg.Region
	span.SetAttributes(attribute.String("aws.region", region))

	// Longhorn is opt-in. Before anything changes, refuse to deploy a cluster
	// that runs Longhorn without the config enabling it, so it isn't silently
	// left unmanaged.
	if !awsCfg.LonghornEnabled() {
		eksClient, err := newEKSClient(ctx, region)
		if err != nil {
			span.RecordError(err)
			return fmt.Errorf("failed to create EKS client: %w", err)
		}
		// Not GetKubeconfig: its cache would outlive an apply that replaces
		// the cluster, leaving the post-apply steps a stale endpoint and CA.
		kubeconfig := func(ctx context.Context) ([]byte, error) {
			return fetchEKSKubeconfig(ctx, eksClient, projectName, region)
		}
		if err := checkUnmanagedLonghorn(ctx, projectName, kubeconfig, longhorn.IsInstalled); err != nil {
			span.RecordError(err)
			return err
		}
	}

	// Get bucket name from config or generate one
	bucketName := awsCfg.StateBucket
	if bucketName == "" {
		stsClient, err := newSTSClient(ctx, region)
		if err != nil {
			span.RecordError(err)
			return fmt.Errorf("failed to create STS client: %w", err)
		}
		bucketName, err = getStateBucketName(ctx, stsClient, region, projectName)
		if err != nil {
			span.RecordError(err)
			return fmt.Errorf("failed to get state bucket name: %w", err)
		}
	}

	// Check if state bucket exists
	s3Client, err := newS3Client(ctx, awsCfg.Region)
	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("failed to create S3 client: %w", err)
	}
	bucketExists, err := stateBucketExists(ctx, s3Client, bucketName)
	if err != nil {
		span.RecordError(err)
		return err
	}

	// Only create the state bucket for non-dry-run operations
	if !opts.DryRun {
		if err := ensureStateBucket(ctx, s3Client, awsCfg.Region, bucketName); err != nil {
			span.RecordError(err)
			return fmt.Errorf("failed to ensure state bucket: %w", err)
		}
	}

	// Grant the EBS CSI driver the account's default EBS key when it is
	// customer managed, or volume creation fails with a KMS error (#699).
	ec2KeyClient, kmsClient, err := newEBSDefaultKeyClients(ctx, region)
	if err != nil {
		span.RecordError(err)
		return err
	}
	defaultEBSKMSKey, detectErr := defaultEBSKMSKeyARN(ctx, ec2KeyClient, kmsClient)
	reportDefaultEBSKMSKey(ctx, defaultEBSKMSKey)

	tfVars := awsCfg.toTFVars(projectName, opts.TrustBundle, opts.BackupBucket, defaultEBSKMSKey)
	tf, err := tofu.Setup(ctx, tofuTemplates, tfVars)
	if err != nil {
		span.RecordError(err)
		return err
	}
	defer func() {
		err := tf.Cleanup()
		if err != nil {
			span.RecordError(err)
		}
	}()

	if opts.DryRun && !bucketExists {
		// First-time dry run: override the S3 backend with a local backend since
		// the state bucket doesn't exist yet and a dry run should not create cloud resources.
		if err := tf.WriteBackendOverride(); err != nil {
			span.RecordError(err)
			return err
		}
		err = tf.Init(ctx)
	} else {
		err = tf.Init(ctx,
			tfexec.BackendConfig(fmt.Sprintf("bucket=%s", bucketName)),
			tfexec.BackendConfig(fmt.Sprintf("key=%s", stateKey(projectName))),
			tfexec.BackendConfig(fmt.Sprintf("region=%s", awsCfg.Region)),
		)
	}
	if err != nil {
		span.RecordError(err)
		return err
	}

	// A failed detection must not revoke the key an earlier deploy granted:
	// keep it by overriding the generated tfvars.
	var planOpts []tfexec.PlanOption
	var applyOpts []tfexec.ApplyOption
	if detectErr != nil {
		outputs, err := tf.Output(ctx)
		if err != nil {
			span.RecordError(err)
			return fmt.Errorf("could not detect the default EBS KMS key (%v) or read the key the previous deploy granted: %w", detectErr, err)
		}
		assignments, err := carryForwardEBSKMSKeyVars(ctx, outputs, awsCfg.ebsCSIKMSKeyARNs(), detectErr)
		if err != nil {
			span.RecordError(err)
			return err
		}
		for _, a := range assignments {
			planOpts = append(planOpts, tfexec.Var(a))
			applyOpts = append(applyOpts, tfexec.Var(a))
		}
	}

	if opts.DryRun {
		_, err = tf.PlanToFile(ctx, opts.PlanOut, planOpts...)
		if err != nil {
			span.RecordError(err)
			return err
		}
		return nil
	}

	err = tf.Apply(ctx, applyOpts...)
	if err != nil {
		span.RecordError(err)
		return err
	}

	// Install Longhorn storage if enabled
	if awsCfg.LonghornEnabled() {
		kubeconfigBytes, err := p.GetKubeconfig(ctx, projectName, clusterConfig)
		if err != nil {
			span.RecordError(err)
			return fmt.Errorf("failed to get kubeconfig for Longhorn install: %w", err)
		}

		// Tell Longhorn whether the Cluster Autoscaler is present so it can mark
		// instance-manager pods safe-to-evict on empty nodes - otherwise those
		// pods pin otherwise-idle nodes and block scale-down. WithCluster-
		// AutoscalerEnabled returns a copy, so the caller-owned awsCfg.Longhorn
		// is never mutated.
		longhornCfg := awsCfg.Longhorn.WithClusterAutoscalerEnabled(awsCfg.ClusterAutoscalerEnabled())

		if err := longhorn.Install(ctx, kubeconfigBytes, longhornCfg); err != nil {
			span.RecordError(err)
			return fmt.Errorf("failed to install Longhorn: %w", err)
		}

		// Keyless backup target: repair longhorn-manager pods that predate the
		// Pod Identity association (#500). Gated on the spec rather than an EKS
		// API lookup: opts.BackupBucket.PodIdentity drove the association's
		// count in the tf.Apply above, so a successful apply proves the
		// association exists.
		if opts.BackupBucket != nil && opts.BackupBucket.PodIdentity {
			client, err := newK8sClient(kubeconfigBytes)
			if err != nil {
				span.RecordError(err)
				return fmt.Errorf("failed to create Kubernetes client for Longhorn backup repair: %w", err)
			}
			if err := repairLonghornBackupPodIdentity(ctx, client); err != nil {
				span.RecordError(err)
				return err
			}
		}
	}

	// Create the EBS StorageClass (gp3 unless the ebs block says otherwise)
	// on every cluster. It becomes the cluster default only when nothing else
	// is, so it runs after Longhorn (which claims the default when enabled)
	// and never overrides a default the admin chose.
	{
		kubeconfigBytes, err := p.GetKubeconfig(ctx, projectName, clusterConfig)
		if err != nil {
			span.RecordError(err)
			return fmt.Errorf("failed to get kubeconfig for EBS StorageClass: %w", err)
		}

		if err := ensureEBSStorageClass(ctx, kubeconfigBytes, awsCfg); err != nil {
			span.RecordError(err)
			return fmt.Errorf("failed to ensure EBS StorageClass: %w", err)
		}
	}

	// Install AWS Load Balancer Controller if enabled.
	// Must run before any workload that relies on Service type=LoadBalancer.
	if awsCfg.LoadBalancerControllerEnabled() {
		kubeconfigBytes, err := p.GetKubeconfig(ctx, projectName, clusterConfig)
		if err != nil {
			span.RecordError(err)
			return fmt.Errorf("failed to get kubeconfig for AWS Load Balancer Controller install: %w", err)
		}

		outputs, err := tf.Output(ctx)
		if err != nil {
			span.RecordError(err)
			return fmt.Errorf("failed to get terraform outputs for AWS Load Balancer Controller: %w", err)
		}

		vpcIDOutput, ok := outputs["vpc_id"]
		if !ok {
			err := fmt.Errorf("vpc_id not found in terraform outputs")
			span.RecordError(err)
			return err
		}

		var vpcID string
		if err := json.Unmarshal(vpcIDOutput.Value, &vpcID); err != nil {
			span.RecordError(err)
			return fmt.Errorf("failed to unmarshal vpc_id: %w", err)
		}

		if err := installAWSLoadBalancerController(ctx, kubeconfigBytes, awsCfg, projectName, vpcID); err != nil {
			span.RecordError(err)
			return fmt.Errorf("failed to install AWS Load Balancer Controller: %w", err)
		}
	}

	// Install Cluster Autoscaler if enabled. IAM is provided by the EKS Pod
	// Identity association created by the terraform-aws-eks-cluster module
	// (enable_cluster_autoscaler_pod_identity, default true).
	if awsCfg.ClusterAutoscalerEnabled() {
		kubeconfigBytes, err := p.GetKubeconfig(ctx, projectName, clusterConfig)
		if err != nil {
			span.RecordError(err)
			return fmt.Errorf("failed to get kubeconfig for Cluster Autoscaler install: %w", err)
		}

		if err := installClusterAutoscaler(ctx, kubeconfigBytes, awsCfg, projectName); err != nil {
			span.RecordError(err)
			return fmt.Errorf("failed to install Cluster Autoscaler: %w", err)
		}
	}

	// Install the NVIDIA GPU Operator when the cluster has GPU node groups, so
	// nvidia.com/gpu is advertised before the GitOps/ArgoCD stage. Gated on the
	// gpu: true config flag, matching the LBC and cluster-autoscaler; teardown
	// happens in Destroy. Decision recorded in ADR-0006 (#361).
	if awsCfg.HasGPUNodeGroups() {
		kubeconfigBytes, err := p.GetKubeconfig(ctx, projectName, clusterConfig)
		if err != nil {
			span.RecordError(err)
			return fmt.Errorf("failed to get kubeconfig for GPU Operator install: %w", err)
		}

		if err := installGPUOperator(ctx, kubeconfigBytes, awsCfg); err != nil {
			span.RecordError(err)
			return fmt.Errorf("failed to install GPU Operator: %w", err)
		}
	}

	// Create EFS StorageClass if EFS is enabled
	if awsCfg.EFS != nil && awsCfg.EFS.Enabled {
		kubeconfigBytes, err := p.GetKubeconfig(ctx, projectName, clusterConfig)
		if err != nil {
			span.RecordError(err)
			return fmt.Errorf("failed to get kubeconfig for EFS StorageClass: %w", err)
		}

		outputs, err := tf.Output(ctx)
		if err != nil {
			span.RecordError(err)
			return fmt.Errorf("failed to get terraform outputs for EFS: %w", err)
		}

		efsIDOutput, ok := outputs["efs_id"]
		if !ok {
			err := fmt.Errorf("efs_id not found in terraform outputs")
			span.RecordError(err)
			return err
		}

		var efsID string
		if err := json.Unmarshal(efsIDOutput.Value, &efsID); err != nil {
			span.RecordError(err)
			return fmt.Errorf("failed to unmarshal efs_id: %w", err)
		}

		if efsID == "" {
			err := fmt.Errorf("efs_id is empty in terraform outputs")
			span.RecordError(err)
			return err
		}

		if err := createEFSStorageClass(ctx, kubeconfigBytes, awsCfg, efsID); err != nil {
			span.RecordError(err)
			return fmt.Errorf("failed to create EFS StorageClass: %w", err)
		}
	}

	return nil
}

// Destroy tears down AWS infrastructure in reverse order. Step failures that
// opts.Force downgrades to warnings are collected and returned joined at the
// end, so a teardown that continued past failures still reports them.
func (p *Provider) Destroy(ctx context.Context, projectName string, clusterConfig *config.ClusterConfig, opts cluster.DestroyOptions) error {
	tracer := otel.Tracer("nebari-infrastructure-core")
	ctx, span := tracer.Start(ctx, "aws.Destroy")
	defer span.End()

	// Extract AWS configuration
	awsCfg, err := extractAWSConfig(ctx, clusterConfig)
	if err != nil {
		span.RecordError(err)
		return err
	}

	region := awsCfg.Region

	// Drop any cached kubeconfig for this cluster at the end on every
	// exit path (success, error, panic), so callers reusing the same
	// Provider after a destroy don't get a stale entry The call is
	// idempotent: a missing entry is a no-op.
	if !opts.DryRun {
		defer p.invalidateKubeconfigCache(projectName, region)
	}

	// Get bucket name from config or generate one
	bucketName := awsCfg.StateBucket
	if bucketName == "" {
		stsClient, err := newSTSClient(ctx, region)
		if err != nil {
			span.RecordError(err)
			return fmt.Errorf("failed to create STS client: %w", err)
		}
		bucketName, err = getStateBucketName(ctx, stsClient, region, projectName)
		if err != nil {
			span.RecordError(err)
			return fmt.Errorf("failed to get state bucket name: %w", err)
		}
	}

	span.SetAttributes(
		attribute.String("provider", ProviderName),
		attribute.String("cluster_name", projectName),
		attribute.String(attrKeyRegion, region),
		attribute.Bool("dry_run", opts.DryRun),
		attribute.Bool("force", opts.Force),
	)

	// Check if state bucket exists
	s3Client, err := newS3Client(ctx, region)
	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("failed to create S3 client: %w", err)
	}
	bucketExists, err := stateBucketExists(ctx, s3Client, bucketName)
	if err != nil {
		span.RecordError(err)
		return err
	}

	tfVars := awsCfg.toTFVars(projectName, opts.TrustBundle, nil, "")
	tf, err := tofu.Setup(ctx, tofuTemplates, tfVars)
	if err != nil {
		span.RecordError(err)
		return err
	}
	defer func() {
		err := tf.Cleanup()
		if err != nil {
			span.RecordError(err)
		}
	}()

	if opts.DryRun && !bucketExists {
		// First-time dry run: override the S3 backend with a local backend since
		// the state bucket doesn't exist yet and a dry run should not create cloud resources.
		if err := tf.WriteBackendOverride(); err != nil {
			span.RecordError(err)
			return err
		}
		err = tf.Init(ctx)
	} else {
		err = tf.Init(ctx,
			tfexec.BackendConfig(fmt.Sprintf("bucket=%s", bucketName)),
			tfexec.BackendConfig(fmt.Sprintf("key=%s", stateKey(projectName))),
			tfexec.BackendConfig(fmt.Sprintf("region=%s", region)),
		)
	}
	if err != nil {
		span.RecordError(err)
		return err
	}

	if opts.DryRun {
		_, err = tf.Plan(ctx, tfexec.Destroy(true))
		if err != nil {
			span.RecordError(err)
			return err
		}

		// Since this is a dry run, we return earlier to avoid destroying the state bucket
		return nil
	}

	// Errors that Force downgrades from fatal to warning, and post-destroy
	// cleanup failures that never stop the teardown, accumulate here and are
	// returned joined at the end of the destroy.
	var forcedErrs []error

	// Stage 1: Graceful Kubernetes-side cleanup. Best-effort; any failure
	// falls through to the Stage 2 SDK sweep below.
	status.Send(ctx, status.NewUpdate(status.LevelInfo, "Attempting graceful Kubernetes-side load balancer cleanup").
		WithResource("load-balancer").WithAction("cleanup"))
	kubeconfigBytes, kcErr := p.GetKubeconfig(ctx, projectName, clusterConfig)
	if kcErr != nil {
		status.Send(ctx, status.NewUpdate(status.LevelWarning, fmt.Sprintf("Kubernetes API unreachable; skipping graceful LB cleanup: %v", kcErr)).
			WithResource("load-balancer").WithAction("cleanup"))
	} else {
		if err := cleanupKubernetesResources(ctx, kubeconfigBytes, projectName, awsCfg.LoadBalancerControllerDestroyTimeout()); err != nil {
			status.Send(ctx, status.NewUpdate(status.LevelWarning, fmt.Sprintf("Graceful LB cleanup incomplete: %v", err)).
				WithResource("load-balancer").WithAction("cleanup"))
		}
	}

	status.Send(ctx, status.NewUpdate(status.LevelInfo, fmt.Sprintf("Cleaning up AWS load balancers for cluster: %s", projectName)).
		WithResource("load-balancer").
		WithAction("cleanup"))
	elbClient, err := newELBClient(ctx, region)
	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("failed to create ELB client: %w", err)
	}
	elbv2Client, err := newELBv2Client(ctx, region)
	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("failed to create ELBv2 client: %w", err)
	}
	ec2ClientForCleanup, err := newEC2Client(ctx, region)
	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("failed to create EC2 client: %w", err)
	}
	if err := cleanupAWSLoadBalancers(ctx, elbClient, elbv2Client, ec2ClientForCleanup, projectName); err != nil {
		span.RecordError(err)
		if !opts.Force {
			return fmt.Errorf("failed to clean up load balancers: %w", err)
		}
		forcedErrs = append(forcedErrs, fmt.Errorf("clean up load balancers: %w", err))
		status.Send(ctx, status.NewUpdate(status.LevelWarning, fmt.Sprintf("Failed to clean up load balancers, continuing with --force: %v", err)).
			WithResource("load-balancer").WithAction("cleanup"))
	}

	// Uninstall Longhorn before tofu destroy (ADR-0002 §"Destroy Flow").
	// Longhorn-backed PVs left in the cluster can block EKS node group
	// deletion via CSI finalizers. Not gated on the config: clusters that got
	// Longhorn from the old AWS default have no longhorn block but still run
	// it, and Uninstall returns early when there is no release.
	{
		kubeconfigBytes, kErr := p.GetKubeconfig(ctx, projectName, clusterConfig)
		forcedErr, err := uninstallLonghornBeforeDestroy(ctx, kubeconfigBytes, kErr, opts.Force, longhorn.Uninstall)
		if err != nil {
			span.RecordError(err)
			return err
		}
		if forcedErr != nil {
			span.RecordError(forcedErr)
			forcedErrs = append(forcedErrs, forcedErr)
		}
	}

	// Preserve a retained Longhorn backup bucket: drop it (and its dependent
	// resources) from Terraform state so `tofu destroy` leaves it — and its
	// backups — intact. Only when NIC provisioned it and retain_on_destroy is
	// on (opts.BackupBucket non-nil and ForceDestroy false). Best-effort: never
	// fails teardown, even if the bucket was never created.
	cluster.RetainBackupResources(ctx, span, tf, opts.BackupBucket, backupStateAddrs(opts.BackupBucket))

	// Uninstall the GPU Operator before tofu destroy, gated on the GPU config
	// flag to mirror the Longhorn block above. The operator has no cloud
	// resources that can block teardown, so an uninstall failure is never fatal
	// to the destroy: we warn and continue even without --force (unlike
	// Longhorn, whose CSI finalizers can wedge node-group deletion). Best-effort.
	if awsCfg.HasGPUNodeGroups() {
		kubeconfigBytes, kErr := p.GetKubeconfig(ctx, projectName, clusterConfig)
		switch {
		case kErr != nil:
			status.Send(ctx, status.NewUpdate(status.LevelWarning, fmt.Sprintf("Skipping GPU Operator uninstall: kubeconfig unavailable: %v", kErr)).
				WithResource("gpu-operator").WithAction("uninstalling"))
		default:
			if err := uninstallGPUOperator(ctx, kubeconfigBytes); err != nil {
				status.Send(ctx, status.NewUpdate(status.LevelWarning, fmt.Sprintf("GPU Operator uninstall failed, continuing: %v", err)).
					WithResource("gpu-operator").WithAction("uninstalling"))
			}
		}
	}

	// Delete EBS-backed PVCs so the EBS CSI driver removes their volumes while
	// the cluster is still up (#246). This cordons every node, so it runs after
	// every step above that schedules pods. Best-effort: the inventory it
	// returns drives the post-destroy sweep below, which deletes stragglers
	// and returns an error for any volume it has to leave behind.
	ebsInv := newEBSInventory()
	var k8sClient kubernetes.Interface
	var cordonedNodes []string
	switch {
	case kcErr != nil:
		status.Send(ctx, status.NewUpdate(status.LevelWarning, fmt.Sprintf("Skipping EBS volume release: kubeconfig unavailable: %v", kcErr)).
			WithResource("ebs-volume").WithAction("cleanup"))
	default:
		client, err := newK8sClient(kubeconfigBytes)
		if err != nil {
			status.Send(ctx, status.NewUpdate(status.LevelWarning, fmt.Sprintf("Skipping EBS volume release: %v", err)).
				WithResource("ebs-volume").WithAction("cleanup"))
			break
		}
		k8sClient = client
		ebsInv, cordonedNodes, err = releaseEBSVolumes(ctx, k8sClient, ebsReleaseTimeout)
		if err != nil {
			status.Send(ctx, status.NewUpdate(status.LevelWarning, fmt.Sprintf("EBS volume release incomplete, will sweep after destroy: %v", err)).
				WithResource("ebs-volume").WithAction("cleanup"))
		}
	}

	err = tf.Destroy(ctx)
	if err != nil {
		span.RecordError(err)
		// Give back the nodes releaseEBSVolumes cordoned, since the cluster
		// may have survived.
		forcedErrs = append(forcedErrs, afterFailedTeardown(ctx, err, k8sClient, cordonedNodes))
		return errors.Join(forcedErrs...)
	}

	// Sweep EBS volumes the CSI driver didn't delete. This is a post-teardown
	// sweep, so a failure never stops the destroy but is always returned
	// (Destroy Error Contract, case 2) so a leaked volume isn't silent.
	_, err = deleteOrphanedEBSVolumes(ctx, ec2ClientForCleanup, projectName, ebsInv)
	if err != nil {
		span.RecordError(err)
		forcedErrs = append(forcedErrs, fmt.Errorf("clean up orphaned EBS volumes: %w", err))
		status.Send(ctx, status.NewUpdate(status.LevelWarning, fmt.Sprintf("Orphaned EBS volume cleanup failed: %v", err)).
			WithResource("ebs-volume").WithAction("cleanup"))
	}

	if err := destroyStateBucket(ctx, s3Client, region, bucketName); err != nil {
		span.RecordError(err)
		return errors.Join(append(forcedErrs, fmt.Errorf("failed to destroy state bucket: %w", err))...)
	}

	return errors.Join(forcedErrs...)
}

// GetKubeconfig generates a kubeconfig file for the EKS cluster.
//
// Results are cached in-memory per Provider instance, indexed by projectName and
// region, so repeated calls within a single command invocation (e.g. ArgoCD, Longhorn,
// and AWS LBC install) reuse the same fetched value.
func (p *Provider) GetKubeconfig(ctx context.Context, projectName string, clusterConfig *config.ClusterConfig) ([]byte, error) {
	tracer := otel.Tracer("nebari-infrastructure-core")
	ctx, span := tracer.Start(ctx, "aws.GetKubeconfig")
	defer span.End()

	awsCfg, err := extractAWSConfig(ctx, clusterConfig)
	if err != nil {
		span.RecordError(err)
		return nil, err
	}

	clusterName := projectName
	region := awsCfg.Region
	cacheKey := kubeconfigCacheKey{projectName: projectName, region: region}

	span.SetAttributes(
		attribute.String("provider", ProviderName),
		attribute.String("cluster_name", clusterName),
		attribute.String(attrKeyRegion, region),
	)

	// Concurrent callers with the same cacheKey can both miss here and both
	// fetch from EKS. The mutex keeps the cache itself race-free, but we
	// accept the duplicate DescribeCluster call rather than wrapping the miss
	// path in singleflight. The cost of an extra API call is relatively low
	// and parallel kubeconfig reads on the same cluster are rare enough to
	// not justify the dependency.
	p.kubeconfigMu.RLock()
	if cached, ok := p.kubeconfigCache[cacheKey]; ok {
		p.kubeconfigMu.RUnlock()
		span.SetAttributes(attribute.Bool("cache_hit", true))
		return cached, nil
	}
	p.kubeconfigMu.RUnlock()
	span.SetAttributes(attribute.Bool("cache_hit", false))

	eksClient, err := newEKSClient(ctx, region)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("failed to create EKS client: %w", err)
	}

	kubeconfigBytes, err := fetchEKSKubeconfig(ctx, eksClient, clusterName, region)
	if err != nil {
		span.RecordError(err)
		return nil, err
	}

	p.kubeconfigMu.Lock()
	p.kubeconfigCache[cacheKey] = kubeconfigBytes
	p.kubeconfigMu.Unlock()

	return kubeconfigBytes, nil
}

// BackupPodIdentityRoleARN returns the IAM role ARN of the EKS Pod Identity
// association bound to Longhorn's service account for keyless S3 backups, or ""
// when the cluster has none. NIC writes this into the Longhorn credential Secret
// as AWS_IAM_ROLE_ARN so Longhorn accepts the secret without static keys (the
// Pod Identity association supplies the actual credentials). Reads live cluster
// state via the EKS API, mirroring GetKubeconfig, so it works after Deploy
// without re-running Terraform. Satisfies the nic.backupRoleARNResolver
// optional capability.
func (p *Provider) BackupPodIdentityRoleARN(ctx context.Context, projectName string, clusterConfig *config.ClusterConfig) (string, error) {
	tracer := otel.Tracer("nebari-infrastructure-core")
	ctx, span := tracer.Start(ctx, "aws.BackupPodIdentityRoleARN")
	defer span.End()

	awsCfg, err := extractAWSConfig(ctx, clusterConfig)
	if err != nil {
		span.RecordError(err)
		return "", err
	}
	eksClient, err := newEKSClient(ctx, awsCfg.Region)
	if err != nil {
		span.RecordError(err)
		return "", fmt.Errorf("failed to create EKS client: %w", err)
	}
	return fetchBackupPodIdentityRoleARN(ctx, eksClient, projectName)
}

// Summary returns key configuration details for display purposes
func (p *Provider) Summary(clusterConfig *config.ClusterConfig) map[string]string {
	result := make(map[string]string)

	rawCfg := clusterConfig.ProviderConfig()
	if rawCfg == nil {
		return result
	}

	var awsCfg Config
	if err := config.UnmarshalProviderConfig(context.Background(), rawCfg, &awsCfg); err != nil {
		return result
	}

	result["Region"] = awsCfg.Region
	return result
}

// InfraSettings returns AWS-specific Kubernetes infrastructure settings.
// StorageClass is "longhorn" when Longhorn is enabled and is the default class,
// otherwise the NIC-managed EBS class, "gp3" unless the ebs block overrides it
// (see ensureEBSStorageClass).
// RWXStorageClass is the EFS class when EFS is enabled.
//
// LoadBalancerAnnotations route the Gateway's Service to the AWS Load Balancer
// Controller (type=external) and request an IP-targeted NLB. The
// aws-load-balancer-scheme annotation defaults to "internet-facing" so the NLB
// is reachable from outside the VPC; operators with private-only VPCs can
// override this to "internal" via cluster.aws.load_balancer_scheme.
func (p *Provider) InfraSettings(clusterConfig *config.ClusterConfig) cluster.InfraSettings {
	sc := defaultEBSVolumeType
	longhornEnabled := false // AWS default, see Config.LonghornEnabled
	var efsSC string
	lbScheme := loadBalancerSchemeInternetFacing

	rawCfg := clusterConfig.ProviderConfig()
	if rawCfg != nil {
		var awsCfg Config
		if err := config.UnmarshalProviderConfig(context.Background(), rawCfg, &awsCfg); err == nil {
			longhornEnabled = awsCfg.LonghornEnabled()
			sc = awsCfg.EBSStorageClassName()
			// NIC's own workloads follow the default class: Longhorn only
			// while it is the default, so clusters moving off it get the EBS
			// class on regen.
			if longhornEnabled && awsCfg.Longhorn.IsDefaultClass() {
				sc = longhorn.StorageClassName
			}
			if awsCfg.EFS != nil && awsCfg.EFS.Enabled {
				efsSC = awsCfg.EFSStorageClassName()
			}
			lbScheme = awsCfg.LoadBalancerSchemeOrDefault()
		}
	}

	return cluster.InfraSettings{
		StorageClass:    sc,
		RWXStorageClass: efsSC,
		LonghornEnabled: longhornEnabled,
		ProducesPlan:    true,
		LoadBalancerAnnotations: map[string]string{
			"service.beta.kubernetes.io/aws-load-balancer-type":            "external",
			"service.beta.kubernetes.io/aws-load-balancer-nlb-target-type": "ip",
			"service.beta.kubernetes.io/aws-load-balancer-scheme":          lbScheme,
		},
	}
}

// sendNetworkPolicyWarnings sends each NetworkPolicyWarnings entry as a status
// warning.
func sendNetworkPolicyWarnings(ctx context.Context, awsCfg *Config) {
	for _, warning := range awsCfg.NetworkPolicyWarnings() {
		status.Send(ctx, status.NewUpdate(status.LevelWarning, warning).
			WithResource("provider").WithAction("deploy"))
	}
}
