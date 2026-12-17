package existing

import (
	"fmt"

	"github.com/nebari-dev/nebari-infrastructure-core/pkg/kubeconfig"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/storage/longhorn"
)

// Config represents configuration for connecting to a pre-existing Kubernetes cluster.
type Config struct {
	// Kubeconfig is the path to the kubeconfig file.
	// Defaults to KUBECONFIG env or ~/.kube/config when empty.
	Kubeconfig string `yaml:"kubeconfig,omitempty"`

	// Context is the name of the context entry in the kubeconfig file.
	// Required — must be explicitly set to avoid accidentally deploying
	// to the wrong cluster.
	Context string `yaml:"context"`

	// StorageClass is the default Kubernetes StorageClass for persistent volumes.
	// Defaults to "standard" when empty, or to "longhorn" when Longhorn is
	// enabled below and StorageClass is left unset.
	StorageClass string `yaml:"storage_class,omitempty"`

	// LoadBalancerAnnotations are added to the Gateway's LoadBalancer Service.
	// Use this to pass cloud-specific annotations the Cloud Controller Manager may require for
	// provisioning LoadBalancers (e.g., "load-balancer.hetzner.cloud/location: ash").
	LoadBalancerAnnotations map[string]string `yaml:"load_balancer_annotations,omitempty"`

	// Longhorn opts the existing-cluster provider into installing Longhorn for
	// distributed/replicated block + RWX storage. The block is required to
	// opt-in (nil means "do not install"). Use this on bare-metal / hetzner-k3s
	// clusters that lack a managed RWX StorageClass — without it, charts that
	// need RWX (e.g. jupyterhub shared-storage for group dirs) fall back to
	// the in-cluster NFS-on-RWO workaround.
	Longhorn *longhorn.Config `yaml:"longhorn,omitempty"`

	// HTTPPort is the gateway's HTTP listener port. Defaults to 80 when empty.
	// Set this when the node's port 80 is taken (e.g. a reverse proxy on the
	// same host) and the proxy forwards public 80 to another port.
	HTTPPort int `yaml:"http_port,omitempty"`

	// HTTPSPort is the gateway's HTTPS listener port. Defaults to 443 when empty.
	HTTPSPort int `yaml:"https_port,omitempty"`

	// RedirectPort is the port placed in HTTP-to-HTTPS redirect targets,
	// i.e. the HTTPS port users reach from outside. Defaults to 443. Set
	// this only when the public HTTPS endpoint is on a non-standard port;
	// a reverse proxy in front of the cluster listening on 443 and
	// forwarding to the gateway's https_port needs no value here.
	RedirectPort int `yaml:"redirect_port,omitempty"`
}

// ValidatePorts checks the gateway port fields. Zero means "use the default"
// and is valid; out-of-range values and an http/https collision (after
// defaults are applied) are rejected.
func (c *Config) ValidatePorts() error {
	for _, p := range []struct {
		name string
		port int
	}{
		{"http_port", c.HTTPPort},
		{"https_port", c.HTTPSPort},
		{"redirect_port", c.RedirectPort},
	} {
		if p.port < 0 || p.port > 65535 {
			return fmt.Errorf("%s must be between 1 and 65535 or omitted, got %d", p.name, p.port)
		}
	}

	// Compare the resolved ports so a collision with a defaulted port is caught too.
	httpPort := c.HTTPPort
	if httpPort == 0 {
		httpPort = 80
	}
	httpsPort := c.HTTPSPort
	if httpsPort == 0 {
		httpsPort = 443
	}
	if httpPort == httpsPort {
		return fmt.Errorf("http_port and https_port must differ, both resolve to %d", httpPort)
	}
	return nil
}

const defaultStorageClass = "standard"

// GetStorageClass returns the configured storage class or the default.
// When Longhorn is enabled and StorageClass is unset, returns "longhorn"
// so downstream charts pick up the Longhorn-managed StorageClass.
func (c *Config) GetStorageClass() string {
	if c.StorageClass != "" {
		return c.StorageClass
	}
	if c.Longhorn.IsEnabled() {
		return longhorn.StorageClassName
	}
	return defaultStorageClass
}

// GetKubeconfigPath returns the configured kubeconfig path or the default
// (KUBECONFIG env → ~/.kube/config).
func (c *Config) GetKubeconfigPath() (string, error) {
	if c.Kubeconfig != "" {
		return c.Kubeconfig, nil
	}
	return kubeconfig.GetPath()
}
