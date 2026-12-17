package existing

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nebari-dev/nebari-infrastructure-core/pkg/config"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/providers/repository"
)

// repoConfig wraps a raw existing-provider config map the way ParseConfig
// produces it from a `repository: existing:` block.
func repoConfig(raw map[string]any) *config.RepositoryConfig {
	return &config.RepositoryConfig{Providers: map[string]any{ProviderName: raw}}
}

func TestProviderName(t *testing.T) {
	if got := NewProvider().Name(); got != ProviderName {
		t.Errorf("Name() = %q, want %q", got, ProviderName)
	}
}

func TestProviderValidate(t *testing.T) {
	ctx := context.Background()
	p := NewProvider()

	t.Run("valid config", func(t *testing.T) {
		cfg := repoConfig(map[string]any{
			"url":  "git@github.com:org/repo.git",
			"auth": map[string]any{"ssh": map[string]any{"env": "GIT_SSH_KEY"}},
		})
		if err := p.Validate(ctx, "test", cfg); err != nil {
			t.Errorf("Validate() unexpected error: %v", err)
		}
	})

	t.Run("missing url", func(t *testing.T) {
		cfg := repoConfig(map[string]any{
			"auth": map[string]any{"ssh": map[string]any{"env": "GIT_SSH_KEY"}},
		})
		if err := p.Validate(ctx, "test", cfg); err == nil || !strings.Contains(err.Error(), "url is required") {
			t.Errorf("Validate() error = %v, want error containing %q", err, "url is required")
		}
	})

	t.Run("missing provider config", func(t *testing.T) {
		cfg := &config.RepositoryConfig{Providers: map[string]any{ProviderName: nil}}
		if err := p.Validate(ctx, "test", cfg); err == nil || !strings.Contains(err.Error(), "configuration is required") {
			t.Errorf("Validate() error = %v, want error containing %q", err, "configuration is required")
		}
	})
}

// isolateKnownHosts points host key lookups at a known_hosts file holding
// content, so tests never read the machine's own files.
func isolateKnownHosts(t *testing.T, content string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write known_hosts: %v", err)
	}
	t.Setenv("SSH_KNOWN_HOSTS", path)
}

func TestProviderProvision(t *testing.T) {
	ctx := context.Background()
	p := NewProvider()
	isolateKnownHosts(t, "")

	t.Run("resolves token auth and applies defaults", func(t *testing.T) {
		t.Setenv("NIC_TEST_GIT_TOKEN", "sekret-token")
		cfg := repoConfig(map[string]any{
			"url":  "https://github.com/org/repo.git",
			"auth": map[string]any{"token": map[string]any{"env": "NIC_TEST_GIT_TOKEN"}},
		})

		src, err := p.Provision(ctx, "test", cfg)
		if err != nil {
			t.Fatalf("Provision() unexpected error: %v", err)
		}
		remote, ok := src.(repository.RemoteSource)
		if !ok {
			t.Fatalf("Provision() = %T, want repository.RemoteSource", src)
		}
		if remote.URL != "https://github.com/org/repo.git" {
			t.Errorf("URL = %q, want the configured url", remote.URL)
		}
		if remote.Branch != "main" {
			t.Errorf("Branch = %q, want default %q", remote.Branch, "main")
		}
		push, ok := remote.PushAuth.(repository.TokenAuth)
		if !ok {
			t.Fatalf("PushAuth = %T, want repository.TokenAuth", remote.PushAuth)
		}
		if push.Token != "sekret-token" {
			t.Errorf("PushAuth.Token = %q, want the resolved env value", push.Token)
		}
	})

	t.Run("respects configured branch and path", func(t *testing.T) {
		t.Setenv("NIC_TEST_GIT_SSH_KEY", "key-material")
		cfg := repoConfig(map[string]any{
			"url":    "git@github.com:org/repo.git",
			"branch": "develop",
			"path":   "clusters/prod",
			"auth":   map[string]any{"ssh": map[string]any{"env": "NIC_TEST_GIT_SSH_KEY"}},
		})

		src, err := p.Provision(ctx, "test", cfg)
		if err != nil {
			t.Fatalf("Provision() unexpected error: %v", err)
		}
		remote := src.(repository.RemoteSource)
		if remote.Branch != "develop" {
			t.Errorf("Branch = %q, want %q", remote.Branch, "develop")
		}
		if remote.Path != "clusters/prod" {
			t.Errorf("Path = %q, want %q", remote.Path, "clusters/prod")
		}
		if _, ok := remote.PushAuth.(repository.SSHKeyAuth); !ok {
			t.Errorf("PushAuth = %T, want repository.SSHKeyAuth", remote.PushAuth)
		}
	})

	t.Run("ReadAuth is nil without argocd_auth and falls back to PushAuth", func(t *testing.T) {
		t.Setenv("NIC_TEST_GIT_TOKEN", "push-token")
		cfg := repoConfig(map[string]any{
			"url":  "https://github.com/org/repo.git",
			"auth": map[string]any{"token": map[string]any{"env": "NIC_TEST_GIT_TOKEN"}},
		})

		src, err := p.Provision(ctx, "test", cfg)
		if err != nil {
			t.Fatalf("Provision() unexpected error: %v", err)
		}
		remote := src.(repository.RemoteSource)
		if remote.ReadAuth != nil {
			t.Errorf("ReadAuth = %v, want nil when argocd_auth is not configured", remote.ReadAuth)
		}
		argo, ok := remote.ArgoCDAuth().(repository.TokenAuth)
		if !ok {
			t.Fatalf("ArgoCDAuth() = %T, want repository.TokenAuth", remote.ArgoCDAuth())
		}
		if argo.Token != "push-token" {
			t.Errorf("ArgoCDAuth().Token = %q, want the push credential", argo.Token)
		}
	})

	t.Run("resolves separate argocd_auth into ReadAuth", func(t *testing.T) {
		t.Setenv("NIC_TEST_GIT_SSH_KEY", "push-key")
		t.Setenv("NIC_TEST_ARGOCD_TOKEN", "read-token")
		cfg := repoConfig(map[string]any{
			"url":         "git@github.com:org/repo.git",
			"auth":        map[string]any{"ssh": map[string]any{"env": "NIC_TEST_GIT_SSH_KEY"}},
			"argocd_auth": map[string]any{"token": map[string]any{"env": "NIC_TEST_ARGOCD_TOKEN"}},
		})

		src, err := p.Provision(ctx, "test", cfg)
		if err != nil {
			t.Fatalf("Provision() unexpected error: %v", err)
		}
		remote := src.(repository.RemoteSource)
		read, ok := remote.ReadAuth.(repository.TokenAuth)
		if !ok {
			t.Fatalf("ReadAuth = %T, want repository.TokenAuth", remote.ReadAuth)
		}
		if read.Token != "read-token" {
			t.Errorf("ReadAuth.Token = %q, want the argocd credential", read.Token)
		}
		if remote.ArgoCDAuth() != remote.ReadAuth {
			t.Errorf("ArgoCDAuth() = %v, want ReadAuth", remote.ArgoCDAuth())
		}
	})

	t.Run("unresolvable push credential fails", func(t *testing.T) {
		cfg := repoConfig(map[string]any{
			"url":  "https://github.com/org/repo.git",
			"auth": map[string]any{"token": map[string]any{"env": "NIC_TEST_ENV_VAR_THAT_IS_NEVER_SET"}},
		})

		if _, err := p.Provision(ctx, "test", cfg); err == nil || !strings.Contains(err.Error(), "resolve push credentials") {
			t.Errorf("Provision() error = %v, want error containing %q", err, "resolve push credentials")
		}
	})

	t.Run("unresolvable argocd credential fails", func(t *testing.T) {
		t.Setenv("NIC_TEST_GIT_TOKEN", "push-token")
		cfg := repoConfig(map[string]any{
			"url":         "https://github.com/org/repo.git",
			"auth":        map[string]any{"token": map[string]any{"env": "NIC_TEST_GIT_TOKEN"}},
			"argocd_auth": map[string]any{"token": map[string]any{"env": "NIC_TEST_ENV_VAR_THAT_IS_NEVER_SET"}},
		})

		if _, err := p.Provision(ctx, "test", cfg); err == nil || !strings.Contains(err.Error(), "resolve argocd credentials") {
			t.Errorf("Provision() error = %v, want error containing %q", err, "resolve argocd credentials")
		}
	})

	t.Run("invalid config fails before resolution", func(t *testing.T) {
		cfg := repoConfig(map[string]any{
			"url":  "file:///tmp/gitops",
			"auth": map[string]any{"token": map[string]any{"env": "NIC_TEST_GIT_TOKEN"}},
		})

		if _, err := p.Provision(ctx, "test", cfg); err == nil || !strings.Contains(err.Error(), "use the local provider") {
			t.Errorf("Provision() error = %v, want error containing %q", err, "use the local provider")
		}
	})
}

func TestProviderProvisionKnownHosts(t *testing.T) {
	const (
		hostKey  = "git.internal.example ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAICpt4PIxeBRi7YllzbS3+RLkVNqpg9MQ51uDS7ahDZ84"
		sshURL   = "ssh://git@git.internal.example/org/repo.git"
		sshAuth  = "NIC_TEST_GIT_SSH_KEY"
		readAuth = "NIC_TEST_ARGOCD_SSH_KEY"
	)
	ssh := func(env string, insecure bool) map[string]any {
		a := map[string]any{"ssh": map[string]any{"env": env}}
		if insecure {
			a["insecure_skip_host_key_verification"] = true
		}
		return a
	}

	tests := []struct {
		name     string
		raw      map[string]any
		wantPush []string
		wantRead []string
		noRead   bool
	}{
		{
			name:     "SSH auth carries the repository host's keys",
			raw:      map[string]any{"url": sshURL, "auth": ssh(sshAuth, false)},
			wantPush: []string{hostKey},
			noRead:   true,
		},
		{
			name:     "separate Argo CD SSH credentials carry them too",
			raw:      map[string]any{"url": sshURL, "auth": ssh(sshAuth, false), "argocd_auth": ssh(readAuth, false)},
			wantPush: []string{hostKey},
			wantRead: []string{hostKey},
		},
		{
			name:   "skipping host key verification leaves them empty",
			raw:    map[string]any{"url": sshURL, "auth": ssh(sshAuth, true)},
			noRead: true,
		},
		{
			name:   "host without a known_hosts entry leaves them empty",
			raw:    map[string]any{"url": "ssh://git@other.example/org/repo.git", "auth": ssh(sshAuth, false)},
			noRead: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateKnownHosts(t, hostKey+"\n")
			t.Setenv(sshAuth, "push-key")
			t.Setenv(readAuth, "read-key")

			src, err := NewProvider().Provision(context.Background(), "test", repoConfig(tt.raw))
			if err != nil {
				t.Fatalf("Provision() unexpected error: %v", err)
			}
			remote := src.(repository.RemoteSource)

			push, ok := remote.PushAuth.(repository.SSHKeyAuth)
			if !ok {
				t.Fatalf("PushAuth = %T, want repository.SSHKeyAuth", remote.PushAuth)
			}
			if !slices.Equal(push.KnownHosts, tt.wantPush) {
				t.Errorf("PushAuth.KnownHosts = %q, want %q", push.KnownHosts, tt.wantPush)
			}
			if tt.noRead {
				if remote.ReadAuth != nil {
					t.Errorf("ReadAuth = %#v, want nil", remote.ReadAuth)
				}
				return
			}
			read, ok := remote.ReadAuth.(repository.SSHKeyAuth)
			if !ok {
				t.Fatalf("ReadAuth = %T, want repository.SSHKeyAuth", remote.ReadAuth)
			}
			if !slices.Equal(read.KnownHosts, tt.wantRead) {
				t.Errorf("ReadAuth.KnownHosts = %q, want %q", read.KnownHosts, tt.wantRead)
			}
		})
	}

	t.Run("token auth is unchanged", func(t *testing.T) {
		isolateKnownHosts(t, hostKey+"\n")
		t.Setenv("NIC_TEST_GIT_TOKEN", "t")
		src, err := NewProvider().Provision(context.Background(), "test", repoConfig(map[string]any{
			"url":  "https://git.internal.example/org/repo.git",
			"auth": map[string]any{"token": map[string]any{"env": "NIC_TEST_GIT_TOKEN"}},
		}))
		if err != nil {
			t.Fatalf("Provision() unexpected error: %v", err)
		}
		if _, ok := src.(repository.RemoteSource).PushAuth.(repository.TokenAuth); !ok {
			t.Errorf("PushAuth = %T, want repository.TokenAuth", src.(repository.RemoteSource).PushAuth)
		}
	})

	t.Run("unreadable known_hosts fails Provision", func(t *testing.T) {
		isolateKnownHosts(t, "git.internal.example ssh-ed25519 not-base64!\n")
		t.Setenv(sshAuth, "push-key")
		_, err := NewProvider().Provision(context.Background(), "test", repoConfig(map[string]any{"url": sshURL, "auth": ssh(sshAuth, false)}))
		if err == nil {
			t.Fatal("Provision() error = nil, want a known_hosts error")
		}
	})
}
