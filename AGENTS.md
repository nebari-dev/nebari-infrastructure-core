# AGENTS.md

Guidance for contributors and AI coding agents working in this repository.

This file follows the [AGENTS.md](https://agents.md) convention and is read by Claude Code, Codex, Cursor, Aider, Jules, and other agent tooling, as well as by humans.

## Project Overview

**Nebari Infrastructure Core (NIC)** is a standalone Go CLI that provisions Kubernetes clusters for Nebari and bootstraps foundational software on top of them.

NIC is organized around pluggable **providers**. A provider is a small Go interface with one implementation per backend; each provider is free to use whatever tool fits the backend best (OpenTofu, a vendor CLI, a Kubernetes-native installer, a REST API). The CLI never branches on provider names - it depends only on provider interfaces.

The codebase currently has three provider categories in tree:

- **Cluster providers** (`pkg/providers/cluster/`) - bring up the Kubernetes cluster
- **DNS providers** (`pkg/providers/dns/`) - manage DNS records pointing at the cluster's load balancer
- **Repository providers** (`pkg/providers/repository/`) - provision or resolve the GitOps repository that ArgoCD syncs foundational software from

More categories (certificate issuers, software installers) are planned. See **[ADR-0004: Out-of-Tree Provider Plugin Architecture](docs/adr/0004-out-of-tree-provider-plugins.md)** for the direction this is heading.


### Cluster Providers

| Provider | Backing tool | Status |
| --- | --- | --- |
| `aws` | OpenTofu, using the [`terraform-aws-eks-cluster`](https://github.com/nebari-dev/terraform-aws-eks-cluster) module with `.tf` templates embedded under `pkg/providers/cluster/aws/templates/` and driven via `terraform-exec` | Primary, in active use |
| `hetzner` | [`hetzner-k3s`](https://github.com/vitobotta/hetzner-k3s) binary; resolved via `NIC_HETZNER_K3S_PATH` / `PATH` / pinned download (checksum-verified) | Active development |
| `existing` | Bring-your-own kubeconfig context. Validates an existing context; performs no provisioning | Working |
| `local` | Kind. `nic deploy` creates the Kind cluster (reusing it if one already exists) and bootstraps it; `nic destroy` deletes it | Working |
| `azure` | OpenTofu, using the [`terraform-azurerm-aks-cluster`](https://github.com/nebari-dev/terraform-azurerm-aks-cluster) module with `.tf` templates embedded under `pkg/providers/cluster/azure/templates/` | Implemented end-to-end |
| `gcp` | Stub implementation only | Not implemented |

### DNS Providers

| Provider | Backing tool | Status |
| --- | --- | --- |
| `cloudflare` | Cloudflare API (`pkg/providers/dns/cloudflare/`) | Working |

### Core Architecture Principles

1. **Provider abstractions first.** Each pluggable category lives behind a small Go interface; CLI code depends only on interfaces.
2. **Each provider picks the right tool.** No assumption that everything goes through OpenTofu.
3. **OpenTelemetry instrumented.** Every Go function in `pkg/` (with documented exemptions below) is wrapped in trace spans.
4. **Structured logging at the app layer only.** `slog` JSON logs live in `cmd/nic`; `pkg/` libraries surface progress via the status channel, never via direct logging.
5. **GitOps for software.** ArgoCD manages everything that runs on the cluster after the cluster itself is provisioned.

## Common Development Commands

### Building

```bash
make build                    # go build -o nic ./cmd/nic
make build-all                # All platforms (linux/darwin/windows x amd64/arm64)
make install                  # go install to $GOPATH/bin
```

### Testing

```bash
make test                     # alias for test-unit
make test-unit                # go test -v -short ./...
make test-integration         # testcontainers-based, requires Docker
make test-all                 # unit + integration
make test-coverage            # coverage report
make test-race                # race detector
go test ./pkg/providers/cluster/aws -v # single package
make test-journeys-lib        # journey action library unit tests (no cluster)
make test-journeys            # user journey (e2e) tests against $KUBECONFIG
```

### Code Quality

```bash
make fmt                      # gofmt -s -w
make vet                      # go vet
make lint                     # golangci-lint run
make pre-commit               # install the pre-commit hooks
make pre-commit-run           # run the hooks across all files
```

### Container Image Scanning

```bash
make images-list              # list the images NIC's manifests and charts render, who sets each, and where (needs network for chart repos)
make images-scan              # render, inventory and scan the rendered images with Trivy, as CI does (needs trivy, jq)
./scripts/test-image-scan.sh  # offline tests for scripts/image-scan.sh (stubs trivy; needs jq). Run after changing the script
```

NIC sets the image tag of its foundational Argo CD apps in its own values (`pkg/argocd/templates/values/<app>/base.yaml`) rather than inheriting chart defaults; a few images still come from upstream (see [docs/operations/image-pins.md](docs/operations/image-pins.md)). To bump one, follow that page: images that follow their chart change together with the chart's `targetRevision`, and `TestChartAppVersionMatchesImageTag` / `TestFoundationalImages_TagPinned` in `pkg/argocd` enforce it.

### Local Kind Cluster

```bash
make build                                     # build the nic binary
./nic deploy -f examples/local-config.yaml     # create the Kind cluster + deploy Nebari
./nic destroy -f examples/local-config.yaml    # tear the Kind cluster down
```

See `docs/local-kind-development.md` for the full workflow.

### Running NIC

NIC resolves its config file in this order: `--file/-f` flag → `NIC_CONFIG_PATH` env var → `./config.yaml` (auto-discovery). See `internal/cli/config_discovery.go`.

```bash
./nic version
./nic validate -f config.yaml
./nic deploy -f config.yaml
./nic destroy -f config.yaml

# With OpenTelemetry tracing
OTEL_EXPORTER=console ./nic deploy -f config.yaml
OTEL_EXPORTER=otlp OTEL_ENDPOINT=localhost:4317 ./nic deploy -f config.yaml
```

## High-Level Architecture

### Component Structure

```
cmd/nic/                # CLI entry point - thin wrapper: .env loading, telemetry, signal handling
  └── main.go           # Calls internal/cli.Execute(ctx)

cmd/docgen/              # Standalone tool: generates docs/reference/cli/ (from internal/cli.NewRootCmd())
                          # and docs/configuration/ (from provider config structs)

cmd/imagepin/            # Dev tool: lists the images NIC's manifests and charts render (from argocd.WriteAllToGit plus
                          # every chart it renders) for scanning; not imported by nic. See make images-*

internal/
  └── cli/              # Cobra command tree; imported by cmd/nic (to run) and cmd/docgen (to introspect for docs)
      ├── root.go        # NewRootCmd() constructor, Execute(ctx), RunError
      ├── deploy.go      # Deploy command
      ├── destroy.go     # Destroy command
      ├── validate.go    # Validate command
      ├── kubeconfig.go  # Kubeconfig command
      ├── outputs.go     # Outputs command (platform entry points + bootstrap credentials)
      ├── version.go     # Version command
      └── config_discovery.go # Resolve config file path

pkg/
  ├── nic/              # Orchestration + programmatic entrypoint; internal/cli is a thin wrapper over this
  │   ├── client.go     # Client construction + default provider registry
  │   ├── deploy.go     # Deploy orchestration (provider -> argocd -> dns -> endpoint)
  │   ├── destroy.go    # Destroy orchestration
  │   ├── validate.go   # Validate orchestration
  │   ├── kubeconfig.go # Kubeconfig retrieval
  │   ├── outputs.go    # Platform outputs resolution (secrets + gateway address)
  │   └── status.go     # status.Update -> slog translation (StartSlogHandler)
  ├── providers/        # Provider interfaces + implementations, one directory per category
  │   ├── cluster/      # Provider interface, InfraSettings, DeployOptions (provider.go)
  │   │   ├── aws/      # OpenTofu-backed; templates/ holds embedded .tf files
  │   │   ├── azure/    # OpenTofu-backed (terraform-azurerm-aks-cluster); embedded templates/
  │   │   ├── hetzner/  # hetzner-k3s-backed; downloads + caches the binary
  │   │   ├── existing/ # Bring-your-own kubeconfig
  │   │   ├── local/    # Kind-backed local clusters
  │   │   └── gcp/      # Stub
  │   ├── dns/          # DNSProvider interface (provider.go)
  │   │   └── cloudflare/ # Cloudflare API implementation
  │   └── repository/   # Repository provider interface + sealed Source/Auth contract (provider.go)
  │       ├── existing/ # Pre-existing remote repository (https or ssh)
  │       └── local/    # Directory on disk for local/dev clusters
  ├── registry/         # Unified registry holding cluster, DNS, and repository providers
  ├── storage/          # Cluster-agnostic storage installers
  │   ├── longhorn/     # Helm-based Longhorn install/uninstall, shared across providers
  │   └── storageclass/ # Provider-agnostic default-StorageClass helpers (EnsureSoleDefault, MarkDefaultIfNone)
  ├── tofu/             # terraform-exec wrapper (used by the AWS and Azure cluster providers)
  ├── argocd/           # ArgoCD bootstrap and foundational-apps templating
  ├── config/           # YAML config parsing/validation
  ├── git/              # Git client used to operate on the GitOps repository
  ├── helm/             # Helm helpers
  ├── kubeconfig/       # Kubeconfig file helpers
  ├── endpoint/         # Post-deploy LB endpoint discovery + DNS hints
  ├── status/           # In-process status channel (pkg -> cmd seam)
  └── telemetry/        # OpenTelemetry tracer setup
```

### The Cluster `Provider` Interface

`pkg/providers/cluster/provider.go` is the single seam between `cmd/nic` and any cluster-specific code:

```go
type Provider interface {
    Name() string
    Validate(ctx, projectName, *config.ClusterConfig) error
    Deploy(ctx, projectName, domain string, *config.ClusterConfig, DeployOptions) error
    Destroy(ctx, projectName, *config.ClusterConfig, DestroyOptions) error
    GetKubeconfig(ctx, projectName, *config.ClusterConfig) ([]byte, error)
    Summary(*config.ClusterConfig) map[string]string
    InfraSettings(*config.ClusterConfig) InfraSettings
}
```

`InfraSettings` describes Kubernetes-level capabilities the rest of NIC needs to know about. Current fields: `StorageClass`, `GatewayHostAddress`, `LoadBalancerAnnotations`, `KeycloakBasePath`, `HTTPSPort`, `RWXStorageClass`, `SupportsLocalGitOps`, `LonghornEnabled`.

Cluster-shaped branching anywhere outside the cluster provider package itself **must** go through `InfraSettings` - never `cfg.Cluster.ProviderName() == "..."` switches in CLI or library code. The same pattern is followed by `dnsprovider.DNSProvider`, and is intended to scale to certificate, git hosting, and installer categories.

### The `DNSProvider` Interface

`pkg/providers/dns/provider.go`:

```go
type DNSProvider interface {
    Name() string
    ProvisionRecords(ctx, domain string, dnsConfig map[string]any, lbEndpoint string) error
    DestroyRecords(ctx, domain string, dnsConfig map[string]any) error
}
```

DNS providers are stateless - domain and config are passed to each call. `cloudflare` is the only implementation today.

### The Provider Registry

`pkg/registry/registry.go` holds all provider categories behind one thread-safe struct:

```go
type Registry struct {
    ClusterProviders    *ProviderList[cluster.Provider]
    DNSProviders        *ProviderList[dns.Provider]
    RepositoryProviders *ProviderList[repository.Provider]
}
```

CLI commands resolve providers through the registry; config validation pulls the lists of valid names from it. New categories will be added the same way.

### Execution Flow (AWS example)

```
nic deploy -> nic.Client.Deploy (pkg/nic) orchestrates:
  -> cluster provider aws.Deploy
                -> pkg/tofu.Setup(embeddedTemplates, tfvars)
                -> tfexec.Init/Plan/Apply
                -> outputs (kubeconfig, VPC, EFS, ...)
                -> post-apply addons: AWS Load Balancer Controller,
                   Cluster Autoscaler (if enabled), Longhorn (if enabled)
  -> pkg/argocd.Bootstrap(kubeconfig, InfraSettings)
  -> (if DNS configured) dnsprovider.ProvisionRecords
  -> pkg/endpoint discovers LB and prints DNS records
```

### Execution Flow (Hetzner example)

```
nic deploy -> nic.Client.Deploy (pkg/nic) orchestrates:
  -> cluster provider hetzner.Deploy
                -> ensure hetzner-k3s binary in cache (download + SHA256 verify)
                -> generate cluster.yaml
                -> exec hetzner-k3s create -c cluster.yaml
                -> kubeconfig written
  -> pkg/argocd.Bootstrap(kubeconfig, InfraSettings{StorageClass: ..., LoadBalancerAnnotations: ...})
  -> dnsprovider.ProvisionRecords
  -> pkg/endpoint discovers LB and prints DNS records
```

### Configuration Architecture

```go
// pkg/config/config.go
type NebariConfig struct {
    ProjectName   string             `yaml:"project_name"`
    Domain        string             `yaml:"domain,omitempty"`
    Cluster       *ClusterConfig     `yaml:"cluster,omitempty"`
    DNS           *DNSConfig         `yaml:"dns,omitempty"`
    Repository    *RepositoryConfig  `yaml:"repository,omitempty"`
    Certificate   *CertificateConfig `yaml:"certificate,omitempty"`
}
```

Provider blocks nest under their category with the provider name as the map key:

```yaml
cluster:
  aws:
    region: us-west-2
    kubernetes_version: "1.34"
    # ...

dns:
  cloudflare:
    zone_name: example.com
```

The `config` package does **not** know about provider-specific fields. Each provider unmarshals its own slice of `ProviderConfig` into a typed struct (e.g., `pkg/providers/cluster/aws/config.go`, `pkg/providers/cluster/hetzner/config.go`).

See `examples/` for full configs: `aws-config.yaml`, `aws-config-with-dns.yaml`, `azure-config.yaml`, `hetzner-config.yaml`, `local-config.yaml`, `existing-config.yaml`.

### State Management

State backends are provider-defined.

- **AWS:** standard Terraform remote state. The AWS provider's templates set up the backend; see `pkg/providers/cluster/aws/state.go` and `templates/backend.tf`.
- **Azure:** Terraform remote state in an Azure Storage Account backend; see `pkg/providers/cluster/azure/state.go`, `state_backend.go`, and `templates/backend.tf`.
- **Hetzner:** `hetzner-k3s` writes its own state file plus a kubeconfig.
- **Existing / local:** no state of their own - they consume an external kubeconfig.

### Secrets Management

**Critical:** Secrets are NEVER stored in `config.yaml`.

- Create `.env` for local development (gitignored).
- Copy from `.env.example` template.
- Automatically loaded by `godotenv` in `cmd/nic/main.go`.

```bash
AWS_ACCESS_KEY_ID=your_key_here
AWS_SECRET_ACCESS_KEY=your_secret_here
HCLOUD_TOKEN=your_hetzner_token
CLOUDFLARE_API_TOKEN=your_token_here
GIT_SSH_PRIVATE_KEY=...
```

### OpenTelemetry Instrumentation

**All new Go functions in `pkg/` must follow this pattern:**

```go
func SomeFunction(ctx context.Context, ...) error {
    tracer := otel.Tracer("nebari-infrastructure-core")
    ctx, span := tracer.Start(ctx, "package.FunctionName")
    defer span.End()

    span.SetAttributes(attribute.String("key", "value"))

    if err != nil {
        span.RecordError(err)
        return err
    }
    return nil
}
```

**Environment variables (`pkg/telemetry/telemetry.go`):**
- `OTEL_EXPORTER`: `none` (default), `console`, `otlp`, or `both`
- `OTEL_ENDPOINT`: OTLP endpoint (default: `localhost:4317`)

**Exemptions:**
- `pkg/status` is the in-process status channel. Per-line writers and helpers there are intentionally not span-instrumented; spans at that granularity would dwarf the operations they describe.
- Inside `pkg/config`, the ctx-less validation helpers (e.g. `CheckPlaceholders` and its YAML-node walk, the `Validate` family, the trust-bundle readers) take no `context.Context`; wrapping them in spans would add a tracing dependency to leaf validation for no observability gain, and the few that touch disk do so on a local file already named in the surrounding span. The instrumented parse entrypoints (`ParseConfig`, `UnmarshalProviderConfig`) already carry the config-loading spans.
- Inside `pkg/tofu`, the byte/line-level helpers (`streamThroughStatus`, `jsonLineMapper`, `mapStatusLevel`, the `status.Writer` methods) are similarly exempt. Operation-granularity wrapper methods on `TerraformExecutor` (`Init`, `Plan`, `Apply`, `Destroy`, `Output`) should still be span-instrumented; this is tracked as outstanding work.
- Inside `pkg/providers`, the ctx-less config validators a provider's `Validate` calls (e.g. `validateTaints`, `validateKMSKeyARNs` and `validateNodeGroupAvailabilityZones` in the AWS provider) are exempt for the same reason. They do no I/O, and `Validate` records the error they return on its own span.
- New code in any other `pkg/` package must be instrumented as described above.

### Logging Convention

**Application layer only:**
- Use `slog.Info()` / `slog.Error()` in `cmd/nic/` commands.
- Do **not** log in `pkg/` library code; emit spans and status updates instead.

**Inside a `RunE`, do not `slog.Error` an error you also return**. Record it on the span (`span.RecordError(err)`) and return it (wrapped where useful); `main()` logs returned errors exactly once, so logging *and* returning duplicates the report (see #326).

**The status channel is the seam.** `pkg/` code surfaces user-visible progress by sending `status.Update`s through the channel attached to ctx (see `pkg/status`). Translation of updates into slog records lives in `pkg/nic/status.go` (`SlogHandler` / `StartSlogHandler`); `cmd/nic` wires it up via `nic.StartSlogHandler`, and the application layer (`cmd/nic` and the `internal/cli` handlers) is the only place that emits logs, never `pkg/`. When wrapping a subprocess that emits structured output (e.g. `tofu -json`, `hetzner-k3s`), use `status.NewWriter` with a `LineMapper` that produces one `Update` per line; the full structured event should ride through as `Update.Metadata[status.MetadataKeyPayload]` so handlers can decode any sub-field without the producer enumerating them.

## Key Development Patterns

### Adding a New Cluster Provider

1. Create `pkg/providers/cluster/<name>/`.
2. Implement the `Provider` interface (`Name`, `Validate`, `Deploy`, `Destroy`, `GetKubeconfig`, `Summary`, `InfraSettings`).
3. Choose the right backing tool. Embed templates with `//go:embed` if you need files (see `pkg/providers/cluster/aws/templates/`).
4. Register the provider with the `registry.Registry` built in `pkg/nic/registry.go`.
5. Populate `InfraSettings` so `pkg/argocd` and the CLI can configure software without knowing about your provider. Add new fields to `InfraSettings` (not provider-name switches) if you need to express a new capability.
6. Add an `examples/<name>-config.yaml`.
7. Cover the provider with table-driven unit tests; integration tests gated on credentials.
8. Wire the provider into the deployment tests (the job runs the user journey suite against the new cluster automatically via `.github/actions/run-user-journeys`, so the provider is verified on behaviour and not just on deploy success): a `.github/fixtures/deploy/<name>-config.yaml` (validated by `TestExampleConfigsValidate`), a job in `.github/workflows/deployment-tests.yml` (plus its `workflow_dispatch` provider option, `if:` condition, a `concurrency: group: deploy-test-<name>` block so overlapping runs cannot wipe the gitops branch under each other, and a Deploy-step `timeout-minutes` set below the job timeout so teardown always has budget), and an `environment:` with credentials if the provider needs real cloud access. The `<name>` branch in the `nic-ci-gitops` scratch repo is created automatically by `reset-gitops-branch` on first run.
9. Update the deployment-tests section in `docs/design-doc/operations/12-testing-strategy.md` (the §12.1 scope/runner bullets and the CI-prerequisites list).
10. If the provider changes anything a user journey observes (gateway address discovery, storage class, TLS issuance), run `make test-journeys` against a real cluster of that provider before claiming it works; the journey suite needs only a kubeconfig.

### Adding a New DNS Provider

1. Create `pkg/providers/dns/<name>/`.
2. Implement the `DNSProvider` interface (`Name`, `ProvisionRecords`, `DestroyRecords`).
3. Register with the `registry.Registry`.
4. Add to `examples/` (e.g., update `aws-config-with-dns.yaml`).

### Adding a New Repository Provider

1. Create `pkg/providers/repository/<name>/`.
2. Implement the `Provider` interface (`Name`, `Validate`, `Provision`). `Provision` returns a `Source`: `RemoteSource` for a repository reached over the network, `LocalSource` for a directory on disk (only usable with cluster providers whose `InfraSettings` set `SupportsLocalGitOps`).
3. Keep `Validate` offline and side-effect free: it runs from `nic validate` and dry-run deploys, before any infrastructure exists. Resolve credentials from environment variables only inside `Provision`. The config carries env-var names, never secret values.
4. Register with the `registry.Registry` in `pkg/nic/registry.go`, exporting a `ProviderName` constant as the registry key.
5. Update `examples/` configs with the new `repository:` provider block.
6. Cover the provider with table-driven unit tests (see `pkg/providers/repository/existing/` for the pattern).

### Adding a New Configuration Field

1. Decide whether the field is generic (top-level on `NebariConfig`) or provider-specific (decoded by the provider from `ProviderConfig()`).
2. If generic, add it to `pkg/config/config.go` with a `yaml` tag and validation.
3. If provider-specific, decode it inside the provider's `config.go` (use `config.UnmarshalProviderConfig`).
4. Plumb it through to the backing tool.
5. Update example configs in `examples/`.
6. Add tests.

**Placeholder sentinel.** NIC reserves the literal, case-sensitive token `CHANGEME` as an "unfilled value" marker. `config.CheckPlaceholders` walks the parsed YAML node tree (not the Go struct) and rejects any scalar value *or mapping key* whose text *contains* `CHANGEME` (including nested provider blocks, lists, `|`/`>` block scalars, and map keys such as `node_groups: { CHANGEME: … }`), reporting every offending field in one pass. YAML comments are never scanned, though a `#` line inside a block scalar is content and is. The check runs at `validate` and `deploy` only — it is deliberately not part of `NebariConfig.Validate`, so `destroy`/`kubeconfig` are not gated on it. Starter and example configs that must be edited before deploy should use this exact token; example configs meant to validate as-is must avoid it (use descriptive-but-valid values like `nebari.example.com`). See `docs/operations/config-placeholders.md`.

### Error Handling Convention

```go
if err != nil {
    span.RecordError(err)
    // slog only at cmd/nic layer
    return fmt.Errorf("descriptive context: %w", err)
}
```

### Destroy Error Contract

`--force` controls whether a failed step stops the teardown. When adding a step to a provider's `Destroy`, pick one of three behaviors deliberately:

1. A step failure **before or during teardown** aborts the destroy unless `Force` is set. With `Force`, it is warned, appended to the accumulated error slice, and returned via `errors.Join` at the end of `Destroy`.
2. A failure in a **post-teardown sweep** (the cluster is already gone, there is nothing left to abort) always accumulates and joins, whether force is set or not.
3. Warn-and-continue without accumulating is reserved for steps that must never fail teardown and cannot leak billable resources (DNS cleanup, GPU-operator uninstall, retained-backup handling, the Azure orphan report). Each such step carries a comment explaining why.

Either way, a failure that can leave resources behind must surface in the exit code: `pkg/nic.Destroy` re-wraps the provider error with `%w` and emits `LevelWarning` instead of `LevelSuccess`, so a partial teardown never looks clean (#534).

### Release Installer (`scripts/install.sh`)

`scripts/install.sh` is a **published entry point**, not an internal helper: the
README documents `curl ... /main/scripts/install.sh | sh`, pinned to `main`. Do
not rename or move it, and do not merge a `main` that leaves it broken, or every
in-flight one-liner breaks — there is no release gate between a squash-merge and
every user running it. It is POSIX `sh` (not `bash`) because it is piped into
arbitrary shells.

It hand-reimplements facts from `.goreleaser.yml` and the release workflow that
`goreleaser check` does not cross-check: the project name, the archive name
template and format, the `amd64` -> `x86_64` rename, the checksum filename, the
signature bundle suffix, the per-major cosign floor (also stated in
`docs/operations/verifying-releases.md` and `README.md`), and the release
workflow filename baked into its cosign identity. Changing either side without
the other is caught by `scripts/check-installer-contract.sh`. The check greps
source text, so it catches renames and reorderings but not a deletion that
leaves the string behind in a comment — read the non-coverage list at the top of
that script before relying on it.

`scripts/test-installer.sh` covers the behaviour rather than the contract: it
sources `install.sh` with `NIC_INSTALL_SH_SOURCE_ONLY=1`, stubs `fetch`/`cosign`/
`gh`/`uname`, and asserts the authenticity decision table — which outcomes
install and which abort — plus the cosign floor, the arch mapping and the
parsing of `NIC_REQUIRE_SIGNATURE` and `NIC_EXPECTED_SHA256`. Both scripts run
in the **`Test`** job because it is merge-blocking; a check that cannot stop a
merge cannot back the promise above. The suite is offline, so it does not verify
a real install or real cosign behaviour, and its `-n` parse checks cannot see
bashisms (`[[` is a valid command name under dash). Add a case there when you
change what the installer accepts.

Authenticity handling has one rule worth keeping straight: the installer
degrades to checksum-only **only** when no capable verifier is on the host (no
cosign at the floor, no logged-in `gh` that has `gh attestation`), and
`NIC_REQUIRE_SIGNATURE=1` turns even that into a stop. Once a verifier is present
nothing degrades, for any tag: a missing, unfetchable or failing signature is
fatal. Both verifiers pin the same exact certificate identity, the release
workflow at `refs/tags/<tag>`. Never relax either to a workflow-only or regexp
match (`gh`'s `--signer-workflow` is one): without the ref, an older signed
release served under a newer tag verifies. That includes releases below
`SIGNING_SINCE`, because "this release predates signing" is exactly what a
forged release marked latest would claim; those install only against a digest
the user pins with `NIC_EXPECTED_SHA256`.

The same reasoning governs the failure *messages*, which is subtler and has
regressed before. `NIC_EXPECTED_SHA256` is offered only where its premise holds —
the release predates signing, or a fetch failed — and never where the server
answered and the signature is absent or does not verify, or where `gh` finds no
attestation (it cannot tell that apart from a substituted archive). A user
following the advice there would copy the digest from the same release's
`checksums.txt` and install the attacker's binary. `scripts/test-installer.sh`
asserts this message by message.

cosign verifies offline against a Sigstore trust root pinned by digest
(`TRUSTED_ROOT_SHA256`) and served from `scripts/trusted-roots/<digest>.json` on
`main`. The files there are **content-addressed: never edit or delete one**, or
installers already saved by users stop working; to update the root, add a new
file and move the pin. Update it when Sigstore rotates a key that the release
workflow's signer uses, since a release signed under a key the pinned root lacks
fails verification for every cosign user, with a message that reads as tampering.
The `check-installer` job in `release.yml` installs each new release with main's
installer and a signature required, so a rotation shows up there as a failed
release run before users report it. Take the new root from cosign's TUF-verified cache (`cosign initialize`, then
`~/.sigstore/root/tuf-repo-cdn.sigstore.dev/targets/trusted_root.json`), not from
an unauthenticated download.

## Testing Strategy

### Unit Tests
- Use **table-driven tests** for Go unit tests.
- Functions should accept interfaces and return concrete types where possible (improves mockability).
- **Never disable tests to get them passing** - fix the underlying issue.

### Integration Tests
- `make test-integration` runs the AWS provider's integration tests (build tag `integration`) using [testcontainers](https://golang.testcontainers.org/); requires Docker.

### User Journey Tests (end-to-end)
- `tests/user_journeys/` is a pixi-managed Python/pytest suite that verifies what a user can DO on a deployed platform (sign in through Keycloak, get durable storage, be admitted to or refused from a UI, reach the gateway over a valid TLS chain), as opposed to whether `nic deploy` succeeded. See [ADR-0017](docs/adr/0017-user-journey-tests-for-foundational-software.md) and `tests/user_journeys/README.md`.
- A kubeconfig is the only required input; everything else is discovered from the cluster, so the suite runs against clusters this checkout never deployed.
- `make test-journeys-lib` runs the action library's own unit tests and needs no cluster. It gates every PR via the `Journey library tests` CI job, so add tests there for anything added under `tests/user_journeys/nebari_journeys/`.
- `make test-journeys` needs a live cluster in `$KUBECONFIG`. CI runs it in the `Deploy & user journeys` job, and every provider job in `deployment-tests.yml` runs it too, both through `.github/actions/run-user-journeys`.
- Constants the suite mirrors from Go or from manifest templates are pinned by `pkg/argocd/python_constants_test.go`. Adding one to `tests/user_journeys/nebari_journeys/constants.py` without enrolling it there fails that test on purpose.
- **Never disable TLS verification** in this suite (no `verify=False`, no `ignore_https_errors`). A self-signed cluster is handled by deriving the anchor from the gateway's own secret and pinning Chromium to its SPKI hash.

### Provider Tests (real cloud)
- Deploy against real cloud APIs only on significant changes. Expensive - run sparingly.

## Important Conventions

### Abstraction Boundaries

**Critical:** Code must respect package boundaries.

- **CLI commands (`cmd/nic/`)** depend only on provider interfaces (`cluster.Provider`, `dns.Provider`, `repository.Provider`), never on specific implementations.
- **Provider implementations** do not import each other - they are independent.
- **Config package** does not know about provider-specific types - it uses `map[string]any` with per-provider runtime unmarshaling.
- Provider-specific types belong in their respective packages (e.g., `pkg/providers/cluster/aws/config.go`).
- **Cluster-shaped capabilities flow through `InfraSettings`.** When the CLI or `pkg/argocd` needs to branch on a cluster-provider-specific capability (host-port gateway publishing, Keycloak context path, HTTPS port, local GitOps support, etc.), add a field to `InfraSettings` and set it in each provider's `InfraSettings()` method. Do not introduce `cfg.Cluster.ProviderName() == "..."` switches in CLI or library code - those become architectural debt that make adding a new provider require changes across the codebase. Existing examples: `GatewayHostAddress`, `StorageClass`, `KeycloakBasePath`, `HTTPSPort`, `RWXStorageClass`, `LoadBalancerAnnotations`, `SupportsLocalGitOps`.

**Why this matters:**
- Adding a new provider should not require changes to CLI commands or the config package.
- Follows the Open/Closed Principle: open for extension, closed for modification.
- Makes testing easier - the CLI can be tested with mock providers.
- Prevents circular dependencies.
- The same pattern scales to DNS, certificate, git, and installer categories (see ADR-0004).

**Code smell:** A switch statement on cluster provider names in CLI code means you've crossed the abstraction boundary. Add a method to the interface or a field to `InfraSettings` instead.

References:
- [Clean Architecture - Uncle Bob](https://blog.cleancoder.com/uncle-bob/2012/08/13/the-clean-architecture.html)
- [Package Oriented Design - William Kennedy](https://www.ardanlabs.com/blog/2017/02/package-oriented-design.html)

### Thread Safety
- Infrastructure operations are serialized per cluster provider (Terraform handles locking; `hetzner-k3s` is single-shot).
- NIC itself is single-threaded for infrastructure operations.

### Context Propagation
- Always pass `ctx` through the call chain.
- Use `ctx` for OpenTelemetry span creation.
- Respect `ctx` cancellation signals.

### Idempotency
- The AWS provider relies on OpenTofu state comparison; running `nic deploy` twice on AWS with the same config shows no changes in the plan.
- Other providers handle idempotency per their backing tool's semantics.

### Pack Platform Contract

[ADR-0023](docs/adr/0023-pack-platform-contract.md) (Proposed) defines what the Nebari platform promises to software packs. The reference is [`docs/pack-contract/`](docs/pack-contract/README.md): one page per promise (P1-P18; P8 is unused), the provided-not-promised, not-yet and do-not-rely-on lists, and the policy pages under `docs/pack-contract/policy/`. Packs rely on it, so treat it as a public interface, not as notes. What NIC itself promises about the clusters it builds, such as the `nebari-apps` Argo CD project, is the separate [NIC contract](docs/nic-contract/README.md); check it the same way before changing those. CI does not check the NIC contract's pages yet.

**Before changing anything packs depend on**, check whether a promise page covers it. That includes NebariApp behavior, storage classes, the NebariApp `database` field, the Keycloak groups claim, the trust bundle, the internal CA issuer, telemetry, the platform values under `global.nebari`, and the names on the do-not-rely-on list. If a change would alter what a page says packs may rely on, stop and say so: under the [compatibility policy](docs/pack-contract/policy/compatibility.md) a stable promise in force (built, with its conformance test passing) does not change incompatibly except for the listed exceptions, and the [proposals policy](docs/pack-contract/policy/proposals.md) requires a platform RFD for any change to a stable page's Promise, Level, Interface, may-rely or must-not-rely text. Experimental promises carry no stability guarantee and may change or be removed without notice through an ordinary pull request.

**CI enforces the contract's rules.** Each promise page starts with YAML front matter (`promise`, `level`, `state`, `built`, `conformance_test`, `bound_to`, `renewals`, `deprecated`, `changes`), and `internal/packcontract` checks it on every `go test ./...` (see [How CI enforces these rules](docs/pack-contract/policy/proposals.md#how-ci-enforces-these-rules)). When `TestRepositoryPackContract` fails, fix the page or the record it names. Never edit the test, or a hash, to make it pass: a changed hash means the promise text changed, and that needs a new `changes` entry. The one exception is the founding record while ADR-0023 is Proposed: the contract is still being drafted, so a page's founding `hash` is updated along with its text until the ADR is accepted. After that, every change gets its own entry (with `date`, `kind`, the `hash` the test prints, an `rfd` link for stable promises and graduations, and an `exception` for an incompatible change to a built stable promise).

**Keep the contract current as work lands.** Every pull request that builds, fixes or changes part of a promise updates the contract docs in the same pull request:

- **State.** Move the promise's state (`planned` -> `partly built` -> `built`) in its front matter, rewrite its State paragraph to say what exists and what is still missing, and update the same row in the promise tables in [`docs/pack-contract/README.md`](docs/pack-contract/README.md) and in ADR-0023. CI fails if the four disagree. When an experimental promise becomes `built`, set `built:` to that date; it starts the 18-month graduation clock, and CI fails once the clock runs out unless the promise has graduated, been renewed by RFD (`renewals`) or been deprecated (`deprecated`).
- **Tracking issues.** Replace "Tracking issue: to be filed when the contract is accepted" with the issue link once it exists.
- **Known problems.** When one of the pre-1.0 problems listed in the README is fixed, remove it from that list and from the promise page, and name the regression test that guards it.
- **Conformance.** When a promise gets its test under `tests/user_journeys/journeys/pack_contract/`, set `conformance_test: <file>::<function>` in its front matter (replacing `pending`) and describe it in the Conformance test section. The test must run on every target: no `tls`, `requires_trusted_ca`, `skip` or `xfail` markers. Once the suite exists, a change that turns a conformance test red for an existing promise is a compatibility break.
- **Planned machinery.** When the conformance suite, the `nic deploy` preflight, runtime deprecation notices, compatibility settings or pack-declared contract versions are built, change "planned" to the real behavior on the policy page that describes it.
- **Releases.** A release that changes the implemented contract version or a supported range updates the compatibility matrix in [`docs/pack-contract/policy/versioning.md`](docs/pack-contract/policy/versioning.md) and names the contract version in its release notes.
- **This section.** Update this section when the ADR's status changes (for example to Accepted) or when the contract's layout or rules change.

**Writing contract pages.** Every promise page has the sections Promise, Level, State, Interface, Packs may rely on, Packs must not rely on, Per-target notes and Conformance test, in that order. Promises are expressed through implementation-neutral interfaces, a Kubernetes or open standard or a Nebari-owned abstraction (a NebariApp field, a `global.nebari` value, a named class or label), so that any foundational software that satisfies the contract can be swapped in. Never use one product's API, an incidental Service name, a namespace or a chart-generated resource. A promise bound to one product is allowed only when no neutral interface exists yet: set `bound_to` in its front matter and say "Bound to <product>" and "Path to a neutral interface" in its Interface section. Each paragraph is a single line, and links between contract pages are relative.

## Documentation

- **`docs/README.md`** - Documentation overview and navigation
- **`docs/adr/`** - Architectural Decision Records. Notable:
  - **ADR-0001** - Git provider for GitOps bootstrap
  - **ADR-0002** - Longhorn for distributed block storage on AWS
  - **ADR-0003** - Software pack codegen
  - **ADR-0004** - Out-of-tree provider plugin architecture (Proposed)
  - **ADR-0023** - Pack platform contract (Proposed)
- **`docs/pack-contract/`** - The pack platform contract: what Nebari promises to software packs, and the compatibility, versioning, deprecation, governance, security and conformance policies (see [Pack Platform Contract](#pack-platform-contract))
- **`docs/design-doc/`** - Living design docs (architecture / implementation / operations / appendix)
- **`docs/reference/cli/`** - Generated CLI command reference (from `internal/cli`'s cobra tree; regenerate with `make docs`)
- **`docs/configuration/`** - Generated configuration reference (from provider config structs; regenerate with `make docs`)
- **`docs/local-kind-development.md`** - Local Kind workflow
- **`docs/plans/`** - In-flight implementation plans
- **[CONTRIBUTING.md](CONTRIBUTING.md)** - The human-facing contribution process

## Dependencies

Core libraries (see `go.mod`):
- `github.com/spf13/cobra` - CLI framework
- `github.com/hashicorp/terraform-exec` - OpenTofu/Terraform execution (AWS cluster provider)
- `go.opentelemetry.io/otel` - Distributed tracing
- `gopkg.in/yaml.v3` - YAML parsing
- `github.com/joho/godotenv` - .env file parsing
- `k8s.io/client-go` - Kubernetes client

Runtime dependencies (per cluster provider):
- **AWS / Azure:** OpenTofu, resolved in order: `NIC_TOFU_PATH` override, compatible `tofu` on `PATH`, automatic download into the user cache. See `docs/operations/packaging.md` for the full contract
- **Hetzner:** `hetzner-k3s`, resolved in order: `NIC_HETZNER_K3S_PATH` override, `hetzner-k3s` on `PATH`, automatic download (SHA256-verified) into the user cache. Not on conda-forge/prefix.dev, so network-restricted deploys can pre-provide it - though `nic deploy` still fetches k3s release tags via `hetzner-k3s releases`, so fully air-gapped Hetzner deploys are not yet supported. See `docs/operations/packaging.md`
- **Local:** a container runtime (Docker or Podman). NIC embeds the kind Go library, so the `kind` CLI is not required. Run `nic deploy -f examples/local-config.yaml` and the local provider creates the Kind cluster
- **Existing:** an existing kubeconfig with a working context

## Pull Request Lifecycle

Merging to `main` requires **one approving review from a `CODEOWNERS` owner**. Admin enforcement is on, so `gh pr merge --admin` does not bypass it, and GitHub never lets an author approve their own pull request. Approvals are **dismissed on every push**, so re-request review after pushing a fixup. `main` requires linear history: rebase, do not merge.

Open pull requests expire. After **30 days** with no activity a pull request is labeled `status: inactive 💤` and warned; after **37 days** total it closes automatically. Any comment, push, or review resets the clock. Nothing is exempt by default, including drafts.

To keep a pull request open indefinitely, add the **`status: keep open 📌`** label. Use it for long-running design work, or when the hold-up is on the maintainers' side.

Staleness is derived from GitHub's `updated_at`, which is bumped by comments, pushes, reviews, and **label changes**. Adding or removing a label on an already-inactive pull request therefore resets the 30-day counter and clears `status: inactive 💤`, so labelling is not a read-only triage action. The bot excludes its own stale label from this, so applying it does not reset the countdown it starts.

Closes are reversible: branches are preserved and the pull request can be reopened.

The full human-facing process is in [CONTRIBUTING.md](CONTRIBUTING.md).

## Pre-Commit Checklist

Run before every commit:

1. **Unit tests:** `make test-unit` (or `go test -v -short ./...`)
2. **Linting:** `make lint`
3. **Formatting:** `make fmt`
4. **Vet:** `make vet`
5. **OpenTelemetry instrumentation** in new `pkg/` functions (see exemptions above)
6. **Logging convention:** `slog` usage only in the application layer (`cmd/nic` / `internal/cli`), not in `pkg/`
7. **Abstraction boundary:** no provider-name switches outside `pkg/providers/cluster/`, `pkg/providers/dns/`, or `pkg/providers/repository/`
8. **Pack contract:** if the change touches anything packs rely on, the matching `docs/pack-contract/` page (front matter and text), the README table and ADR-0023 are updated in the same commit, and `go test ./internal/packcontract/` passes (see [Pack Platform Contract](#pack-platform-contract))

Integration tests (`make test-integration`) should pass before merging changes that touch provider code.
