# Testing Strategy

## 12.1 Testing Levels

NIC has four testing levels today: unit, integration, deployment and user journey tests. The subsections after them (health levels, Software Pack black-box tests and pack contract conformance tests) are **proposed** and not implemented. Each is marked as proposed.

### Unit tests

- **Scope**: Pure Go packages under `pkg/` and `cmd/nic/`.
- **Runner**: `go test ./...` (or `make test` / `make test-unit`).
- **Conventions**: Table-driven tests (per [`AGENTS.md`](../../../AGENTS.md)). Interfaces are injected so concrete dependencies (AWS SDK, Helm, k8s client) can be mocked.
- **Where they run**: Every push and PR via `.github/workflows/ci.yml`, with `-race` and coverage.

### Integration tests (LocalStack)

- **Scope**: AWS provider's state-bucket lifecycle and tofu invocation, against [LocalStack](https://localstack.cloud/).
- **Runner**: `make test-integration` (testcontainers-managed LocalStack; requires Docker).
- **Build tag**: `integration`. Unit-only runs (the default and what CI runs) exclude these via the absence of `-tags=integration`.
- **Where they run**: Locally, on demand. Not currently wired into CI.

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

### Health levels (proposed)

- **Status**: Proposed. There is no shared definition of "healthy" today. Readiness is decided in two places with different rules: the deploy action's wait step, and the journey smoke test (`test_smoke.py`), which checks Argo CD Applications labelled `app.kubernetes.io/part-of=nebari-foundational`. Argo CD also has no health check for the NebariApp resource, so a NebariApp that fails to reconcile can show as Healthy ([#702](https://github.com/nebari-dev/nebari-infrastructure-core/issues/702)).
- **Proposal**: one definition per level, implemented once and reused by CI, the journeys and administrators. A level is checked only after the level below it passes, and a failure names the level that failed.
- **Source**: this proposal comes from the Nebari QA audit ("Nebari Test Strategy Part 2", December 2026). Facts below marked † come from that audit and are not verifiable from this repository, because they concern other repositories (`deploy-nebari-action`, `add-software-pack`, `nebari-operator`, the Software Packs).

| Level | Question | Pass criteria | Owner (implements the check) | Tested by | Today |
|-------|----------|---------------|------------------------------|-----------|-------|
| H0 | Does the cluster answer? | API server responds; every node is Ready | `deploy-nebari-action` | The action's wait step | Covered by the action † |
| H1 | Is the foundational software running? | Every `nebari-foundational` Application is Synced and Healthy; no pod is in CrashLoopBackOff or an image-pull error | NIC: one function shared by the deploy action and the smoke test | `test_smoke.py` | Partial: Applications are checked; the pod-state check and the shared function do not exist |
| H2 | Can users reach the platform? | The gateway serves a valid certificate for the domain; Keycloak OIDC discovery answers; the landing page returns 200 | NIC user journeys | `test_tls.py`, `test_identity.py` | Partial: certificate and Keycloak sign-in are checked; OIDC discovery is not tested explicitly; the landing page is not checked |
| H3 | Is a pack installed? | The pack's Application is Synced at the expected revision and Healthy; its NebariApp is `Ready=True` with `RoutingReady`, `TLSReady` and `AuthReady` | The `add-software-pack` action; an Argo CD health check once [#702](https://github.com/nebari-dev/nebari-infrastructure-core/issues/702) is resolved | Each pack's CI, through `add-software-pack` | Partial: the action waits for NebariApp Ready † |
| H4 | Does the pack work? | Defined by the pack, for example its main route returns 200 behind SSO | Each pack | The pack's black-box suite (see below) | Not defined by most packs |

Packs define only H4. H0–H3 come from shared code, so packs do not reimplement them.

A `nic health check` subcommand is planned, not implemented: no code exists (no `cmd/nic/health.go`, no `tests/health/`, no scheduled workflow). When it is referenced elsewhere, treat it as roadmap. If it is built, it should report against these levels.

### Software Pack black-box tests (proposed)

- **Status**: Proposed. This extends the user journey input rule above to Software Pack test suites. Most packs do not follow it today; some port-forward to services or read the Keycloak admin password †.
- **Required input**: `KUBECONFIG`. Optional: `NEBARI_TEST_USER` and `NEBARI_TEST_PASSWORD`, for shared clusters where the suite may not create users.
- **Discovered from the cluster**: the domain and the OIDC issuer URL come from `nic outputs` today. The gateway CA is not exposed by `nic outputs` yet; the code names the gateway trust anchor from [#447](https://github.com/nebari-dev/nebari-infrastructure-core/issues/447) (now closed) as the next field to add. Later, these values may also come from platform values that the pack contract proposes (see below).
- **Not allowed**: port-forwards, Keycloak admin credentials, or relying on the Keycloak Service host or admin Secrets. Test users come from a shared helper: the one the journeys already use (`nebari_journeys.keycloak`), published as a package that packs can install.
- **Portability**: the same command works in CI, on a laptop with Kind, and against a shared cluster.
- **Target CI shape for a pack**, in order, each step running only if the one before it passed:
  1. `deploy-nebari-action` creates the cluster and deploys Nebari.
  2. Shared validation of H0–H2.
  3. `add-software-pack` installs the pack at the PR commit.
  4. H3 (shared).
  5. H4 (pack-defined).
  6. The pack's black-box tests.
  7. Teardown: the action's post step destroys the cluster, even on failure.

  The pack writes only H4 and its black-box tests; everything else is shared.

### Pack contract conformance tests (proposed)

- **Status**: Proposed. Not implemented. The pack platform contract is defined in ADR-0023, proposed in [PR #781](https://github.com/nebari-dev/nebari-infrastructure-core/pull/781). **That PR is an open draft and is not merged**: the contract, its promises and their numbering may still change, and none of it is implemented functionality.
- **Proposal**: each stable promise in the contract gets a conformance test that runs on every cluster provider (`aws`, `azure`, `hetzner`, `local`, `existing`).

| What is tested | Where | Why |
|----------------|-------|-----|
| Operator mechanics: reconcile, conditions, SecurityPolicy and HTTPRoute shape, which users can and cannot access each route | `nebari-operator`'s own e2e suite (exists †) | Fast feedback on operator PRs, without NIC |
| Each promise as a pack sees it | A `pack_contract` group in the NIC user journeys | Storage, the trust bundle and the Argo CD project are provided by NIC, not the operator |
| A generic subset: the pack's Application syncs, its routes answer behind SSO | Each pack's CI, calling the subset NIC publishes | Packs reuse it instead of copying it |

The overlap between the operator e2e and the NIC journeys is intended: one tests the mechanics in isolation, the other tests the promise on a real Nebari. Existing journeys already exercise parts of what the contract proposes (`test_internal_certificates.py`, `test_storage.py`, `test_tls.py`); they will be mapped to promises once the contract is merged.

## 12.2 Test Coverage Targets

There are no enforced coverage thresholds in CI today. The Codecov upload in `.github/workflows/ci.yml` is informational only and is `continue-on-error: true`.

Coverage hygiene is enforced through review:

- New code added under `pkg/` should have unit tests, ideally table-driven.
- The interface-driven design (Go functions take interfaces, return concrete types - see [`AGENTS.md`](../../../AGENTS.md)) is what makes coverage feasible.

## 12.3 Test Infrastructure

| Need | Tool |
|------|------|
| AWS API mocking | LocalStack, managed by testcontainers (`make test-integration`) |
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
- The LocalStack integration tests are still not wired into CI; the Kind-based `Deploy & user journeys` job is the end-to-end smoke test, and since the journey suite runs there it now checks platform behaviour and not only deployment success.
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

### Software Pack release gate (proposed)

- **Status**: Proposed. No workflow exists. The release run of `deployment-tests.yml` verifies NIC and the foundational software only; nothing runs Software Packs against a new NIC release before it ships.
- **Proposal**: a workflow (working name `pack-compat.yml`) runs on each NIC release candidate. It builds a pack × provider matrix; each cell deploys with the candidate binary, installs the pack's latest release with `add-software-pack`, and runs that pack's black-box tests.
- **Precondition**: a pack can join the gate only once its black-box tests follow the input rule in 12.1, so they can be called from outside the pack's own repository.

Tiers are assigned by criteria, not by name, so new packs fit without changing this document. Packs that are not officially supported are outside the gate.

| Tier | Criteria | Runs | Blocks the release? |
|------|----------|------|---------------------|
| T1 | Officially supported, beta maturity, and designated release-critical by the maintainers | Every release candidate, on `local` and one cloud provider | Yes |
| T2 | Other officially supported packs at beta maturity | Every release candidate, on `local` only | Yes, unless the pack owner signs a waiver |
| T3 | Alpha and experimental packs | Nightly, against NIC `main` | No; failures are reported to the pack owner |

A pack changes tier when its maturity or its release-critical designation changes. Where T1 designations and T2 waiver approvals are recorded, and who approves them, is not decided yet and needs team agreement.

## 12.5 Local Development Loop

- `make build` - compile the binary
- `make test` - run unit tests
- `make test-race` - unit tests with `-race`
- `make test-coverage` - unit tests with coverage report
- `make test-integration` - integration tests against testcontainers-managed LocalStack (requires Docker)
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

**Upgrade and adoption scenarios (proposed, not automated):**

In-place upgrades (running `nic deploy` with a newer release against an existing cluster) have no automated test today.

| ID | Scenario | Expected |
|----|----------|----------|
| UP-01 | Deploy NIC N-1 (the previous minor release) with the T1 packs, write test data (a file in a user volume and a row in the pack's CloudNativePG database), then `nic deploy` with N | All Applications Healthy, packs reachable, test data kept, the same users can sign in |
| UP-02 | UP-01, then the full user journey suite and the T1 black-box tests | Same results as a fresh deployment of N |
| UP-03 | Upgrade only the operator, N-1 to N, with NIC unchanged and existing NebariApps in place | Routes, TLS and SSO unchanged: the same users can and cannot access each route before and after |
| UP-04 | Upgrade a pack from N-1 to N on the same NIC | Data kept, NebariApp Ready |
| EX-01 | `existing` provider on a cluster with no default StorageClass | `nic deploy` stops with a clear message (requires a proposed preflight check) |
| EX-02 | `existing` provider on a cluster whose CloudNativePG CRDs are outside the supported versions | A clear preflight error (requires a proposed preflight check) |

Run UP-01 and UP-02 on `local` at each release candidate first; add cloud providers once those runs are stable.

## 12.7 Future Work

- Wire integration tests into CI (likely as a separate, slower workflow with a manual trigger).
- Run the deployment tests on a schedule (nightly or weekly) in addition to releases and manual dispatch.
- Implement the `nic health check` subcommand and a paired test harness.
- Add Hetzner-specific integration tests (LocalStack analogue does not exist; may require recorded HTTP fixtures against the Hetzner Cloud API).

Proposed order for the Software Pack work (12.1, 12.4, 12.6). Step 1 is a prerequisite for the rest:

1. Agree on the health levels and the black-box input rule.
2. Bring the software pack template's CI to the target shape, so new packs start from it. This work lives in the template repository.
3. Move the T1 packs' tests to the black-box input rule.
4. Add conformance tests for the stable, already-built promises, once the pack contract ([PR #781](https://github.com/nebari-dev/nebari-infrastructure-core/pull/781), an open draft) is merged.
5. Add the release gate for T1 packs.
6. Add the upgrade tests UP-01 and UP-02.
7. Add the remaining conformance tests as each promise is built.
