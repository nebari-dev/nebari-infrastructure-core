package cloudflare

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"

	"github.com/nebari-dev/nebari-infrastructure-core/pkg/providers/dns"
)

// The Secret external-dns reads the Cloudflare API token from. The name and
// the key are also in the add-ons chart, in
// charts/nebari-addons/templates/shared/external-dns.yaml, and have to match.
const (
	externalDNSProviderName = "cloudflare"
	externalDNSSecretName   = "external-dns-cloudflare" //nolint:gosec // The name of a Secret, not a credential.
	externalDNSSecretKey    = "api-token"
)

// ExternalDNS returns what external-dns needs to manage the cluster's records
// in Cloudflare: the name of the zone, and the API token as the content of the
// Secret external-dns reads. It makes no call to Cloudflare, so it does not
// check that the token works. It fails when the token is not set.
func (p *Provider) ExternalDNS(ctx context.Context, domain string, dnsConfig map[string]any) (dns.ExternalDNSSettings, error) {
	tracer := otel.Tracer("nebari-infrastructure-core")
	_, span := tracer.Start(ctx, "cloudflare.ExternalDNS")
	defer span.End()
	span.SetAttributes(attribute.String("domain", domain))

	cfCfg, err := extractCloudflareConfig(domain, dnsConfig)
	if err != nil {
		span.RecordError(err)
		return dns.ExternalDNSSettings{}, err
	}
	span.SetAttributes(attribute.String("zone_name", cfCfg.ZoneName))

	apiToken, err := getAPIToken()
	if err != nil {
		span.RecordError(err)
		return dns.ExternalDNSSettings{}, err
	}

	return dns.ExternalDNSSettings{
		Provider:   externalDNSProviderName,
		ZoneName:   cfCfg.ZoneName,
		SecretName: externalDNSSecretName,
		SecretData: map[string]string{externalDNSSecretKey: apiToken},
	}, nil
}
