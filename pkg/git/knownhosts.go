package git

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"

	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/skeema/knownhosts"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
)

// KnownHostsLines returns known_hosts lines for the SSH host of repoURL, read
// from the same files NIC verifies host keys against (SSH_KNOWN_HOSTS, or
// ~/.ssh/known_hosts and /etc/ssh/ssh_known_hosts). Hashed entries are
// returned with the host name in clear text, so the lines can be handed to
// another SSH client such as Argo CD's repo-server.
//
// It returns nil for non-SSH URLs, and an empty slice when no known_hosts file
// has an entry for the host. Certificate-authority entries are skipped.
func KnownHostsLines(ctx context.Context, repoURL string) ([]string, error) {
	tracer := otel.Tracer("nebari-infrastructure-core")
	_, span := tracer.Start(ctx, "git.KnownHostsLines")
	defer span.End()

	ep, err := transport.NewEndpoint(repoURL)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("parse repository URL: %w", err)
	}
	if ep.Protocol != "ssh" {
		return nil, nil
	}

	port := ep.Port
	if port == 0 {
		port = 22
	}
	hostPort := net.JoinHostPort(ep.Host, strconv.Itoa(port))
	span.SetAttributes(attribute.String("host", hostPort))

	files, err := knownHostsFiles()
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("locate known_hosts files: %w", err)
	}
	if len(files) == 0 {
		return []string{}, nil
	}

	db, err := knownhosts.NewDB(files...)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("read known_hosts files: %w", err)
	}

	lines := []string{}
	for _, key := range db.HostKeys(hostPort) {
		if key.Cert {
			continue
		}
		lines = append(lines, knownhosts.Line([]string{hostPort}, key.PublicKey))
	}
	span.SetAttributes(attribute.Int("keys", len(lines)))
	return lines, nil
}

// knownHostsFiles mirrors go-git's default known_hosts lookup, which NIC's own
// host key verification uses: SSH_KNOWN_HOSTS when set, otherwise the user and
// system files. Files that do not exist are skipped.
func knownHostsFiles() ([]string, error) {
	candidates := filepath.SplitList(os.Getenv("SSH_KNOWN_HOSTS"))
	if len(candidates) == 0 {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		candidates = []string{
			filepath.Join(home, ".ssh", "known_hosts"),
			"/etc/ssh/ssh_known_hosts",
		}
	}

	var files []string
	for _, f := range candidates {
		if _, err := os.Stat(f); err == nil { //nolint:gosec // G703: SSH_KNOWN_HOSTS or the user's own files, as go-git reads them
			files = append(files, f)
		}
	}
	return files, nil
}
