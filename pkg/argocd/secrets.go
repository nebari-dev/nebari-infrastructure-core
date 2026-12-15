package argocd

import (
	"context"
	"fmt"
	"strings"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/nebari-dev/nebari-infrastructure-core/pkg/git"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/providers/repository"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/status"
)

const (
	// gitRepoType is the ArgoCD repository type for git repositories
	gitRepoType = "git"
	// gitTokenUsername is the username used with token-based auth for git providers (GitHub, GitLab, etc.)
	gitTokenUsername = "git"
	// argoCDSecretTypeRepository is the value for the argocd.argoproj.io/secret-type label on repository secrets.
	argoCDSecretTypeRepository = "repository"
)

// ConfigureGitRepoAccess configures Argo CD to access the GitOps repository
func ConfigureGitRepoAccess(ctx context.Context, client kubernetes.Interface, src repository.RemoteSource, namespace string) error {
	tracer := otel.Tracer("nebari-infrastructure-core")
	_, span := tracer.Start(ctx, "argocd.ConfigureGitRepoAccess")
	defer span.End()

	status.Send(ctx, status.NewUpdate(status.LevelProgress, "Configuring Git repository access for Argo CD").
		WithResource("argocd").
		WithAction("configuring-git"))

	// Create repository secret data
	secretData := map[string]string{
		"name":  "gitops-repo",
		keyType: gitRepoType,
		"url":   src.URL,
	}

	// Use the ArgoCD read credentials (falling back to push credentials)
	switch a := src.ArgoCDAuth().(type) {
	case repository.SSHKeyAuth:
		secretData["sshPrivateKey"] = a.Key
		// Keep Argo CD consistent with NIC's own client: when host key
		// verification is explicitly disabled for NIC, disable it for Argo CD
		// too. Otherwise the host key is passed in through the Helm values
		// (see configureRepoHostKeys).
		if a.InsecureSkipHostKeyVerification {
			secretData["insecure"] = "true"
		}
	case repository.TokenAuth:
		secretData["password"] = a.Token
		secretData["username"] = gitTokenUsername
	default:
		return fmt.Errorf("no valid credentials found for git repository")
	}

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "gitops-repo-creds",
			Namespace: namespace,
			Labels: map[string]string{
				"argocd.argoproj.io/secret-type": argoCDSecretTypeRepository,
			},
		},
		Type:       corev1.SecretTypeOpaque,
		StringData: secretData,
	}

	// Check if secret already exists
	_, err := client.CoreV1().Secrets(namespace).Get(ctx, secret.Name, metav1.GetOptions{})
	if err != nil {
		// Secret doesn't exist, create it
		_, err = client.CoreV1().Secrets(namespace).Create(ctx, secret, metav1.CreateOptions{})
		if err != nil {
			return fmt.Errorf("failed to create Git repository secret: %w", err)
		}
		status.Send(ctx, status.NewUpdate(status.LevelSuccess, "Git repository access configured").
			WithResource("argocd").
			WithAction("git-configured").
			WithMetadata("repo_url", src.URL))
	} else {
		// Secret exists, update it
		_, err = client.CoreV1().Secrets(namespace).Update(ctx, secret, metav1.UpdateOptions{})
		if err != nil {
			return fmt.Errorf("failed to update Git repository secret: %w", err)
		}
		status.Send(ctx, status.NewUpdate(status.LevelSuccess, "Git repository access updated").
			WithResource("argocd").
			WithAction("git-updated").
			WithMetadata("repo_url", src.URL))
	}

	return nil
}

// lookupKnownHosts returns known_hosts lines for a repository URL. It is a
// variable so tests can substitute a fake.
var lookupKnownHosts = git.KnownHostsLines

// configureRepoHostKeys hands the GitOps repository's SSH host key to Argo CD.
//
// NIC verifies the Git server's host key against the local known_hosts files
// before it pushes. Argo CD's repo-server has its own known hosts list, which
// only ships keys for a few public forges (github.com, gitlab.com, ...). For
// any other SSH host (a self-hosted GitLab or Gitea, typical on-premises) the
// repo-server refuses the connection with "knownhosts: key is unknown" and
// nothing deploys. This copies the keys NIC already trusts for that host into
// the chart's configs.ssh.extraHosts, so both clients trust the same keys.
//
// It is a no-op for local repositories, token (HTTPS) auth, and when
// insecure_skip_host_key_verification is set (ConfigureGitRepoAccess marks the
// repository insecure instead). Must run before InstallHelm.
func configureRepoHostKeys(ctx context.Context, src repository.Source, values map[string]any) error {
	tracer := otel.Tracer("nebari-infrastructure-core")
	ctx, span := tracer.Start(ctx, "argocd.configureRepoHostKeys")
	defer span.End()

	remote, ok := src.(repository.RemoteSource)
	if !ok {
		return nil
	}
	auth, ok := remote.ArgoCDAuth().(repository.SSHKeyAuth)
	if !ok || auth.InsecureSkipHostKeyVerification {
		return nil
	}

	lines, err := lookupKnownHosts(ctx, remote.URL)
	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("look up known_hosts entries for the GitOps repository: %w", err)
	}
	span.SetAttributes(attribute.Int("host_keys", len(lines)))
	if len(lines) == 0 {
		status.Send(ctx, status.NewUpdate(status.LevelWarning,
			"No known_hosts entry for the GitOps repository host; Argo CD may be unable to read it").
			WithResource("argocd").
			WithAction("host-keys-missing").
			WithMetadata("repo_url", remote.URL))
		return nil
	}

	configs, ok := values["configs"].(map[string]any)
	if !ok {
		configs = map[string]any{}
		values["configs"] = configs
	}
	sshValues, ok := configs["ssh"].(map[string]any)
	if !ok {
		sshValues = map[string]any{}
		configs["ssh"] = sshValues
	}
	extra, _ := sshValues["extraHosts"].(string)
	if extra != "" && !strings.HasSuffix(extra, "\n") {
		extra += "\n"
	}
	sshValues["extraHosts"] = extra + strings.Join(lines, "\n") + "\n"

	status.Send(ctx, status.NewUpdate(status.LevelInfo, "Added the GitOps repository host key to Argo CD known hosts").
		WithResource("argocd").
		WithAction("host-keys-configured").
		WithMetadata("keys", fmt.Sprintf("%d", len(lines))))
	return nil
}

// ConfigureOCIAccess configures Argo CD to allow unauthenticated access to OCI registries
func ConfigureOCIAccess(ctx context.Context, client kubernetes.Interface, namespace string) error {
	tracer := otel.Tracer("nebari-infrastructure-core")
	_, span := tracer.Start(ctx, "argocd.ConfigureOCIAccess")
	defer span.End()

	status.Send(ctx, status.NewUpdate(status.LevelProgress, "Configuring OCI registry access for Argo CD").
		WithResource("argocd").
		WithAction("configuring-oci"))

	// Create secret for OCI registry access
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "docker-oci-repo",
			Namespace: namespace,
			Labels: map[string]string{
				"argocd.argoproj.io/secret-type": argoCDSecretTypeRepository,
			},
		},
		Type: corev1.SecretTypeOpaque,
		StringData: map[string]string{
			"name":      "docker-oci",
			keyType:     "helm",
			"url":       "oci://docker.io",
			"enableOCI": "true",
		},
	}

	// Check if secret already exists
	_, err := client.CoreV1().Secrets(namespace).Get(ctx, secret.Name, metav1.GetOptions{})
	if err != nil {
		// Secret doesn't exist, create it
		_, err = client.CoreV1().Secrets(namespace).Create(ctx, secret, metav1.CreateOptions{})
		if err != nil {
			return fmt.Errorf("failed to create OCI registry secret: %w", err)
		}
		status.Send(ctx, status.NewUpdate(status.LevelSuccess, "OCI registry access configured").
			WithResource("argocd").
			WithAction("oci-configured"))
	} else {
		// Secret exists, update it
		_, err = client.CoreV1().Secrets(namespace).Update(ctx, secret, metav1.UpdateOptions{})
		if err != nil {
			return fmt.Errorf("failed to update OCI registry secret: %w", err)
		}
		status.Send(ctx, status.NewUpdate(status.LevelSuccess, "OCI registry access updated").
			WithResource("argocd").
			WithAction("oci-updated"))
	}

	return nil
}
