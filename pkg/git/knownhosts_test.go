package git

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	cryptossh "golang.org/x/crypto/ssh"
	xknownhosts "golang.org/x/crypto/ssh/knownhosts"
)

func newTestHostKey(t *testing.T) cryptossh.PublicKey {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	key, err := cryptossh.NewPublicKey(pub)
	if err != nil {
		t.Fatalf("convert key: %v", err)
	}
	return key
}

func keyField(key cryptossh.PublicKey) string {
	return key.Type() + " " + base64.StdEncoding.EncodeToString(key.Marshal())
}

func TestKnownHostsLines(t *testing.T) {
	plain := newTestHostKey(t)
	ported := newTestHostKey(t)
	hashed := newTestHostKey(t)
	ca := newTestHostKey(t)

	knownHosts := strings.Join([]string{
		"gitserver.example " + keyField(plain),
		"[git.example]:2222 " + keyField(ported),
		xknownhosts.HashHostname("hashed.example") + " " + keyField(hashed),
		"@cert-authority *.ca.example " + keyField(ca),
	}, "\n") + "\n"

	path := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(path, []byte(knownHosts), 0o600); err != nil {
		t.Fatalf("write known_hosts: %v", err)
	}
	t.Setenv("SSH_KNOWN_HOSTS", path)

	tests := []struct {
		name string
		url  string
		want []string
	}{
		{
			name: "ssh URL on the default port",
			url:  "ssh://git@gitserver.example/org/repo.git",
			want: []string{"gitserver.example " + keyField(plain)},
		},
		{
			name: "scp-like URL",
			url:  "git@gitserver.example:org/repo.git",
			want: []string{"gitserver.example " + keyField(plain)},
		},
		{
			name: "ssh URL on a custom port",
			url:  "ssh://git@git.example:2222/repo.git",
			want: []string{"[git.example]:2222 " + keyField(ported)},
		},
		{
			name: "hashed entry is returned with the host in clear text",
			url:  "ssh://git@hashed.example/repo.git",
			want: []string{"hashed.example " + keyField(hashed)},
		},
		{
			name: "cert-authority entries are skipped",
			url:  "ssh://git@host.ca.example/repo.git",
			want: []string{},
		},
		{
			name: "unknown host",
			url:  "ssh://git@unknown.example/repo.git",
			want: []string{},
		},
		{
			name: "https URL is not SSH",
			url:  "https://gitserver.example/org/repo.git",
			want: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := KnownHostsLines(context.Background(), tt.url)
			if err != nil {
				t.Fatalf("KnownHostsLines() error = %v", err)
			}
			if tt.want == nil {
				if got != nil {
					t.Fatalf("KnownHostsLines() = %v, want nil", got)
				}
				return
			}
			if strings.Join(got, "\n") != strings.Join(tt.want, "\n") {
				t.Errorf("KnownHostsLines() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestKnownHostsLinesNoFiles(t *testing.T) {
	t.Setenv("SSH_KNOWN_HOSTS", filepath.Join(t.TempDir(), "missing"))

	got, err := KnownHostsLines(context.Background(), "ssh://git@gitserver.example/repo.git")
	if err != nil {
		t.Fatalf("KnownHostsLines() error = %v", err)
	}
	if len(got) != 0 {
		t.Errorf("KnownHostsLines() = %v, want none", got)
	}
}
