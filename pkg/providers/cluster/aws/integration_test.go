//go:build integration

package aws

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	ekstypes "github.com/aws/aws-sdk-go-v2/service/eks/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/nebari-dev/nebari-infrastructure-core/pkg/config"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/providers/cluster"
	"github.com/nebari-dev/nebari-infrastructure-core/pkg/status"
)

const awsEmulatorImage = "nic-aws-emulator:test"

// emulatorListenerPorts is how many ports after its own the Docker emulator
// may give to resource endpoints, such as an EKS cluster's Kubernetes API.
const emulatorListenerPorts = 10

// TODO: Rewrite integration tests to use Terraform/OpenTofu
// The previous tests used direct AWS SDK calls which have been replaced
// with Terraform for infrastructure management.

func TestIntegration_Placeholder(t *testing.T) {
	t.Skip("Integration tests need to be rewritten for Terraform-based infrastructure")
}

// TestIntegration_StateBucketLifecycle runs the state bucket create and destroy
// against AWS Emulator, which enforces S3 rules the mocks in state_test.go do
// not: DeleteBucket refuses a versioned bucket while any object version or
// delete marker is left in it.
func TestIntegration_StateBucketLifecycle(t *testing.T) {
	ctx := context.Background()
	cfg := startAWSEmulator(t).cfg
	s3Client := s3.NewFromConfig(cfg, func(o *s3.Options) { o.UsePathStyle = true })
	stsClient := sts.NewFromConfig(cfg)

	bucket, err := getStateBucketName(ctx, stsClient, cfg.Region, "nic-it")
	if err != nil {
		t.Fatalf("getStateBucketName: %v", err)
	}

	// The second call finds the bucket and leaves it as it is.
	for i := 0; i < 2; i++ {
		if err := ensureStateBucket(ctx, s3Client, cfg.Region, bucket); err != nil {
			t.Fatalf("ensureStateBucket (call %d): %v", i+1, err)
		}
	}

	versioning, err := s3Client.GetBucketVersioning(ctx, &s3.GetBucketVersioningInput{Bucket: aws.String(bucket)})
	if err != nil {
		t.Fatalf("GetBucketVersioning: %v", err)
	}
	if versioning.Status != types.BucketVersioningStatusEnabled {
		t.Errorf("versioning status = %q, want Enabled", versioning.Status)
	}

	pab, err := s3Client.GetPublicAccessBlock(ctx, &s3.GetPublicAccessBlockInput{Bucket: aws.String(bucket)})
	if err != nil {
		t.Fatalf("GetPublicAccessBlock: %v", err)
	}
	c := pab.PublicAccessBlockConfiguration
	if !aws.ToBool(c.BlockPublicAcls) || !aws.ToBool(c.BlockPublicPolicy) || !aws.ToBool(c.IgnorePublicAcls) || !aws.ToBool(c.RestrictPublicBuckets) {
		t.Errorf("public access block = %+v, want all four settings true", *c)
	}

	// Two writes and a delete leave two object versions and a delete marker.
	key := aws.String(stateKey("nic-it"))
	for _, body := range []string{"v1", "v2"} {
		if _, err := s3Client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(bucket), Key: key, Body: strings.NewReader(body)}); err != nil {
			t.Fatalf("PutObject: %v", err)
		}
	}
	if _, err := s3Client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(bucket), Key: key}); err != nil {
		t.Fatalf("DeleteObject: %v", err)
	}

	// The second call finds no bucket and does nothing.
	for i := 0; i < 2; i++ {
		if err := destroyStateBucket(ctx, s3Client, cfg.Region, bucket); err != nil {
			t.Fatalf("destroyStateBucket (call %d): %v", i+1, err)
		}
	}

	exists, err := stateBucketExists(ctx, s3Client, bucket)
	if err != nil {
		t.Fatalf("stateBucketExists: %v", err)
	}
	if exists {
		t.Errorf("bucket %q still exists after destroyStateBucket", bucket)
	}
}

// emulatorClusterConfig is the config the real-AWS deployment test deploys, so
// both tests build the same cluster.
const emulatorClusterConfig = "../../../../.github/fixtures/deploy/aws-config.yaml"

// TestIntegration_TofuApplyDestroyOnEmulator runs the real Provider.Deploy and
// Provider.Destroy against AWS Emulator: state bucket, default EBS key lookup,
// tofu init with the S3 backend, tofu apply of the embedded templates (VPC,
// IAM, EKS, node groups, pod identity) for the cluster in the real-AWS
// deployment test's config, then the full teardown.
//
// After tofu apply, Deploy talks to the cluster's Kubernetes API, which the
// emulator serves, through the kubeconfig NIC builds (its token comes from
// the aws CLI). That API lacks what the post-apply steps need, so Deploy
// stops at the first of them; see isEmulatorKubernetesGap. The test asserts
// that it got that far: a credential or connection failure fails it.
func TestIntegration_TofuApplyDestroyOnEmulator(t *testing.T) {
	if runtime.GOOS == "darwin" {
		// The EKS module's tls provider fetches the cluster's OIDC issuer, which
		// the emulator serves under its own CA. Go reads SSL_CERT_FILE on Linux
		// only, so on macOS nothing can make that provider trust the emulator.
		t.Skip("needs SSL_CERT_FILE, which Go ignores on macOS")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	nc, err := config.ParseConfig(ctx, emulatorClusterConfig)
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	awsCfg, err := extractAWSConfig(ctx, nc.Cluster)
	if err != nil {
		t.Fatalf("extractAWSConfig: %v", err)
	}

	emu := startAWSEmulator(t)
	emu.cfg.Region = awsCfg.Region
	pointAWSClientsAt(t, emu)
	p := NewProvider()

	switch err := p.Deploy(ctx, nc.ProjectName, nc.Domain, nc.Cluster, cluster.DeployOptions{}); {
	case err == nil:
		t.Errorf("Deploy succeeded, so AWS Emulator now serves what the post-apply steps need: assert what they leave in the cluster (default EBS StorageClass, AWS Load Balancer Controller and Cluster Autoscaler releases) instead of accepting an emulator gap")
	case isEmulatorKubernetesGap(err):
		t.Logf("Deploy stopped at an AWS Emulator Kubernetes API gap: %v", err)
	default:
		t.Fatalf("Deploy: %v", err)
	}

	eksClient := eks.NewFromConfig(emu.cfg)
	s3Client := s3.NewFromConfig(emu.cfg, func(o *s3.Options) { o.UsePathStyle = true })
	bucket, err := getStateBucketName(ctx, sts.NewFromConfig(emu.cfg), emu.cfg.Region, nc.ProjectName)
	if err != nil {
		t.Fatalf("getStateBucketName: %v", err)
	}

	got, err := eksClient.DescribeCluster(ctx, &eks.DescribeClusterInput{Name: aws.String(nc.ProjectName)})
	if err != nil {
		t.Fatalf("DescribeCluster after Deploy: %v", err)
	}
	if got.Cluster.Status != ekstypes.ClusterStatusActive {
		t.Errorf("cluster status = %q, want ACTIVE", got.Cluster.Status)
	}
	if _, err := s3Client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(bucket), Key: aws.String(stateKey(nc.ProjectName))}); err != nil {
		t.Errorf("tofu state object missing after Deploy: %v", err)
	}

	// Destroy's Kubernetes-side cleanup only warns when it fails, so watch its
	// status updates for the warnings and for the Gateway request, which is
	// reported only once the cluster's Kubernetes API has answered it. The
	// LoadBalancer Service sweep lists Services in all namespaces, which the
	// emulator does not serve (see emulatorNoAllNamespacesList).
	updates := make(chan status.Update, status.DefaultChannelSize)
	var destroyUpdates []status.Update
	drained := make(chan struct{})
	go func() {
		for u := range updates {
			destroyUpdates = append(destroyUpdates, u)
		}
		close(drained)
	}()
	err = p.Destroy(status.WithChannel(ctx, updates), nc.ProjectName, nc.Cluster, cluster.DestroyOptions{})
	close(updates)
	<-drained
	if err != nil {
		t.Fatalf("Destroy: %v", err)
	}
	gatewayAnswered := false
	for _, u := range destroyUpdates {
		if u.Level == status.LevelWarning && !strings.Contains(u.Message, emulatorNoAllNamespacesList) {
			t.Errorf("Destroy warned: %s", u.Message)
		}
		if u.Resource == "gateway" && u.Action == "deleting" {
			gatewayAnswered = true
		}
	}
	if !gatewayAnswered {
		t.Error("Destroy's Kubernetes cleanup got no answer from the cluster for its Gateway delete")
	}

	var notFound *ekstypes.ResourceNotFoundException
	if _, err := eksClient.DescribeCluster(ctx, &eks.DescribeClusterInput{Name: aws.String(nc.ProjectName)}); !errors.As(err, &notFound) {
		t.Errorf("DescribeCluster after Destroy: err = %v, want ResourceNotFoundException", err)
	}
	exists, err := stateBucketExists(ctx, s3Client, bucket)
	if err != nil {
		t.Fatalf("stateBucketExists: %v", err)
	}
	if exists {
		t.Errorf("state bucket %q still exists after Destroy", bucket)
	}
}

// isEmulatorKubernetesGap reports whether err is the answer of a Kubernetes
// API feature that AWS Emulator does not serve for an EKS cluster and that a
// real EKS API server does. Checked against emulator 1.0.1296, the
// post-apply steps meet these in order:
//
//   - POST /apis/storage.k8s.io/v1/storageclasses with a protobuf body, as
//     client-go sends built-in types: 400 BadRequest, 'no kind
//     "StorageClass" is registered for version "storage.k8s.io/v1"'. The same
//     object as JSON is created, and protobuf Namespaces and ConfigMaps are.
//   - PATCH of a StorageClass, which marks the default: 405 MethodNotAllowed.
//   - Secrets, where Helm stores releases: 405 MethodNotAllowed.
//   - CustomResourceDefinitions and admission webhooks, which the AWS Load
//     Balancer Controller chart installs: 404, the API groups are not served.
//
// Only the first two can be reached today. When the emulator closes one, the
// test moves on to the next. Destroy meets emulatorNoAllNamespacesList.
func isEmulatorKubernetesGap(err error) bool {
	return k8serrors.IsMethodNotSupported(err) ||
		(k8serrors.IsBadRequest(err) && strings.Contains(err.Error(), "is registered for version"))
}

// emulatorNoAllNamespacesList is AWS Emulator's 404 for GET /api/v1/services,
// the list of Services in all namespaces that Destroy's LoadBalancer sweep
// makes. Emulator 1.0.1296 serves namespaced lists only
// (/api/v1/namespaces/default/services answers) and gives the same 404 for
// /api/v1/pods and /api/v1/configmaps; a real EKS API server serves them.
const emulatorNoAllNamespacesList = "the server could not find the requested resource: /api/v1/services"

// pointAWSClientsAt sends every AWS client NIC starts (the SDK clients and
// the tofu subprocess with its AWS and tls providers) to the emulator, with
// dummy credentials and no shared config, so nothing can reach real AWS.
func pointAWSClientsAt(t *testing.T, emu awsEmulator) {
	t.Helper()
	dir := t.TempDir()
	caFile := filepath.Join(dir, "emulator-ca.pem")
	if err := os.WriteFile(caFile, emu.caPEM, 0o600); err != nil {
		t.Fatalf("write emulator CA: %v", err)
	}
	// SSL_CERT_FILE replaces the system roots, and tofu init still needs them
	// for the module and provider registries.
	var system []byte
	for _, f := range []string{"/etc/ssl/certs/ca-certificates.crt", "/etc/pki/tls/certs/ca-bundle.crt"} {
		if b, err := os.ReadFile(f); err == nil { //nolint:gosec // fixed list of system CA bundle paths
			system = b
			break
		}
	}
	if system == nil {
		t.Fatal("no system CA bundle found to extend with the emulator CA")
	}
	bundle := filepath.Join(dir, "ca-bundle.pem")
	if err := os.WriteFile(bundle, append(append(system, '\n'), emu.caPEM...), 0o600); err != nil { //nolint:gosec // path is t.TempDir() + constant
		t.Fatalf("write CA bundle: %v", err)
	}

	for k, v := range map[string]string{
		"AWS_ENDPOINT_URL":                  emu.endpoint,
		"AWS_CA_BUNDLE":                     caFile,
		"SSL_CERT_FILE":                     bundle,
		"AWS_REGION":                        emu.cfg.Region,
		"AWS_DEFAULT_REGION":                emu.cfg.Region,
		"AWS_ACCESS_KEY_ID":                 "test",
		"AWS_SECRET_ACCESS_KEY":             "test",
		"AWS_CONFIG_FILE":                   filepath.Join(dir, "no-config"),
		"AWS_SHARED_CREDENTIALS_FILE":       filepath.Join(dir, "no-credentials"),
		"AWS_EC2_METADATA_DISABLED":         "true",
		"AWS_DISABLE_HOST_PREFIX_INJECTION": "true",
	} {
		t.Setenv(k, v)
	}
	// Unset, not empty: the aws CLI that the EKS kubeconfig runs for a token
	// reads AWS_PROFILE="" as a profile named "" and exits 255.
	for _, k := range []string{"AWS_PROFILE", "AWS_DEFAULT_PROFILE", "AWS_SESSION_TOKEN"} {
		t.Setenv(k, "") // registers the restore of the original value
		if err := os.Unsetenv(k); err != nil {
			t.Fatalf("unset %s: %v", k, err)
		}
	}
}

// awsEmulator is a running AWS Emulator.
type awsEmulator struct {
	// cfg sends every SDK request to the emulator.
	cfg aws.Config
	// endpoint is its HTTPS URL, for clients configured through AWS_ENDPOINT_URL.
	endpoint string
	// caPEM is the CA the emulator generated for this run, which signs the
	// certificate of every endpoint it serves.
	caPEM []byte
}

// startAWSEmulator starts AWS Emulator with request authentication off. It
// runs the binary at $AWS_EMULATOR_BIN when set (for hosts without Docker),
// and otherwise builds and runs the image from testdata/aws-emulator.
func startAWSEmulator(t *testing.T) awsEmulator {
	t.Helper()

	port := freePort(t)
	var readCA func() ([]byte, error)
	if bin := os.Getenv("AWS_EMULATOR_BIN"); bin != "" {
		home := t.TempDir()
		var logs bytes.Buffer
		cmd := exec.Command(bin, "-p", fmt.Sprint(port), "-a", "off", "--telemetry", "off") //nolint:gosec // test-only binary path from the environment
		cmd.Env = append(os.Environ(), "HOME="+home)
		cmd.Stdout, cmd.Stderr = &logs, &logs
		if err := cmd.Start(); err != nil {
			t.Fatalf("start %s: %v", bin, err)
		}
		t.Cleanup(func() {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			if t.Failed() {
				t.Logf("emulator logs:\n%s", logs.String())
			}
		})
		readCA = func() ([]byte, error) {
			return os.ReadFile(filepath.Join(home, ".aws", "emulator", fmt.Sprint(port), "ca.pem")) //nolint:gosec // t.TempDir() + port
		}
	} else {
		if out, err := exec.Command("docker", "build", "-q", "-t", awsEmulatorImage, "testdata/aws-emulator").CombinedOutput(); err != nil {
			t.Fatalf("docker build: %v\n%s", err, out)
		}
		// The emulator serves each EKS cluster's Kubernetes API on a port of its
		// own; the listener range keeps those ports on ones Docker publishes.
		listeners := fmt.Sprintf("%d-%d", port+1, port+emulatorListenerPorts)
		out, err := exec.Command("docker", "run", "-d", "--rm", //nolint:gosec // ports from freePort, image is a constant
			"-p", fmt.Sprintf("127.0.0.1:%d:%d", port, port),
			"-p", fmt.Sprintf("127.0.0.1:%s:%s", listeners, listeners),
			"-e", "EMULATOR_LISTENER_PORT_RANGE="+listeners,
			awsEmulatorImage, "-p", fmt.Sprint(port), "-a", "off",
		).CombinedOutput()
		if err != nil {
			t.Fatalf("docker run: %v\n%s", err, out)
		}
		container := strings.TrimSpace(string(out))
		t.Cleanup(func() {
			if t.Failed() {
				logs, _ := exec.Command("docker", "logs", container).CombinedOutput() //nolint:gosec // container ID returned by docker run
				t.Logf("emulator logs:\n%s", logs)
			}
			_ = exec.Command("docker", "rm", "-f", container).Run() //nolint:gosec // container ID returned by docker run
		})
		caPath := fmt.Sprintf("/home/emulator/.aws/emulator/%d/ca.pem", port)
		readCA = func() ([]byte, error) {
			return exec.Command("docker", "exec", container, "cat", caPath).Output() //nolint:gosec // container ID from docker run, path built from freePort
		}
	}

	// The emulator writes a new CA on every start. Wait for it, then for the
	// health route to answer over TLS signed by that CA.
	endpoint := fmt.Sprintf("https://127.0.0.1:%d", port)
	deadline := time.Now().Add(60 * time.Second)
	var client *http.Client
	var caPEM []byte
	for {
		if client == nil {
			if ca, err := readCA(); err == nil && len(bytes.TrimSpace(ca)) > 0 {
				pool := x509.NewCertPool()
				if !pool.AppendCertsFromPEM(ca) {
					t.Fatalf("emulator CA is not PEM")
				}
				caPEM = ca
				client = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}
			}
		}
		if client != nil {
			if resp, err := client.Get(endpoint + "/__admin/health"); err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					break
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("emulator at %s not healthy after 60s", endpoint)
		}
		time.Sleep(500 * time.Millisecond)
	}

	return awsEmulator{
		endpoint: endpoint,
		caPEM:    caPEM,
		cfg: aws.Config{
			// Callers that need another region set it before use; use one region
			// per emulator run.
			Region:       "us-east-1",
			BaseEndpoint: aws.String(endpoint),
			HTTPClient:   client,
			// With -a off the emulator ignores the signature, but the SDK still
			// needs credentials to sign with.
			Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
				return aws.Credentials{AccessKeyID: "test", SecretAccessKey: "test"}, nil
			}),
		},
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("find free port: %v", err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}
