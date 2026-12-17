//go:build integration

package aws

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

const awsEmulatorImage = "nic-aws-emulator:test"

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
	cfg := startAWSEmulator(t)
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

// startAWSEmulator builds and starts AWS Emulator from testdata/aws-emulator
// and returns an SDK config that sends every request to it.
func startAWSEmulator(t *testing.T) aws.Config {
	t.Helper()

	if out, err := exec.Command("docker", "build", "-q", "-t", awsEmulatorImage, "testdata/aws-emulator").CombinedOutput(); err != nil {
		t.Fatalf("docker build: %v\n%s", err, out)
	}

	port := freePort(t)
	out, err := exec.Command("docker", "run", "-d", "--rm", //nolint:gosec // port from freePort, image is a constant
		"-p", fmt.Sprintf("127.0.0.1:%d:%d", port, port),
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

	// The emulator writes a new CA on every start. Wait for it, then for the
	// health route to answer over TLS signed by that CA.
	endpoint := fmt.Sprintf("https://127.0.0.1:%d", port)
	caPath := fmt.Sprintf("/home/emulator/.aws/emulator/%d/ca.pem", port)
	deadline := time.Now().Add(60 * time.Second)
	var client *http.Client
	for {
		if client == nil {
			if ca, err := exec.Command("docker", "exec", container, "cat", caPath).Output(); err == nil && len(bytes.TrimSpace(ca)) > 0 { //nolint:gosec // container ID from docker run, path built from freePort
				pool := x509.NewCertPool()
				if !pool.AppendCertsFromPEM(ca) {
					t.Fatalf("emulator CA at %s is not PEM", caPath)
				}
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

	return aws.Config{
		// The emulator serves one region per run, us-east-1 by default.
		Region:       "us-east-1",
		BaseEndpoint: aws.String(endpoint),
		HTTPClient:   client,
		// With -a off the emulator ignores the signature, but the SDK still
		// needs credentials to sign with.
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: "test", SecretAccessKey: "test"}, nil
		}),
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
