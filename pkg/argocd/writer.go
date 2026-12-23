// Package argocd generates ArgoCD Application manifests for Nebari's
// foundational software stack.
package argocd

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"text/template"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"

	"github.com/nebari-dev/nebari-infrastructure-core/pkg/config"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/git"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/providers/cluster"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/providers/repository"
	longhorn "github.com/nebari-dev/nebari-infrastructure-core/pkg/storage/longhorn"
)

//go:embed templates
var templates embed.FS

const (
	templateDir = "templates"
	// certificateIssuerSelfSigned signs each certificate with its own key. It
	// signs the root CA, and the operator's per-app certificates with
	// certificate.type=existing.
	certificateIssuerSelfSigned = "selfsigned-issuer"
	// certificateIssuerCA signs with the cluster's root CA. It issues the
	// gateway and per-app certificates with certificate.type=selfsigned, so
	// they all chain to one trust anchor.
	certificateIssuerCA = "nebari-ca-issuer"
	// certificateIssuerLetsEncrypt is the cert-manager ACME Issuer used when the
	// user explicitly selects Let's Encrypt.
	certificateIssuerLetsEncrypt = "letsencrypt-issuer"
	// rootCASecretName names both the root CA Certificate and its Secret in the
	// cert-manager namespace.
	rootCASecretName = "nebari-root-ca" //nolint:gosec // Secret name reference, not a credential
)

// TemplateData holds the dynamic values for template processing
type TemplateData struct {
	// Git repository configuration
	GitRepoURL string
	GitBranch  string
	GitPath    string // Path within the repository (e.g., "clusters/test1")

	// Domain configuration
	Domain string

	StorageClass string // Provider-appropriate storage class for persistent volumes

	// Certificate configuration
	CertificateIssuer string // "nebari-ca-issuer", "letsencrypt-issuer" or "selfsigned-issuer"
	ACMEEmail         string
	ACMEServer        string
	// RootCASecretName names the root CA Certificate and Secret that back
	// nebari-ca-issuer.
	RootCASecretName string
	// CAIssuerName names the ClusterIssuer that signs with the root CA. It is
	// the same on every certificate type; CertificateIssuer only matches it on
	// selfsigned.
	CAIssuerName string
	// RootCAPermittedDNSDomains lists the DNS domains the root CA may sign:
	// the in-cluster Service domains on every type, and the platform domain
	// only on selfsigned, where the root signs the gateway and per-app
	// certificates.
	RootCAPermittedDNSDomains []string

	// UseExistingCertificate is true when the user supplies their own TLS cert
	// (certificate.type=existing). When true, the cert-manager Certificate is
	// not rendered.
	UseExistingCertificate bool
	// GatewayTLSSecretName is the name of the TLS secret the gateway listener references.
	GatewayTLSSecretName string
	// GatewayTLSSecretNamespace is the namespace of that secret. Only emitted on the
	// gateway certificateRef (and used for the ReferenceGrant) when GatewayTLSCrossNamespace.
	GatewayTLSSecretNamespace string
	// GatewayTLSCrossNamespace is true when the TLS secret lives outside
	// envoy-gateway-system, requiring a namespace on certificateRefs and a ReferenceGrant.
	GatewayTLSCrossNamespace bool

	// GatewayHostAddress, when non-empty, pins the gateway's Envoy service to
	// fixed NodePorts in the rendered EnvoyProxy resource, so the cluster
	// provider can publish them on host ports of this address (local kind
	// clusters only).
	GatewayHostAddress string
	// GatewayHTTPNodePort and GatewayHTTPSNodePort are the pinned NodePorts,
	// threaded from the cluster package constants so the provider's host port
	// mappings and the rendered service cannot drift.
	GatewayHTTPNodePort  int
	GatewayHTTPSNodePort int
	// GatewayServiceName pins the Envoy service's name when GatewayHostAddress
	// is set, threaded from the cluster package constant so the provider's
	// in-cluster DNS rule and the rendered service cannot drift.
	GatewayServiceName string

	// KubeletDirectScrape, when true, has the OpenTelemetry collector scrape
	// each kubelet at the node IP on port 10250 instead of through the
	// API-server proxy.
	KubeletDirectScrape bool

	// TrustBundlePEM is the raw PEM of the org CA, rendered inline into the
	// trust-manager Bundle. Empty when no trust_bundle is configured.
	TrustBundlePEM string

	// HTTPSPort is the port used for HTTPS redirects (default: 443).
	HTTPSPort int

	// LoadBalancerAnnotations are added to the Gateway's provisioned LoadBalancer Service.
	LoadBalancerAnnotations map[string]string

	// GatewayRequestBufferLimit is the per-connection request buffer limit
	// rendered into the gateway's ClientTrafficPolicy (a Kubernetes quantity).
	GatewayRequestBufferLimit string

	// KeycloakBasePath is appended to the Keycloak in-cluster URL (e.g., "/auth").
	KeycloakBasePath string

	// Keycloak configuration
	KeycloakNamespace            string // Namespace where Keycloak is deployed (e.g., "keycloak")
	KeycloakServiceName          string // Kubernetes service name for Keycloak (e.g., "keycloak-keycloakx-http")
	KeycloakServiceURL           string // In-cluster base URL for the Keycloak service (e.g., "http://keycloak-keycloakx-http.keycloak.svc.cluster.local:8080")
	KeycloakIssuerURL            string // External public URL for validating the iss claim in tokens (e.g., "https://keycloak.nebari.example.com" or with base path "https://keycloak.nebari.example.com/auth")
	KeycloakRealm                string // Keycloak realm name (e.g., "nebari")
	KeycloakAdminSecretName      string // Name of the Kubernetes secret containing Keycloak admin credentials
	KeycloakAdminSecretNamespace string // Namespace of the Kubernetes secret containing Keycloak admin credentials
	KeycloakAdminPasswordKey     string // Key within the admin credentials secret holding the master-realm admin password
	RealmAdminSecretName         string // Name of the Kubernetes secret containing the nebari-realm admin credentials
	RealmAdminPasswordKey        string // Key within the realm admin credentials secret holding the password

	// Longhorn backup configuration (rendered into manifests/storage/longhorn-backup)
	LonghornBackupEnabled          bool
	LonghornBackupTargetURL        string
	LonghornBackupCredentialSecret string
	LonghornSnapshotCron           string
	LonghornSnapshotRetain         int
	LonghornSnapshotConcurrency    int
	LonghornBackupCron             string
	LonghornBackupRetain           int
	LonghornBackupConcurrency      int
	LonghornAllowDetached          string // "true" | "false"

	// LonghornEnabled mirrors InfraSettings.LonghornEnabled. When false, no Longhorn
	// HTTPRoute, SecurityPolicy, cert dnsName entry, or realm-setup snippet is
	// rendered. Keycloak is mandatory infrastructure in this codebase (always
	// provisioned during foundational install), so a separate Keycloak-enabled
	// gate is not part of the conditional.
	LonghornEnabled bool

	// LonghornOIDCSecretName is the name of the Kubernetes secret holding the
	// Longhorn UI OIDC client secret, threaded from LonghornOIDCClientSecretName
	// so the Go constant and the rendered manifests cannot drift.
	LonghornOIDCSecretName string
}

// NewTemplateData creates TemplateData from NebariConfig, the resolved GitOps
// repository source, and provider InfraSettings.
func NewTemplateData(ctx context.Context, cfg *config.NebariConfig, src repository.Source, settings cluster.InfraSettings) TemplateData {
	tracer := otel.Tracer("nebari-infrastructure-core")
	ctx, span := tracer.Start(ctx, "argocd.NewTemplateData")
	defer span.End()

	keycloakServiceName := "keycloak-keycloakx-http"

	httpsPort := settings.HTTPSPort
	if httpsPort == 0 {
		httpsPort = 443
	}

	data := TemplateData{
		Domain:                  cfg.Domain,
		StorageClass:            settings.StorageClass,
		HTTPSPort:               httpsPort,
		GatewayHostAddress:      settings.GatewayHostAddress,
		KubeletDirectScrape:     settings.KubeletDirectScrape,
		GatewayHTTPNodePort:     cluster.GatewayHTTPNodePort,
		GatewayHTTPSNodePort:    cluster.GatewayHTTPSNodePort,
		GatewayServiceName:      cluster.GatewayServiceName,
		LoadBalancerAnnotations: settings.LoadBalancerAnnotations,
		KeycloakBasePath:        settings.KeycloakBasePath,
		LonghornEnabled:         settings.LonghornEnabled,
		LonghornOIDCSecretName:  LonghornOIDCClientSecretName,
		RootCASecretName:        rootCASecretName,
		CAIssuerName:            certificateIssuerCA,

		GatewayRequestBufferLimit: cfg.Gateway.RequestBufferLimitOrDefault(ctx),

		KeycloakNamespace:            KeycloakDefaultNamespace,
		KeycloakServiceName:          keycloakServiceName,
		KeycloakServiceURL:           fmt.Sprintf("http://%s.%s.svc.cluster.local:8080%s", keycloakServiceName, KeycloakDefaultNamespace, settings.KeycloakBasePath),
		KeycloakIssuerURL:            "", // set after Domain is resolved below
		KeycloakRealm:                "nebari",
		KeycloakAdminSecretName:      KeycloakDefaultAdminSecretName,
		KeycloakAdminSecretNamespace: KeycloakDefaultNamespace,
		KeycloakAdminPasswordKey:     KeycloakAdminPasswordKey,
		RealmAdminSecretName:         NebariRealmAdminSecretName,
		RealmAdminPasswordKey:        NebariRealmAdminPasswordKey,
	}

	// Set git repository info
	if src != nil {
		data.GitRepoURL = src.RepoURL()
		data.GitBranch = src.GetBranch()
		data.GitPath = src.RepoPath()
	}

	// Set certificate configuration. Each type picks its issuer explicitly, so a
	// new type has to choose one instead of inheriting a fallback. WriteAllToGit
	// rejects a type that doesn't.
	certificateType := config.CertificateTypeSelfSigned
	if cfg.Certificate != nil && cfg.Certificate.Type != "" {
		certificateType = cfg.Certificate.Type
	}
	// The internal CA renders on every certificate type; the switch only
	// chooses which issuer serves the gateway and operator-managed certificates.
	switch certificateType {
	case config.CertificateTypeSelfSigned:
		data.CertificateIssuer = certificateIssuerCA
	case config.CertificateTypeLetsEncrypt:
		data.CertificateIssuer = certificateIssuerLetsEncrypt
		// Precondition: Validate() requires ACME configuration for letsencrypt.
		// Keep the nil guard because WriteAllToGit can also be called directly.
		if cfg.Certificate.ACME != nil {
			data.ACMEEmail = cfg.Certificate.ACME.Email
			data.ACMEServer = cfg.Certificate.ACME.Server
			if data.ACMEServer == "" {
				data.ACMEServer = "https://acme-v02.api.letsencrypt.org/directory"
			}
		}
	case config.CertificateTypeExisting:
		// The gateway uses the user's certificate. The operator still needs an
		// issuer for per-app certificates.
		data.CertificateIssuer = certificateIssuerSelfSigned
	}

	// Resolve the gateway TLS secret reference. The methods are nil-safe, so
	// they return sensible defaults when no certificate block is configured.
	data.UseExistingCertificate = cfg.Certificate != nil && cfg.Certificate.Type == config.CertificateTypeExisting
	data.GatewayTLSSecretName, data.GatewayTLSSecretNamespace = cfg.Certificate.GatewaySecretRef()
	data.GatewayTLSCrossNamespace = cfg.Certificate.IsCrossNamespaceSecret()

	// Default domain if not set
	if data.Domain == "" {
		data.Domain = "nebari.local"
	}

	// svc covers the short Service name the API server dials for webhooks,
	// svc.cluster.local the fully qualified one. The root vouches for the
	// platform domain only where it signs the gateway and per-app
	// certificates; elsewhere those are public or the user's own.
	data.RootCAPermittedDNSDomains = []string{"svc", "svc.cluster.local"}
	if data.CertificateIssuer == certificateIssuerCA {
		data.RootCAPermittedDNSDomains = append([]string{data.Domain}, data.RootCAPermittedDNSDomains...)
	}

	// External Keycloak URL - what Keycloak embeds in the iss claim of tokens.
	// Clients inside the cluster fetch JWKs via KeycloakServiceURL (in-cluster)
	// and validate the iss claim against this public URL.
	// Only set when a real domain is configured. When no domain is provided
	// (e.g. cloud deployments using a bare LoadBalancer IP), KeycloakIssuerURL
	// is left empty and KEYCLOAK_ISSUER_URL is not injected into workloads.
	//
	// NOTE: The nebari-landingpage template uses KeycloakIssuerURL to construct
	// oidcIssuerUrl for oauth2-proxy (rendered as "<KeycloakIssuerURL>/realms/<realm>").
	// If KeycloakIssuerURL is empty this collapses to a relative path like
	// "/realms/nebari", which oauth2-proxy would reject. In practice this
	// function defaults Domain to "nebari.local" (see above), so
	// KeycloakIssuerURL is always populated through normal code paths. However,
	// if bare-LB-IP deployments (cfg.Domain == "") are ever supported, the
	// template will need a guard or a separate value for the OIDC issuer URL.
	if cfg.Domain != "" {
		data.KeycloakIssuerURL = fmt.Sprintf("https://keycloak.%s%s", data.Domain, settings.KeycloakBasePath)
	}

	// Longhorn backup configuration.
	if cfg.Backups.LonghornEnabled() {
		lh := cfg.Backups.Longhorn
		data.LonghornBackupEnabled = true
		data.LonghornBackupTargetURL = lh.BackupTargetURL()
		data.LonghornBackupCredentialSecret = longhorn.BackupCredentialSecretName
		data.LonghornSnapshotCron = lh.Schedules.Snapshot.Cron
		data.LonghornSnapshotRetain = lh.Schedules.Snapshot.Retain
		data.LonghornSnapshotConcurrency = lh.Schedules.Snapshot.Concurrency
		data.LonghornBackupCron = lh.Schedules.Backup.Cron
		data.LonghornBackupRetain = lh.Schedules.Backup.Retain
		data.LonghornBackupConcurrency = lh.Schedules.Backup.Concurrency
		if lh.AllowDetached() {
			data.LonghornAllowDetached = "true"
		} else {
			data.LonghornAllowDetached = "false"
		}
	}

	return data
}

// Applications returns the list of available application names from the apps/ directory.
// Names are derived from filenames (without .yaml extension).
func Applications() ([]string, error) {
	entries, err := fs.ReadDir(templates, filepath.Join(templateDir, "apps"))
	if err != nil {
		return nil, fmt.Errorf("failed to read apps directory: %w", err)
	}

	var apps []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if !strings.HasSuffix(e.Name(), ".yaml") {
			continue
		}
		// Skip files starting with underscore (used for examples/documentation)
		if strings.HasPrefix(e.Name(), "_") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".yaml")
		apps = append(apps, name)
	}
	return apps, nil
}

// WriteApplication writes the ArgoCD Application manifest for appName to out.
// Returns an error if the application template is not found.
func WriteApplication(ctx context.Context, out io.Writer, appName string) error {
	tracer := otel.Tracer("nebari-infrastructure-core")
	_, span := tracer.Start(ctx, "argocd.WriteApplication")
	defer span.End()

	span.SetAttributes(attribute.String("application", appName))

	filename := filepath.Join(templateDir, "apps", appName+".yaml")
	content, err := templates.ReadFile(filename)
	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("template not found for application %q: %w", appName, err)
	}

	_, err = out.Write(content)
	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("failed to write application %q: %w", appName, err)
	}

	return nil
}

// WriteAll writes all application manifests by calling fn for each application.
// The fn callback receives the application name and should return an io.WriteCloser
// for that application's manifest. WriteAll will close the writer after writing.
//
// Example:
//
//	err := argocd.WriteAll(ctx, func(appName string) (io.WriteCloser, error) {
//	    return os.Create(filepath.Join(dir, appName+".yaml"))
//	})
func WriteAll(ctx context.Context, fn func(appName string) (io.WriteCloser, error)) error {
	tracer := otel.Tracer("nebari-infrastructure-core")
	ctx, span := tracer.Start(ctx, "argocd.WriteAll")
	defer span.End()

	apps, err := Applications()
	if err != nil {
		span.RecordError(err)
		return err
	}

	span.SetAttributes(attribute.Int("application_count", len(apps)))

	for _, appName := range apps {
		w, err := fn(appName)
		if err != nil {
			span.RecordError(err)
			return fmt.Errorf("failed to create writer for %q: %w", appName, err)
		}

		err = WriteApplication(ctx, w, appName)
		closeErr := w.Close()

		if err != nil {
			return err
		}
		if closeErr != nil {
			span.RecordError(closeErr)
			return fmt.Errorf("failed to close writer for %q: %w", appName, closeErr)
		}
	}

	return nil
}

// WriteAllToGit writes all templates (apps and manifests) into workDir.
// Templates are processed with Go template syntax for dynamic values.
// trustBundlePEM is the top-level CA bundle already resolved by the orchestration
// layer (empty when no bundle is configured); it is not re-read from disk here.
func WriteAllToGit(ctx context.Context, workDir string, cfg *config.NebariConfig, src repository.Source, settings cluster.InfraSettings, trustBundlePEM string) error {
	tracer := otel.Tracer("nebari-infrastructure-core")
	ctx, span := tracer.Start(ctx, "argocd.WriteAllToGit")
	defer span.End()

	data := NewTemplateData(ctx, cfg, src, settings)

	// NewTemplateData leaves the issuer empty for a certificate type it doesn't
	// know. Validate rejects those, but a direct caller may skip it, and an empty
	// issuer would render certificates that never get issued.
	if data.CertificateIssuer == "" {
		err := fmt.Errorf("no certificate issuer for certificate type %q", cfg.Certificate.Type)
		span.RecordError(err)
		return err
	}

	data.TrustBundlePEM = trustBundlePEM

	span.SetAttributes(
		attribute.String("work_dir", workDir),
		attribute.String("domain", data.Domain),
		attribute.String("git_repo_url", data.GitRepoURL),
	)

	// Walk all files in the templates directory
	err := fs.WalkDir(templates, templateDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		// Skip the root templates directory
		if path == templateDir {
			return nil
		}

		// Get the relative path from templates/
		relPath := strings.TrimPrefix(path, templateDir+"/")

		// Skip hidden files and underscore-prefixed files
		if strings.HasPrefix(d.Name(), ".") || strings.HasPrefix(d.Name(), "_") {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}

		destPath := filepath.Join(workDir, relPath)

		// Gated templates are removed (not just skipped) when their gate is
		// off, so toggling a feature off on an already-bootstrapped repo
		// deletes its manifests and lets ArgoCD prune the resources, instead
		// of leaving them orphaned in git.

		// Longhorn-only templates are gated on LonghornEnabled. The
		// securitypolicies Application targets manifests/networking/policies,
		// whose only content is the Longhorn SecurityPolicy; writing the app
		// without its manifest would create an Application with zero resources
		// (rejected by allowEmpty: false).
		if isLonghornOnlyPath(relPath) && !settings.LonghornEnabled {
			return removeStaleTemplate(relPath, destPath, d)
		}

		// Longhorn backup templates are gated on backups being enabled.
		if isBackupPath(relPath) && !data.LonghornBackupEnabled {
			return removeStaleTemplate(relPath, destPath, d)
		}

		// Certificate templates that don't apply to the configured cert source.
		if !d.IsDir() && skipCertificateTemplate(relPath, data) {
			return removeStaleTemplate(relPath, destPath, d)
		}

		if d.IsDir() {
			return os.MkdirAll(destPath, git.GitOpsDirMode)
		}

		// Read template content
		content, err := templates.ReadFile(path)
		if err != nil {
			return fmt.Errorf("failed to read template %s: %w", path, err)
		}

		// Process template
		processed, err := processTemplate(relPath, content, data)
		if err != nil {
			return fmt.Errorf("failed to process template %s: %w", path, err)
		}

		// Ensure parent directory exists
		if err := os.MkdirAll(filepath.Dir(destPath), git.GitOpsDirMode); err != nil {
			return fmt.Errorf("failed to create directory for %s: %w", destPath, err)
		}

		// Write processed content
		if err := os.WriteFile(destPath, processed, git.GitOpsFileMode); err != nil {
			return fmt.Errorf("failed to write %s: %w", destPath, err)
		}

		return nil
	})

	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("failed to write templates to git: %w", err)
	}

	return nil
}

// isBackupPath reports whether relPath is part of the Longhorn backup app or its
// rendered manifests, so it can be removed when backups are disabled.
func isBackupPath(relPath string) bool {
	return relPath == "apps/longhorn-backup.yaml" ||
		relPath == "manifests/storage/longhorn-backup" ||
		strings.HasPrefix(relPath, "manifests/storage/longhorn-backup/")
}

// valuesDirPrefix is the gitops-repo subtree that holds NIC-owned base values
// alongside user- and pack-owned overlays. removeStaleTemplate refuses to
// recursively delete anything under it.
const valuesDirPrefix = "values/"

// removeStaleTemplate deletes the previously written output of a template
// whose gate is now off, so a feature toggled from enabled to disabled has its
// files removed from the gitops repo rather than skipped-but-retained. Missing
// files are a no-op (the common case: the feature was never enabled). For
// directories it removes the tree and returns fs.SkipDir so the walk does not
// descend, EXCEPT under values/, where recursive deletion is refused and the
// walk descends instead (see below).
//
// The recursive branch is the only irreversible operation in this package, and
// under values/ it would delete user overlays that NIC does not own and cannot
// reconstruct. Rather than relying on every gate predicate to match
// values/<app>/base.yaml as a FILE and never as a directory, this refuses the
// RemoveAll branch for the values/ subtree outright: a directory there is
// descended into instead, so the per-file gate still removes base.yaml while
// overlays are left alone. A future contributor who writes the natural
// strings.HasPrefix(relPath, "values/<app>") gets correct behaviour rather
// than silent data loss.
func removeStaleTemplate(relPath, destPath string, d fs.DirEntry) error {
	if d.IsDir() {
		// The bare "values" root has no trailing slash, so the prefix test
		// alone misses it; a predicate matching the whole tree
		// (relPath == "values" || HasPrefix...) would otherwise RemoveAll
		// every app's base.yaml and every overlay in the repo.
		if relPath == "values" || strings.HasPrefix(relPath, valuesDirPrefix) {
			// Do not RemoveAll, and do not SkipDir: descending lets the
			// base.yaml file be matched and removed on its own.
			return nil
		}
		if err := os.RemoveAll(destPath); err != nil {
			return fmt.Errorf("failed to remove stale directory %s: %w", destPath, err)
		}
		return fs.SkipDir
	}
	if err := os.Remove(destPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("failed to remove stale file %s: %w", destPath, err)
	}
	return nil
}

// isLonghornOnlyPath returns true if the relative path is a template that only
// produces Longhorn resources and must be skipped entirely when Longhorn is
// disabled.
func isLonghornOnlyPath(relPath string) bool {
	return relPath == "apps/securitypolicies.yaml" ||
		strings.HasPrefix(relPath, "manifests/networking/policies")
}

const (
	gatewayCertificatePath    = "manifests/security/certificates/gateway-certificate.yaml"
	certificatesAppPath       = "apps/certificates.yaml"
	gatewayReferenceGrantPath = "manifests/networking/gateway-tls-referencegrant.yaml"
	letsencryptIssuerPath     = "manifests/security/issuers/letsencrypt-clusterissuer.yaml"
	selfSignedIssuerPath      = "manifests/security/issuers/selfsigned-clusterissuer.yaml"
	rootCACertificatePath     = "manifests/security/issuers/root-ca-certificate.yaml"
	caIssuerPath              = "manifests/security/issuers/ca-clusterissuer.yaml"
)

// skipCertificateTemplate reports whether a cert-related template should be
// omitted for the configured certificate source. The cert-manager Certificate
// (and its Argo CD Application) is only rendered for cert-manager-issued certs
// (selfsigned/letsencrypt); the ReferenceGrant is only rendered for a
// cross-namespace existing secret.
//
// The certificates Application is skipped alongside the Certificate because the
// gateway cert is the only resource in manifests/security/certificates. Leaving
// the Application would point it at an empty directory (allowEmpty: false) and
// it would report as failed. Only the ACME issuer is selected by type: it
// renders for letsencrypt alone. The internal root CA, its nebari-ca-issuer and
// the self-signed issuer (which signs the root, and the operator's per-app
// certificates on existing) render on every certificate type, so they are
// never skipped here.
func skipCertificateTemplate(relPath string, data TemplateData) bool {
	switch relPath {
	case gatewayCertificatePath, certificatesAppPath:
		return data.UseExistingCertificate
	case gatewayReferenceGrantPath:
		return !data.GatewayTLSCrossNamespace
	case letsencryptIssuerPath:
		return data.CertificateIssuer != certificateIssuerLetsEncrypt
	default:
		return false
	}
}

// templateFuncs is the single extension point for helpers available to every
// template; it is consumed only by processTemplate, not a broader public surface.
// indent and nindent mirror the common Helm helpers for embedding multi-line
// values (e.g. a PEM bundle) at a fixed YAML indentation.
var templateFuncs = template.FuncMap{
	"indent":  indentLines,
	"nindent": func(spaces int, s string) string { return "\n" + indentLines(spaces, s) },
}

// indentLines prefixes every non-empty line of s with the given number of spaces.
func indentLines(spaces int, s string) string {
	pad := strings.Repeat(" ", spaces)
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		if line == "" {
			continue
		}
		lines[i] = pad + line
	}
	return strings.Join(lines, "\n")
}

// processTemplate processes a template file with the given data.
// Only YAML files are processed as templates; other files are returned as-is.
func processTemplate(name string, content []byte, data TemplateData) ([]byte, error) {
	// Only process YAML files as templates
	if !strings.HasSuffix(name, ".yaml") {
		return content, nil
	}

	tmpl, err := template.New(name).Funcs(templateFuncs).Parse(string(content))
	if err != nil {
		return nil, fmt.Errorf("failed to parse template: %w", err)
	}

	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return nil, fmt.Errorf("failed to execute template: %w", err)
	}

	return buf.Bytes(), nil
}
