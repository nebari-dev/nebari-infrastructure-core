package dns

import "context"

// ValidateOptions configures provider validation behavior.
type ValidateOptions struct {
	// CheckCreds additionally verifies credentials and zone reachability
	// against the provider API. Leave false for offline validation (no API
	// calls, no credentials required), e.g. `nic validate` and the
	// pre-provisioning check in `nic deploy`.
	CheckCreds bool
}

// Provider defines the interface that all DNS providers must implement.
// Providers are stateless - domain and DNS config are passed to each call.
type Provider interface {
	// Name returns the DNS provider name (cloudflare, route53, azure-dns, etc.)
	Name() string

	// Validate checks that cfg is consistent with the deployment domain.
	// The offline checks always run: the provider's zone configuration must
	// be present, well-typed, and must contain domain, so the records
	// external-dns creates actually live in that zone.
	// When opts.CheckCreds is true the provider additionally verifies
	// credentials and zone reachability against its API.
	Validate(ctx context.Context, domain string, cfg map[string]any, opts ValidateOptions) error

	// ExternalDNS says where external-dns works and returns the credential
	// it needs. NIC does not create or delete DNS records itself:
	// external-dns, installed on the cluster by the add-ons chart, does. It
	// makes no call to the DNS provider's API, so it can run before any
	// infrastructure exists.
	ExternalDNS(ctx context.Context, domain string, dnsConfig map[string]any) (ExternalDNSSettings, error)
}

// ExternalDNSSettings is what external-dns needs to manage a cluster's records
// with a DNS provider.
type ExternalDNSSettings struct {
	// Provider is the name external-dns has for this DNS provider.
	Provider string
	// ZoneName is the name of the zone the records go in. external-dns works
	// in this zone only.
	ZoneName string
	// SecretName and SecretData are the Secret external-dns reads its
	// credential from. Both are empty for a provider that needs no credential in
	// the cluster, such as one that uses a workload identity.
	SecretName string
	SecretData map[string]string
}
