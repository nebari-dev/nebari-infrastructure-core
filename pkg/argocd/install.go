package argocd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/nebari-dev/nebari-infrastructure-core/pkg/config"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/providers/cluster"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/providers/repository"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/status"
)

const (
	argoCDServerDeployment = "argocd-server"
	localGitopsVolumeName  = "local-gitops"

	// orgCAConfigMapName is the install-time ConfigMap (in the argocd namespace)
	// that holds the operator's org CA. The repo-server mounts it. It is created
	// by NIC at install time rather than sourced from trust-manager's projected
	// bundle on purpose: the repo-server is the component that pulls trust-manager
	// (and every other chart) through the inspecting proxy, so it needs to trust
	// the org CA *before* trust-manager exists. See #310.
	orgCAConfigMapName = "argocd-org-ca"
	orgCAConfigMapKey  = "ca.crt"

	orgCAVolumeName      = "org-ca"
	combinedCAVolumeName = "combined-ca"
	orgCAMountDir        = "/etc/nebari/org-ca"
	combinedCADir        = "/etc/ssl/certs-combined"
	combinedCAPath       = "/etc/ssl/certs-combined/ca-bundle.crt"
	systemCAPath         = "/etc/ssl/certs/ca-certificates.crt"
	combineCAInitName    = "combine-ca-bundle"

	// orgCAChecksumAnnotation stamps the SHA-256 of the org CA bundle onto the
	// repo-server pod template. The combined bundle is built by an init container
	// into an emptyDir, so it is only rebuilt on pod restart; without this, a
	// rotated trust_bundle updates the argocd-org-ca ConfigMap but the running
	// pod keeps serving the stale combined bundle. A changed annotation changes
	// the pod template, so any applied Helm upgrade rolls the pod and the init
	// container re-runs. See the #364 caveat on when upgrades actually apply.
	orgCAChecksumAnnotation = "nebari.dev/org-ca-checksum"

	// repoServerImageTpl resolves, via the chart's own tpl pass over
	// repoServer.initContainers, to the same image the repo-server runs — so the
	// init container's system CA bundle matches the runtime. This mirrors how the
	// chart's built-in copyutil init container picks its image, and avoids pinning
	// a tag that would drift from defaultChartVersion.
	repoServerImageTpl = `{{ default .Values.global.image.repository .Values.repoServer.image.repository }}:{{ default (include "argo-cd.defaultTag" .) .Values.repoServer.image.tag }}`

	// Keys reused when building unstructured Helm-value / pod-spec map fragments.
	keyType      = "type"
	keyMountPath = "mountPath"
)

// Install installs Argo CD on a Kubernetes cluster
// This is the main entry point called from cmd/nic/deploy.go
// If src is a LocalSource, its directory is mounted into the repo-server pod.
// If it is a RemoteSource, a repository-credentials Secret is created.
// orgCABundlePEM, when non-empty, is the operator's org CA: it is written to the
// argocd-org-ca ConfigMap and the repo-server is wired to trust it (see addOrgCAMount).
func Install(ctx context.Context, cfg *config.NebariConfig, clusterProvider cluster.Provider, src repository.Source, orgCABundlePEM string, argoCDCfg Config) error {
	tracer := otel.Tracer("nebari-infrastructure-core")
	ctx, span := tracer.Start(ctx, "argocd.Install")
	defer span.End()

	span.SetAttributes(
		attribute.String("provider", clusterProvider.Name()),
		attribute.String("project_name", cfg.ProjectName),
	)

	status.Send(ctx, status.NewUpdate(status.LevelInfo, "Installing Argo CD on cluster").
		WithResource("argocd").
		WithAction("installing").
		WithMetadata("cluster_name", cfg.ProjectName))

	// Reject unknown Source kinds up front: the dispatch sites below (the
	// local hostPath mount and the remote credentials Secret) are guarded type
	// assertions that would silently skip a kind they do not recognize.
	switch src.(type) {
	case repository.LocalSource, repository.RemoteSource:
	default:
		err := fmt.Errorf("unsupported repository source type %T", src)
		span.RecordError(err)
		return err
	}

	// Get kubeconfig from provider
	kubeconfigBytes, err := clusterProvider.GetKubeconfig(ctx, cfg.ProjectName, cfg.Cluster)
	if err != nil {
		span.RecordError(err)
		status.Send(ctx, status.NewUpdate(status.LevelError, "Failed to get kubeconfig").
			WithResource("argocd").
			WithAction("install-failed").
			WithMetadata("error", err.Error()))
		return fmt.Errorf("failed to get kubeconfig: %w", err)
	}

	span.SetAttributes(
		attribute.Int("kubeconfig_size_bytes", len(kubeconfigBytes)),
	)

	// Create Kubernetes client
	k8sClient, err := newK8sClient(kubeconfigBytes)
	if err != nil {
		span.RecordError(err)
		status.Send(ctx, status.NewUpdate(status.LevelError, "Failed to create Kubernetes client").
			WithResource("argocd").
			WithAction("install-failed").
			WithMetadata("error", err.Error()))
		return fmt.Errorf("failed to create Kubernetes client: %w", err)
	}

	// Wait for cluster to be ready
	status.Send(ctx, status.NewUpdate(status.LevelProgress, "Waiting for cluster to be ready").
		WithResource("cluster").
		WithAction("waiting"))

	if err := waitForClusterReady(ctx, k8sClient, 5*time.Minute); err != nil {
		span.RecordError(err)
		status.Send(ctx, status.NewUpdate(status.LevelError, "Cluster not ready").
			WithResource("cluster").
			WithAction("not-ready").
			WithMetadata("error", err.Error()))
		return fmt.Errorf("cluster not ready: %w", err)
	}

	// If using a local repository, mount its directory into the repo-server pod
	if local, ok := src.(repository.LocalSource); ok {
		addLocalGitopsMount(ctx, argoCDCfg.Values, local.Dir)

		status.Send(ctx, status.NewUpdate(status.LevelInfo, fmt.Sprintf("Mounting local gitops repo into repo-server: %s", local.Dir)).
			WithResource("argocd").
			WithAction("configuring"))
	}

	// Create namespace
	if err := createNamespace(ctx, k8sClient, argoCDCfg.Namespace); err != nil {
		span.RecordError(err)
		status.Send(ctx, status.NewUpdate(status.LevelError, fmt.Sprintf("Failed to create namespace %s", argoCDCfg.Namespace)).
			WithResource("namespace").
			WithAction("create-failed").
			WithMetadata("error", err.Error()))
		return fmt.Errorf("failed to create namespace: %w", err)
	}

	// Wire the repo-server to trust the org CA (no-op when none is configured).
	// Must run before InstallHelm so the Helm values carry the mount and the
	// backing ConfigMap exists when the repo-server pod starts.
	span.SetAttributes(attribute.Bool("org_ca_configured", orgCABundlePEM != ""))
	if err := configureRepoServerCATrust(ctx, k8sClient, argoCDCfg.Namespace, orgCABundlePEM, argoCDCfg.Values); err != nil {
		span.RecordError(err)
		status.Send(ctx, status.NewUpdate(status.LevelError, "Failed to configure repo-server CA trust").
			WithResource("argocd").
			WithAction("ca-config-failed").
			WithMetadata("error", err.Error()))
		return fmt.Errorf("configure repo-server CA trust: %w", err)
	}

	// Give Argo CD the GitOps repository's SSH host key (no-op unless SSH auth).
	// Must run before InstallHelm so the key lands in argocd-ssh-known-hosts-cm.
	if err := configureRepoHostKeys(ctx, src, argoCDCfg.Values); err != nil {
		span.RecordError(err)
		status.Send(ctx, status.NewUpdate(status.LevelError, "Failed to configure Git host keys for Argo CD").
			WithResource("argocd").
			WithAction("host-keys-failed").
			WithMetadata("error", err.Error()))
		return fmt.Errorf("configure Git host keys for Argo CD: %w", err)
	}

	// Install Argo CD using Helm
	if err := InstallHelm(ctx, kubeconfigBytes, argoCDCfg); err != nil {
		span.RecordError(err)
		status.Send(ctx, status.NewUpdate(status.LevelError, "Failed to install Argo CD").
			WithResource("argocd").
			WithAction("install-failed").
			WithMetadata("error", err.Error()))
		return fmt.Errorf("failed to install Argo CD: %w", err)
	}

	// Wait for Argo CD to be ready
	if err := waitForArgoCDReady(ctx, k8sClient, argoCDCfg.Namespace, 5*time.Minute); err != nil {
		span.RecordError(err)
		status.Send(ctx, status.NewUpdate(status.LevelWarning, "Argo CD may not be fully ready yet").
			WithResource("argocd").
			WithAction("not-ready").
			WithMetadata("error", err.Error()))
		// Don't fail - Argo CD may still come up, just warn the user
	}

	// Configure OCI registry access for Argo CD (unauthenticated)
	if err := ConfigureOCIAccess(ctx, k8sClient, argoCDCfg.Namespace); err != nil {
		span.RecordError(err)
		status.Send(ctx, status.NewUpdate(status.LevelWarning, "Failed to configure OCI registry access").
			WithResource("argocd").
			WithAction("oci-config-failed").
			WithMetadata("error", err.Error()))
		// Don't fail - user can configure this manually if needed
	}

	// Configure Git repository access for a remote repository
	if remote, ok := src.(repository.RemoteSource); ok {
		if err := ConfigureGitRepoAccess(ctx, k8sClient, remote, argoCDCfg.Namespace); err != nil {
			span.RecordError(err)
			status.Send(ctx, status.NewUpdate(status.LevelWarning, "Failed to configure Git repository access").
				WithResource("argocd").
				WithAction("git-config-failed").
				WithMetadata("error", err.Error()))
			// Don't fail - but this will prevent GitOps from working
		}
	}

	// Configure a user-supplied gateway TLS certificate (certificate.type=existing).
	// No-op for cert-manager-issued certs.
	//
	// For the files/env sources this is the only step that materializes the
	// kubernetes.io/tls secret in the cluster, so a failure here leaves the gateway
	// with no usable cert. The material is already validated locally during
	// preflight, so a failure at this point is a real cluster-side error
	// (RBAC/quota/secret creation) - treat it as fatal rather than reporting a
	// misleading success with a silently-broken gateway.
	//
	// The existing_secret source only performs an advisory SAN check and never
	// returns an error, so this remains non-fatal for that source.
	if err := ConfigureGatewayTLS(ctx, k8sClient, cfg); err != nil {
		span.RecordError(err)
		status.Send(ctx, status.NewUpdate(status.LevelError, "Failed to configure gateway TLS certificate").
			WithResource("certificate").
			WithAction("tls-config-failed").
			WithMetadata("error", err.Error()))
		return fmt.Errorf("configure gateway TLS certificate: %w", err)
	}

	span.SetAttributes(
		attribute.String("argocd_version", argoCDCfg.Version),
		attribute.String("argocd_namespace", argoCDCfg.Namespace),
	)

	status.Send(ctx, status.NewUpdate(status.LevelSuccess, "Argo CD installed successfully").
		WithResource("argocd").
		WithAction("installed").
		WithMetadata("version", argoCDCfg.Version).
		WithMetadata("namespace", argoCDCfg.Namespace))

	return nil
}

// NodeListFunc is a function type for listing nodes, allowing for dependency injection in tests.
type NodeListFunc func(ctx context.Context) ([]corev1.Node, error)

// isClusterReady checks if at least one node in the cluster is ready.
// This is a pure function that can be easily tested.
func isClusterReady(nodes []corev1.Node) bool {
	for _, node := range nodes {
		for _, condition := range node.Status.Conditions {
			if condition.Type == corev1.NodeReady && condition.Status == corev1.ConditionTrue {
				return true
			}
		}
	}
	return false
}

// waitForClusterReadyWithLister waits for the cluster to be ready using the provided node lister.
// This function separates the polling logic from the Kubernetes client, making it testable.
func waitForClusterReadyWithLister(ctx context.Context, listNodes NodeListFunc, timeout time.Duration) error {
	tracer := otel.Tracer("nebari-infrastructure-core")
	ctx, span := tracer.Start(ctx, "argocd.waitForClusterReady")
	defer span.End()

	status.Send(ctx, status.NewUpdate(status.LevelProgress, "Waiting for cluster to be ready").
		WithResource("cluster").
		WithAction("waiting"))

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Check function to avoid duplication
	checkReady := func() bool {
		nodes, err := listNodes(ctx)
		if err != nil {
			return false
		}
		return isClusterReady(nodes)
	}

	// Immediate check before starting the ticker
	if checkReady() {
		status.Send(ctx, status.NewUpdate(status.LevelSuccess, "Cluster is ready").
			WithResource("cluster").
			WithAction("ready"))
		return nil
	}

	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("timeout waiting for cluster: %w", ctx.Err())
		case <-ticker.C:
			if checkReady() {
				status.Send(ctx, status.NewUpdate(status.LevelSuccess, "Cluster is ready").
					WithResource("cluster").
					WithAction("ready"))
				return nil
			}
		}
	}
}

// waitForClusterReady waits for the cluster to be ready using a Kubernetes client.
func waitForClusterReady(ctx context.Context, client *kubernetes.Clientset, timeout time.Duration) error {
	listNodes := func(ctx context.Context) ([]corev1.Node, error) {
		nodeList, err := client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, err
		}
		return nodeList.Items, nil
	}
	return waitForClusterReadyWithLister(ctx, listNodes, timeout)
}

// DeploymentListFunc is a function type for listing deployments, allowing for dependency injection in tests.
type DeploymentListFunc func(ctx context.Context, names []string) ([]*appsv1.Deployment, error)

// areDeploymentsReady checks if all deployments in the list are ready.
// This is a pure function that can be easily tested.
func areDeploymentsReady(deploys []*appsv1.Deployment) bool {
	if len(deploys) == 0 {
		return false
	}
	for _, deploy := range deploys {
		if !isDeploymentReady(deploy) {
			return false
		}
	}
	return true
}

// isDeploymentReady checks if a deployment has all replicas ready
func isDeploymentReady(deploy *appsv1.Deployment) bool {
	if deploy.Spec.Replicas == nil {
		return deploy.Status.ReadyReplicas > 0
	}
	return deploy.Status.ReadyReplicas >= *deploy.Spec.Replicas
}

// waitForArgoCDReadyWithLister waits for Argo CD deployments to be ready using the provided deployment lister.
// This function separates the polling logic from the Kubernetes client, making it testable.
func waitForArgoCDReadyWithLister(ctx context.Context, listDeployments DeploymentListFunc, requiredDeployments []string, timeout time.Duration) error {
	tracer := otel.Tracer("nebari-infrastructure-core")
	ctx, span := tracer.Start(ctx, "argocd.waitForArgoCDReady")
	defer span.End()

	status.Send(ctx, status.NewUpdate(status.LevelProgress, "Waiting for Argo CD to be ready").
		WithResource("argocd").
		WithAction("waiting"))

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Check function to avoid duplication
	checkReady := func() bool {
		deploys, err := listDeployments(ctx, requiredDeployments)
		if err != nil {
			return false
		}
		return areDeploymentsReady(deploys)
	}

	// Immediate check before starting the ticker
	if checkReady() {
		status.Send(ctx, status.NewUpdate(status.LevelSuccess, "Argo CD is ready").
			WithResource("argocd").
			WithAction("ready"))
		return nil
	}

	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("timeout waiting for Argo CD: %w", ctx.Err())
		case <-ticker.C:
			if checkReady() {
				status.Send(ctx, status.NewUpdate(status.LevelSuccess, "Argo CD is ready").
					WithResource("argocd").
					WithAction("ready"))
				return nil
			}
		}
	}
}

// waitForArgoCDReady waits for Argo CD deployments to be ready using a Kubernetes client.
func waitForArgoCDReady(ctx context.Context, client *kubernetes.Clientset, namespace string, timeout time.Duration) error {
	requiredDeployments := []string{
		argoCDServerDeployment,
		"argocd-repo-server",
	}

	listDeployments := func(ctx context.Context, names []string) ([]*appsv1.Deployment, error) {
		deploys := make([]*appsv1.Deployment, 0, len(names))
		for _, name := range names {
			deploy, err := client.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				return nil, err
			}
			deploys = append(deploys, deploy)
		}
		return deploys, nil
	}

	return waitForArgoCDReadyWithLister(ctx, listDeployments, requiredDeployments, timeout)
}

// addLocalGitopsMount adds a hostPath volume and volumeMount to the ArgoCD
// repo-server Helm values so it can access a local file:// git repository.
func addLocalGitopsMount(ctx context.Context, values map[string]any, localPath string) {
	tracer := otel.Tracer("nebari-infrastructure-core")
	_, span := tracer.Start(ctx, "argocd.addLocalGitopsMount")
	defer span.End()

	span.SetAttributes(attribute.String("local_path", localPath))
	repoServer, ok := values["repoServer"].(map[string]any)
	if !ok {
		repoServer = map[string]any{}
		values["repoServer"] = repoServer
	}

	// Append to existing volumes (handle both []map[string]any and []any from YAML parsing)
	newVolume := map[string]any{
		"name": localGitopsVolumeName,
		"hostPath": map[string]any{
			"path":  localPath,
			keyType: "Directory",
		},
	}
	repoServer["volumes"] = appendToSlice(repoServer["volumes"], newVolume)

	// Append to existing volumeMounts
	newMount := map[string]any{
		"name":       localGitopsVolumeName,
		keyMountPath: localPath,
		"readOnly":   true,
	}
	repoServer["volumeMounts"] = appendToSlice(repoServer["volumeMounts"], newMount)
}

// configureRepoServerCATrust upserts the install-time argocd-org-ca ConfigMap
// and injects the combined-bundle mount into the repo-server Helm values so it
// trusts the org CA. It is a no-op when orgCABundlePEM is empty. Must be called
// before InstallHelm so the values carry the mount and the ConfigMap exists when
// the repo-server pod starts. This is the single seam for org-CA wiring — keep
// the logic here rather than accreting inline blocks in Install.
func configureRepoServerCATrust(ctx context.Context, client kubernetes.Interface, namespace, orgCABundlePEM string, values map[string]any) error {
	if orgCABundlePEM == "" {
		return nil
	}
	if err := createOrgCAConfigMap(ctx, client, namespace, orgCABundlePEM); err != nil {
		return err
	}
	caFingerprint := sha256Fingerprint(orgCABundlePEM)
	addOrgCAMount(ctx, values, caFingerprint)
	// Log a fingerprint, never the PEM body, so rotation is observable.
	status.Send(ctx, status.NewUpdate(status.LevelInfo, "Configured repo-server to trust org CA bundle").
		WithResource("argocd").
		WithAction("ca-configured").
		WithMetadata("ca_fingerprint", caFingerprint).
		WithMetadata("ca_bytes", strconv.Itoa(len(orgCABundlePEM))))
	return nil
}

// addOrgCAMount wires the ArgoCD repo-server to trust an org CA so it can clone
// git repos and pull Helm/OCI charts through a TLS-inspecting egress proxy.
//
// An init container concatenates the image's system CA bundle with the org CA
// (mounted from the argocd-org-ca ConfigMap) into a shared emptyDir, and the
// repo-server's SSL_CERT_FILE / GIT_SSL_CAINFO / CURL_CA_BUNDLE point at the
// combined file. All three are needed: git ignores SSL_CERT_FILE alone.
//
// We deliberately do NOT populate argocd-tls-certs-cm: entries there make Argo
// pass --ca-file to git/helm, which *replaces* (not augments) the system trust
// pool and breaks cross-host redirects (e.g. a chart repo redirecting to GitHub).
//
// The override is additive (system ∪ org), so it does not affect the in-cluster
// Kubernetes API connection, which client-go validates against the service
// account's own ca.crt rather than the system store.
func addOrgCAMount(ctx context.Context, values map[string]any, caFingerprint string) {
	tracer := otel.Tracer("nebari-infrastructure-core")
	_, span := tracer.Start(ctx, "argocd.addOrgCAMount")
	defer span.End()

	repoServer, ok := values["repoServer"].(map[string]any)
	if !ok {
		repoServer = map[string]any{}
		values["repoServer"] = repoServer
	}

	// Volumes: the org CA ConfigMap (read by the init container) and a shared
	// emptyDir holding the combined bundle (written by init, read by repo-server).
	repoServer["volumes"] = appendToSlice(repoServer["volumes"], map[string]any{
		"name":      orgCAVolumeName,
		"configMap": map[string]any{"name": orgCAConfigMapName},
	})
	repoServer["volumes"] = appendToSlice(repoServer["volumes"], map[string]any{
		"name":     combinedCAVolumeName,
		"emptyDir": map[string]any{},
	})

	// The repo-server container reads the combined bundle (read-only).
	repoServer["volumeMounts"] = appendToSlice(repoServer["volumeMounts"], map[string]any{
		"name":       combinedCAVolumeName,
		keyMountPath: combinedCADir,
		"readOnly":   true,
	})

	// Init container builds system-CA ∪ org-CA. The `cat` tolerates a missing
	// system file (slim base image) rather than crash-looping the pod; the org CA
	// is our own mounted ConfigMap, so its absence is a real error.
	combineScript := fmt.Sprintf(
		"set -eu; : > %[1]s; if [ -f %[2]s ]; then cat %[2]s >> %[1]s; fi; cat %[3]s/%[4]s >> %[1]s",
		combinedCAPath, systemCAPath, orgCAMountDir, orgCAConfigMapKey)
	repoServer["initContainers"] = appendToSlice(repoServer["initContainers"], map[string]any{
		"name":    combineCAInitName,
		"image":   repoServerImageTpl,
		"command": []any{"sh", "-c", combineScript},
		"volumeMounts": []any{
			map[string]any{"name": orgCAVolumeName, keyMountPath: orgCAMountDir, "readOnly": true},
			map[string]any{"name": combinedCAVolumeName, keyMountPath: combinedCADir},
		},
		"securityContext": map[string]any{
			"runAsNonRoot":             true,
			"allowPrivilegeEscalation": false,
			"readOnlyRootFilesystem":   true,
			"capabilities":             map[string]any{"drop": []any{"ALL"}},
			"seccompProfile":           map[string]any{keyType: "RuntimeDefault"},
		},
	})

	// Point the repo-server's TLS clients at the combined bundle. git uses
	// GIT_SSL_CAINFO, curl/helm use CURL_CA_BUNDLE, Go uses SSL_CERT_FILE.
	for _, name := range []string{"SSL_CERT_FILE", "GIT_SSL_CAINFO", "CURL_CA_BUNDLE"} {
		repoServer["env"] = appendToSlice(repoServer["env"], map[string]any{
			"name":  name,
			"value": combinedCAPath,
		})
	}

	// Stamp the bundle checksum on the pod template so a rotated trust_bundle
	// rolls the repo-server (re-running the combine init container) whenever the
	// values are actually applied. Merge into any existing podAnnotations rather
	// than replacing them.
	podAnnotations, ok := repoServer["podAnnotations"].(map[string]any)
	if !ok {
		podAnnotations = map[string]any{}
		repoServer["podAnnotations"] = podAnnotations
	}
	podAnnotations[orgCAChecksumAnnotation] = caFingerprint
}

// sha256Fingerprint returns a hex SHA-256 of the bundle, for logging without
// echoing the certificate body.
func sha256Fingerprint(pem string) string {
	sum := sha256.Sum256([]byte(pem))
	return hex.EncodeToString(sum[:])
}

// appendToSlice appends a new item to an existing slice, handling both
// []map[string]any and []any types that may come from YAML parsing.
func appendToSlice(existing any, newItem map[string]any) []map[string]any {
	if existing == nil {
		return []map[string]any{newItem}
	}

	// Handle []map[string]any (typed slice)
	if typed, ok := existing.([]map[string]any); ok {
		return append(typed, newItem)
	}

	// Handle []any (untyped slice from YAML parsing)
	if untyped, ok := existing.([]any); ok {
		result := make([]map[string]any, 0, len(untyped)+1)
		for _, item := range untyped {
			if m, ok := item.(map[string]any); ok {
				result = append(result, m)
			}
		}
		return append(result, newItem)
	}

	// Fallback: just return new item
	return []map[string]any{newItem}
}
