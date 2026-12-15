package cloudflare

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/nebari-dev/nebari-infrastructure-core/pkg/providers/dns"
)

func TestExternalDNS(t *testing.T) {
	tests := []struct {
		name     string
		domain   string
		config   map[string]any
		envToken string
		want     dns.ExternalDNSSettings
		wantErr  string
	}{
		{
			name:     "zone name and token",
			domain:   "nebari.example.com",
			config:   map[string]any{"zone_name": "example.com"},
			envToken: "test-token",
			want: dns.ExternalDNSSettings{
				Provider:   "cloudflare",
				ZoneName:   "example.com",
				SecretName: "external-dns-cloudflare",
				SecretData: map[string]string{"api-token": "test-token"},
			},
		},
		{
			name:     "no token",
			domain:   "nebari.example.com",
			config:   map[string]any{"zone_name": "example.com"},
			envToken: "",
			wantErr:  "CLOUDFLARE_API_TOKEN",
		},
		{
			name:     "domain outside the zone",
			domain:   "nebari.other.org",
			config:   map[string]any{"zone_name": "example.com"},
			envToken: "test-token",
			wantErr:  "not within DNS zone_name",
		},
		{
			name:     "no zone name",
			domain:   "nebari.example.com",
			config:   map[string]any{},
			envToken: "test-token",
			wantErr:  "zone_name",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("CLOUDFLARE_API_TOKEN", tt.envToken)
			got, err := NewProvider().ExternalDNS(context.Background(), tt.domain, tt.config)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want one containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}
