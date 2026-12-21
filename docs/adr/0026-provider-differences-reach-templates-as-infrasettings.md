# ADR-0026: Provider Differences Reach Templates as InfraSettings Fields

## Status

Accepted (2026-12-21)

Records a pattern the codebase already follows, and that `AGENTS.md` describes as a convention, now that the per-provider kubelet scrape route (`KubeletDirectScrape`) depends on it. It was identified during the design of that change (spec: `nebari-dev/lgtm-pack` `docs/superpowers/specs/2026-12-18-remove-promtail-design.md`) and promoted to a documented rule there.

## Date

2026-12-21

## Context

NIC renders everything it writes to the GitOps repository from embedded Go templates: the Argo CD `Application` manifests, the raw manifests, and the Helm values files under `pkg/argocd/templates/values/<app>/base.yaml`. `processTemplate` in `pkg/argocd/writer.go` renders every `.yaml` file with one `TemplateData` value, built by `NewTemplateData` from the user's config and the cluster provider's `InfraSettings`.

Some of what those templates produce depends on the cluster provider. Until now that has always reached the templates the same way. The provider states a fact in `cluster.InfraSettings`, `NewTemplateData` copies it to `TemplateData`, and the template branches or substitutes on that field:

- `StorageClass` is substituted into the Keycloak database cluster (`manifests/keycloak/keycloak-db-cluster.yaml`).
- `LonghornEnabled` gates the Longhorn route, its certificate entry and its Keycloak client (`manifests/networking/routes/longhorn-httproute.yaml`, `manifests/security/certificates/gateway-certificate.yaml`, `manifests/keycloak/realm-setup-job.yaml`).
- `GatewayHostAddress` switches the gateway's Envoy service to host-port publishing (`manifests/networking/envoyproxy.yaml`).

No template switches on the provider's name, and `TemplateData` does not carry one. The `InfraSettings` doc comment says so ("without importing provider packages or switching on provider names"), `AGENTS.md` ("Cluster-shaped capabilities flow through `InfraSettings`", under Abstraction Boundaries) tells contributors not to add provider-name switches, and [ADR-0018](0018-local-gateway-host-ports.md) added that the fields are static facts a provider can state from config alone. None of these is a recorded decision, and none covers what a new field's default must be or what branching in a Helm values file means for the tools that read it.

The kubelet scrape route makes the question concrete. The OpenTelemetry collector's `base.yaml` used to be identical on every provider. To drop the `nodes/proxy` permission, it now has to render one of two routes. Direct scraping at the node IP needs only `nodes/metrics`, but works only where kubelet serving certificates verify against the cluster CA. The API server proxy route works everywhere but needs `nodes/proxy`. Which one a cluster gets depends on its provider. It is also the first Helm values file that branches on a provider field (`keycloak/base.yaml` already substitutes `KeycloakBasePath`), so tests and tools must render `base.yaml` before they read it.

## Decision Drivers

- The CLI and the templates depend only on provider interfaces ([ADR-0004](0004-out-of-tree-provider-plugins.md), and the core principle in `AGENTS.md`). An out-of-tree provider must be able to opt into a behaviour without a change to NIC's templates.
- A template should say what it depends on in terms of a capability ("kubelets can be scraped directly"), not a list of providers that happen to have it today. Adding a provider, or verifying an existing one, should not need a template change.
- The default must be the safe, current behaviour, so a provider that knows nothing about a new field keeps working unchanged.
- The decision should be testable in `pkg/argocd` without a provider: a test sets the field on `TemplateData` and renders.

## Considered Options

1. A field on `cluster.InfraSettings`, copied to `TemplateData`, that templates branch on
2. A provider name on `TemplateData`, with templates switching on it
3. Per-provider values files or overlays chosen by the writer

## Decision Outcome

Chosen option: "Option 1", because it is what NIC already does for `StorageClass`, `LonghornEnabled` and `GatewayHostAddress`, and it is the only option that keeps provider names out of the templates.

The rule: when a rendered template needs to differ by cluster provider, the provider states the difference as a field on `cluster.InfraSettings`, `NewTemplateData` copies it to a field of the same name on `TemplateData`, and the template reads that field. The field describes a capability or a fact about the cluster, not the provider's identity. Its zero value is the behaviour NIC had before the field existed, so providers that do not set it need no code.

`KubeletDirectScrape` is the first field added under the written rule. It is a `bool`, false by default (the API server proxy route), and the collector's `base.yaml` reads it and nothing else about the provider. A provider sets it to true once its kubelets have been verified to serve certificates that validate against the cluster CA on port 10250, reachable from pods. The contract is recorded in [docs/architecture/contracts.md](../architecture/contracts.md).

Operators who need a different value than their provider's on one cluster use a values overlay ([ADR-0014](0014-helm-valuefiles-overlay-seam.md)), not a config field.

### Consequences

**Good:**

- Templates name capabilities, so verifying a provider for a behaviour is a one-line change in that provider and a test, with no template change.
- Out-of-tree providers can opt in through the same interface as in-tree ones.
- `pkg/argocd` tests cover every branch by setting `TemplateData` fields directly, as `pkg/argocd/otel_collector_test.go` does for both kubelet routes.
- Zero-value defaults make a new field an additive change: every existing provider renders exactly what it rendered before.

**Bad:**

- `InfraSettings` grows a field for every provider-dependent behaviour, including narrow ones like `KubeletDirectScrape`.
- A values file that branches on a field is a template, not a plain values file. Anything that reads it, in tests or in other repositories, must render it with `processTemplate` and a `TemplateData` first, or it sees template directives instead of YAML values.
- A field set wrongly by a provider fails at runtime on the cluster (for example, scrape errors), not at render time. Verification that a provider really has the capability is a cluster test, not something the type system can check.

## Options Detail

### Option 1: An InfraSettings field copied to TemplateData

The provider sets a typed field on `cluster.InfraSettings`; `NewTemplateData` copies it; templates branch on it.

**Pros:**

- Matches the existing fields and the `InfraSettings` doc comment.
- Keeps provider names out of templates and out of `TemplateData`.
- Easy to test, and the zero value gives a safe default.

**Cons:**

- One more field per behaviour on a shared struct.

### Option 2: A provider name on TemplateData

`TemplateData` carries the provider name, and templates use `{{ if eq .Provider "aws" }}` or similar.

**Pros:**

- No new field per behaviour.

**Cons:**

- Templates encode which providers have which capability, so verifying a provider means editing templates, and out-of-tree providers cannot opt in.
- It breaks the rule that NIC does not switch on provider names.

### Option 3: Per-provider values files or overlays chosen by the writer

The writer picks `base-<provider>.yaml` or writes a provider overlay next to `base.yaml`.

**Pros:**

- Each provider's values file is plain YAML that tools can read without rendering.

**Cons:**

- Duplicates the shared parts of the values file per provider, which then drift.
- Overlays belong to operators ([ADR-0014](0014-helm-valuefiles-overlay-seam.md)); NIC writing them would break the promise that they survive `--regen-apps` untouched.
- The writer still has to choose by provider name.

## Links

- [ADR-0004: Out-of-Tree Provider Plugin Architecture](0004-out-of-tree-provider-plugins.md)
- [ADR-0014: Helm valueFiles Overlay Seam for Foundational Apps](0014-helm-valuefiles-overlay-seam.md)
- [ADR-0018: Publish the Local Gateway on Host Ports Instead of MetalLB](0018-local-gateway-host-ports.md)
- [Contracts](../architecture/contracts.md)
- [Kubelet authentication and authorization](https://kubernetes.io/docs/reference/access-authn-authz/kubelet-authn-authz/): how kubelet API paths map to `nodes` subresources (`/metrics` to `nodes/metrics`, everything unmapped to `nodes/proxy`)
