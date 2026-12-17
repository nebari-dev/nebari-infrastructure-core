# Testing Strategy

## 12.1 Testing Levels

NIC has four testing levels today, plus one (health) that is planned but not yet implemented:

### Unit tests

- **Scope**: Pure Go packages under `pkg/` and `cmd/nic/`.
- **Runner**: `go test ./...` (or `make test` / `make test-unit`).
- **Conventions**: Table-driven tests (per [`AGENTS.md`](../../../AGENTS.md)). Interfaces are injected so concrete dependencies (AWS SDK, Helm, k8s client) can be mocked.
- **Where they run**: Every push and PR via `.github/workflows/ci.yml`, with `-race` and coverage.

### Integration tests (AWS Emulator)

- **Scope**: AWS provider's state-bucket lifecycle (STS bucket naming, create, versioning, public access block, destroy of a versioned bucket), against [AWS Emulator](https://github.com/aws/aws-emulator), and the real `Provider.Deploy` and `Provider.Destroy` up to and including tofu apply and destroy of the embedded templates for the same cluster config the real-AWS deployment test uses (`.github/fixtures/deploy/aws-config.yaml`), checking the cluster and state bucket exist after deploy and are gone after destroy. After tofu apply, Deploy and Destroy reach the cluster's Kubernetes API through NIC's kubeconfig (token from the aws CLI), but the emulator's Kubernetes API lacks what the post-apply steps need (protobuf StorageClass create, StorageClass PATCH, Secrets for Helm, CRDs, all-namespaces lists), so Deploy stops at the first EBS StorageClass write and the Helm installs are not covered; the gaps are listed in `isEmulatorKubernetesGap` in the test. The tofu test is skipped on macOS: the EKS module's tls provider must trust the emulator's CA through `SSL_CERT_FILE`, which Go ignores there.
- **Runner**: `make test-integration` (builds the emulator image from `pkg/providers/cluster/aws/testdata/aws-emulator/Dockerfile`; requires Docker, or set `AWS_EMULATOR_BIN` to an `aws-emulator` binary to run it without Docker). Upstream ships only an unversioned package, so each run uses the newest emulator.
- **Build tag**: `integration`. Unit-only runs (the default and what CI runs) exclude these via the absence of `-tags=integration`.
- **Where they run**: Locally, on demand, and in the `Integration tests (AWS Emulator)` job of `.github/workflows/ci.yml` on every push and PR.

### Deployment tests (real infrastructure)

- **Scope**: End-to-end `nic deploy` / `nic destroy` for every implemented provider: local (Kind), existing cluster (k3d on the runner), AWS, Azure, and Hetzner. Each provider job then runs the **user journey suite** against the cluster it just created (see below), so a provider is verified on what the deployed platform can *do*, not only on whether deployment succeeded.
- **Runner**: `.github/workflows/deployment-tests.yml`, which builds `nic`, then runs the [`nebari-dev/deploy-nebari-action`](https://github.com/nebari-dev/deploy-nebari-action) (pinned by commit SHA) with the per-provider configs in `.github/fixtures/deploy/`. The action deploys, waits for the platform to converge, and destroys in a post step that runs even on failure or cancellation.
- **Where they run**: On demand via `workflow_dispatch` (pick one provider or `all`) and on every published release.
- **Cost control**: One run at a time per cloud provider (concurrency groups), Let's Encrypt staging certificates, and teardown in the action's post step with the deploy step time-boxed below the job timeout so destroy always has budget. The journey step is time-boxed the same way and for the same reason.
- **Staging certificates and the journeys**: because every cloud fixture uses the Let's Encrypt *staging* endpoint, the gateway chain is real but not publicly trusted. `nebari_journeys.trust.classify_anchor` recognises that as its own state, so certificate *validity* (expiry, hostname, chain completeness, TLS version) is still asserted on these clusters and only the *public trust* assertion is skipped. See `tests/user_journeys/README.md`, "Three kinds of trust anchor".
- **Shared storage**: the Azure fixture enables `files`, so the shared-volume journey (two non-root pods on one ReadWriteMany volume) runs against Azure Files over NFS. Fixtures without a cloud-managed ReadWriteMany class skip it.

### User journey tests (end-to-end behaviour)

- **Scope**: What a user can actually do on a deployed platform, rather than whether the deployment succeeded: sign in through Keycloak, get durable and replicated storage, be admitted to (or refused from) a UI, reach the gateway over a valid TLS chain. Written as stories under `tests/user_journeys/journeys/`, on top of an assertion-free action library in `tests/user_journeys/nebari_journeys/`. Design and rationale: [ADR-0017](../../adr/0017-user-journey-tests-for-foundational-software.md).
- **Runner**: `make test-journeys` (pixi-managed Python/pytest suite; drives a browser via Playwright for the UI journeys). `make test-journeys-lib` runs the library's own unit tests, which need no cluster.
- **Input**: a kubeconfig, and nothing else. Domain, gateway address, credentials and which optional components exist are all discovered from the cluster, so the suite runs against a cluster this checkout never deployed.
- **Skips, not failures**: an absent or unsupportable component skips with a reason naming what was missing and what stays unverified. TLS is never disabled to make a journey pass.
- **Where they run**: the `Deploy & user journeys` job in `.github/workflows/ci.yml` after the platform is deployed to Kind, and every provider job in `.github/workflows/deployment-tests.yml`. Both go through the shared `.github/actions/run-user-journeys` composite action, so CI and the deployment tests cannot drift apart. The library's unit tests run in their own `Journey library tests` job on every push and PR, with no cluster involved. Playwright traces, videos and screenshots upload as artifacts on failure, with deliberately short retention.

### Health tests (planned)

- **Status**: Not implemented. A future `nic health check` subcommand and a corresponding test harness are planned but no code exists today (no `cmd/nic/health.go`, no `tests/health/`, no scheduled workflow). When referenced elsewhere, treat as roadmap.

## 12.2 Test Coverage Targets

There are no enforced coverage thresholds in CI today. The Codecov upload in `.github/workflows/ci.yml` is informational only and is `continue-on-error: true`.

Coverage hygiene is enforced through review:

- New code added under `pkg/` should have unit tests, ideally table-driven.
- The interface-driven design (Go functions take interfaces, return concrete types - see [`AGENTS.md`](../../../AGENTS.md)) is what makes coverage feasible.

## 12.3 Test Infrastructure

| Need | Tool |
|------|------|
| AWS API mocking | AWS Emulator in Docker (`make test-integration`) |
| Kubernetes object mocking | `k8s.io/client-go/kubernetes/fake` |
| Helm SDK mocking | The `Helm` interface in `pkg/helm` with fake implementations |
| Filesystem mocking | `github.com/spf13/afero` (used in `pkg/tofu` and elsewhere) |
| Local cluster for manual testing | Kind via `nic deploy -f examples/local-config.yaml` |

GCS mocking is not in scope while the GCP provider remains a stub. Azure is implemented (AKS via OpenTofu), but Azure integration-test coverage is not yet wired up; today the only integration suite is the AWS provider's (`pkg/providers/cluster/aws/integration_test.go`).

## 12.4 CI Pipeline

`.github/workflows/ci.yml` runs these jobs on every push and PR against `main` (job details live in the workflow file itself; this table describes intent so it does not rot with every YAML change):

| Job | What it does |
|------|--------------|
| `Lint` | `golangci-lint` (latest) |
| `Test` | `go mod download` + `verify`, unit tests with `-race` and coverage, informational Codecov upload (`continue-on-error: true`) |
| `Journey library tests` | `make test-journeys-lib` plus `ruff check` over `tests/user_journeys` - unit tests of the journey action library, no cluster needed |
| `Build` | `make build`, uploads the `nic` binary as a 1-day artifact |
| `Deploy & user journeys` | downloads the `Build` artifact and runs the deploy action with its built-in default config: a local Kind cluster with an auto-created GitOps repo, deployed, waited on, and destroyed on the runner; then runs `make test-journeys` against it |
| `Workflow pins & release config` | `check-action-pins.sh` (every action SHA-pinned) + goreleaser config validation |
| `Vulnerabilities` | `govulncheck` gate |

Highlights:

- Go version tracks `go.mod` via `go-version-file`.
- Unit tests run with `-race` and coverage.
- All GitHub Actions are SHA-pinned, enforced by `check-action-pins.sh`.
- A `govulncheck` gate fails the build on known vulnerabilities.
- The AWS Emulator integration tests run in CI but stop at the first Kubernetes write after tofu apply; the Kind-based `Deploy & user journeys` job is the end-to-end smoke test, and since the journey suite runs there it now checks platform behaviour and not only deployment success.
- `deployment-tests.yml` runs on `release: published` as well as on demand, so a journey failure there fails the release workflow. That is deliberate -- a platform a user cannot log in to should not ship quietly -- but it is the reason the journey step is bounded and the suite skips rather than fails on absent or unsupportable components.

Other workflows in `.github/workflows/`:

- `deployment-tests.yml` - deployment tests for all providers (see 12.1)
- `release.yml` - cuts releases via goreleaser, then fires the starter publish
- `publish-starters.yml` - publishes the starter workspaces to quay.io once the prefix.dev channel carries the release; fired by `release.yml` and retried hourly
- `starters.yml` - validates the generated starter workspaces on PRs
- `opentofu-lockfile-drift.yml` - fails PRs whose tofu lockfiles are stale or missing platform hashes
- `image-security.yml` - scans the images NIC's manifests and charts render with Trivy, nightly and on PRs that touch `pkg/`, `cmd/imagepin`, the scan script, `go.mod`/`go.sum` or the workflow; report-only, fails only when NIC can't be rendered, the inventory is empty, or an image can't be pulled or scanned
- `add-to-project.yaml` - GitHub Projects auto-add

### CI prerequisites (state outside this repository)

The deployment tests depend on setup that lives in repo settings and sibling repositories, not in this tree:

- **Scratch GitOps repository**: `nebari-dev/nic-ci-gitops`. Each provider job pushes manifests to its own branch (`local`, `aws`, `azure`, `hetzner`, `existing`) under `clusters/<project>-ci`, and `.github/actions/reset-gitops-branch` force-resets that branch to an empty commit before every run so NIC regenerates manifests from scratch instead of skipping bootstrap.
- **Repository secrets**: `NIC_CI_GITOPS_TOKEN` (Contents read/write on the scratch repo, used by every provider job) and `CLOUDFLARE_API_TOKEN` (manages records in the `nebari.dev` zone for the `*-ci.nebari.dev` test domains).
- **Environments**: `aws` (`AWS_ROLE_ARN`, assumed via OIDC, `us-west-2`), `azure` (`AZURE_CLIENT_ID`, `AZURE_TENANT_ID`, `AZURE_SUBSCRIPTION_ID`, via OIDC), `hetzner` (`HETZNER_TOKEN`). The cloud environments are where approval gates (required reviewers) belong, so that runs against real cloud accounts need a human click.
- **Certificates**: all cloud fixtures use the Let's Encrypt staging endpoint, so CI never consumes production ACME rate limits.

## 12.5 Local Development Loop

- `make build` - compile the binary
- `make test` - run unit tests
- `make test-race` - unit tests with `-race`
- `make test-coverage` - unit tests with coverage report
- `make test-integration` - integration tests against AWS Emulator in Docker (requires Docker)
- `make lint` - `golangci-lint run`
- `make check` - `fmt`, `vet`, `lint`, `test`
- `nic deploy -f examples/local-config.yaml` - end-to-end deploy onto a local Kind cluster. The local provider creates the Kind cluster (reusing it if present), then bootstraps ArgoCD and the foundational apps.
- `nic destroy -f examples/local-config.yaml` - delete the local Kind cluster

The local provider mounts the `file://` GitOps directory into every Kind node so the in-cluster ArgoCD can sync from a local filesystem. See `pkg/providers/cluster/local`.

## 12.6 What "Test Cases" Look Like

A few representative cases:

**Fresh AWS deploy (manual integration):**

- `nic deploy -f examples/aws-config.yaml`
- Expect: state bucket created, EKS cluster up with the configured `kubernetes_version` and `node_groups`, EFS volume mounted, ArgoCD running in `argocd` namespace, foundational apps syncing.
- Verify: `kubectl get nodes`, `kubectl get applications -n argocd`, the printed Argo CD and Keycloak access instructions.

**Local Kind deploy (manual):**

- `nic deploy -f examples/local-config.yaml`
- Expect: Kind cluster `my-nebari-local` (named after `project_name`) up, the gateway's Envoy service published as `NodePort` on host ports 80/443 of `127.0.0.1`, foundational apps green, the hosts-file instructions printed.

**Dry-run (any provider):**

- `nic deploy -f config.yaml --dry-run`
- Expect: no state mutation, plan output streamed.

**Adoption of an existing cluster:**

- `nic deploy -f examples/existing-config.yaml`
- Expect: no infrastructure provisioning, just the GitOps bootstrap + foundational app rollout against the kubeconfig in the config.

## 12.7 Future Work

- Wire integration tests into CI (likely as a separate, slower workflow with a manual trigger).
- Run the deployment tests on a schedule (nightly or weekly) in addition to releases and manual dispatch.
- Implement the `nic health check` subcommand and a paired test harness.
- Add Hetzner-specific integration tests (no AWS Emulator analogue exists; may require recorded HTTP fixtures against the Hetzner Cloud API).
