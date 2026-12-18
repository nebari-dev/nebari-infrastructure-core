# ADR-0025: Testing Strategy for Nebari

## Status

Proposed

## Date

2026-12-14

## Context

### Goal

The goal of automated testing and CI in Nebari is **high confidence that what we ship is deployable and will not break things**: for the platform, for the Software Packs that run on it, and for the clusters people already run.

This ADR records how we test toward that goal, why we chose this approach, and what we rejected. It is written so that someone with no prior context can understand, six months or a year from now, why Nebari tests the way it does.

### What Nebari is made of

Nebari is not one program. It is several components, in separate repositories, that only deliver value together:

| Component | Repository | What it does |
|-----------|------------|--------------|
| NIC | `nebari-infrastructure-core` | Creates the Kubernetes cluster on a cloud or locally, and installs the foundational software (Argo CD, Keycloak, Envoy Gateway, cert-manager, storage, the operator, the landing page) |
| Nebari operator | `nebari-operator` | Connects each Software Pack to the platform: routing, TLS certificates, single sign-on and access rules, through the `NebariApp` resource |
| Deploy action | `deploy-nebari-action` (with its `add-software-pack` sub-action) | Brings up a Nebari cluster in CI, installs a pack onto it, and tears it down afterwards |
| Pack template | `software-pack-template` | The starting point copied by every new Software Pack |
| Software Packs | One repository each (`data-science-pack`, `nebi-pack`, `llm-serving-pack` and others) | The applications users actually use: JupyterLab, environment management, model serving and so on |

A user's experience depends on all of them at once. A user can sign in to JupyterLab only if NIC deployed Keycloak correctly, the operator wired the route and the SSO policy, and the Data Science pack works. A bug in any one of them breaks the user's journey, but no single repository's tests can see the whole path.

### Why we need a strategy now

Each repository tests itself, in its own way. That leaves gaps exactly where the components meet. The evidence:

1. **There is no shared definition of "healthy".** NIC's journey smoke test (`test_smoke.py`) decides readiness by checking Argo CD Applications. The deploy action uses a different wait. The sandbox action and the current deploy action each needed their own workarounds. Argo CD reports a `NebariApp` that failed to reconcile as Healthy, because it has no health check for that resource ([#702](https://github.com/nebari-dev/nebari-infrastructure-core/issues/702)). When a run fails, it often cannot say which layer broke: the v0.17.0 release run stopped at "Applications did not converge" without naming one. †
2. **Packs are only tested on clusters they built themselves.** Most packs build their own Kind cluster, use port-forwards to reach services, or read the Keycloak admin password. † A pack can pass its own CI and still fail on a real Nebari.
3. **No NIC release is checked against the packs.** NIC's release tests cover the foundational software only. A NIC change can break a pack, and the pack's maintainers find out after the release.
4. **The pack platform contract has no tests yet.** ADR-0023 (draft, [#781](https://github.com/nebari-dev/nebari-infrastructure-core/pull/781)) defines what packs may rely on and promises backwards compatibility. Nothing yet checks that a NIC change keeps those promises.
5. **Upgrades are not tested.** No test upgrades an existing cluster from the previous release to the new one. User data and sign-in are never checked across an upgrade.
6. **Backups are checked as configured, not as restorable.** The storage journeys verify that a backup target is set. No test restores data from a backup.
7. **NIC has no integration layer for cloud providers.** AWS tests used LocalStack until [#342](https://github.com/nebari-dev/nebari-infrastructure-core/pull/342) removed it. The LocalStack image now needs an account and token, and its EKS emulation needs a paid plan. `pkg/providers/cluster/aws/integration_test.go` is a placeholder that skips.

Facts marked † come from the Nebari QA audit (December 2026) and concern other repositories, so they cannot be verified from this one.

### What each component tests today

| Component | Tests today | Missing |
|-----------|-------------|---------|
| NIC | Go unit tests (`-race`) on every PR. User journeys (sign-in, group access to UIs, storage, TLS, internal certificates) on Kind on every PR, and on AWS, Azure, Hetzner, local and existing clusters at every release | Pack testing; contract conformance; upgrade tests; backup restore; a cloud integration layer |
| Nebari operator | Its own end-to-end suite on Kind: routing, TLS, auth, and which users can reach each route † | Runs without the real foundational software |
| Deploy action | Deploys, waits, destroys; installs a pack | Its readiness check differs from NIC's |
| Pack template | Builds its own Kind cluster and port-forwards for health checks; no test suite † | Every new pack copies this pattern |
| Data Science pack | About 190 unit tests and 13 end-to-end tests † | Runs on a hand-built cluster without SSO; port-forwards; reads the Keycloak admin password † |
| Nebi pack | Uses the deploy action and `add-software-pack` | Only two inline shell checks on the cluster; no test suite † |
| LLM Serving pack | A feature-tagged journey suite: an integration tier on its own Kind cluster on every PR, and a journey tier on a real NIC cluster (deploy action and `add-software-pack`) meant to block merges in the merge queue. A known-failures list with issue links | The merge-queue check is not yet required by its ruleset (as of 9 December 2026); the suite runs only on local Kind clusters |

### Terms used in this ADR

- **Unit test:** tests one function or module in isolation. Fast and cheap.
- **Integration test:** tests a component together with real dependencies, such as a Helm render or the operator against a Kubernetes API.
- **User journey test:** acts like a user on a deployed platform (sign in, open a page, store data) and checks the outcome. See ADR-0017.
- **Contract conformance test:** checks that a promise in the pack platform contract (ADR-0023) still holds.
- **Health level:** one step in deciding whether the platform or a pack is ready (H0 to H4, below).
- **Kind:** a Kubernetes cluster running in Docker on one machine. Used for fast, free test clusters.
- **Merge queue:** GitHub runs the required checks on the combined result of a PR and `main` before merging, and refuses the merge if a check fails.
- **Release candidate:** a NIC tag of the form `vX.Y.Z-rc.N`, published before the final release.

## Decision Drivers

- **Confidence to release.** Every layer must answer: what failure does this catch, and why would we otherwise ship it?
- **Test each behaviour once, at the cheapest level that can catch it.** A bug a unit test can catch must not wait for a full cluster run.
- **Fast feedback.** Every PR gets results on Kind. Real clouds are used only where they add something: release candidates, releases, and manual or labelled runs.
- **Test in both directions.** A NIC change is checked against packs, and a pack change is checked against NIC.
- **Each component owns its tests.** The team that changes the code owns the tests that protect it.
- **Shared tooling instead of copied setup.** Cluster setup, pack install and health checks are written once.
- **User data and access control first.** Losing data or letting the wrong person in are the worst failures.
- **Flakiness is a correctness problem** (ADR-0017). A gate people learn to ignore is worse than no gate.

## Considered Options

1. **Status quo:** each repository tests itself; no shared definitions.
2. **One central end-to-end suite in NIC** that installs and tests every pack.
3. **Layered tests owned by each component, on shared tooling and shared definitions.**
4. **A staging cluster and manual QA** before each release.

## Decision Outcome

Chosen option: **3, layered tests owned by each component, on shared tooling and shared definitions**.

Option 1 leaves every gap in the Context open. Option 2 makes NIC responsible for knowing every pack. It does not scale as packs are added, slows every NIC change, and takes ownership of pack behaviour away from pack teams. Option 4 is slow, hard to repeat, and catches regressions only at release time, long after they were introduced. Options Detail below gives the full comparison.

### Where each test layer lives

```mermaid
flowchart TB
  subgraph Shared["Shared tooling"]
    DA["deploy-nebari-action<br/>cluster up, health H0–H2, teardown"]
    ASP["add-software-pack<br/>install pack, health H3"]
    LIB["journey helper library<br/>discovery, trust, test users"]
  end
  subgraph NIC["NIC"]
    N1["L1 unit · L2 integration"]
    N4["L4 platform user journeys"]
    N5["L5 contract conformance"]
    N7["L7 release-candidate compatibility · upgrades"]
  end
  subgraph OP["nebari-operator"]
    O1["L1 unit · L2 operator e2e<br/>(mechanics in isolation)"]
  end
  subgraph PK["Each Software Pack"]
    P1["L1 unit · L2 integration"]
    P6["L6 pack user journeys<br/>on the latest NIC release"]
  end
  TPL["software-pack-template<br/>ships the L6 layout to new packs"]
  DA --> N4
  DA --> P6
  ASP --> P6
  LIB --> N4
  LIB --> P6
  TPL -.-> PK
  N7 -->|runs pack journeys against each NIC release candidate| P6
```

| Layer | What it tests | Lives in | Runs | Blocks |
|-------|---------------|----------|------|--------|
| L1 Unit | Internal logic | Every repository | Every PR | The PR |
| L2 Integration | A component with real dependencies | Every repository | Every PR | The PR |
| L3 Health checks | Platform and pack are ready (H0–H4) | Shared tooling | Before L4–L7 | Everything after it |
| L4 Platform user journeys | The foundational software works for a user | NIC | Every PR on Kind; every provider at release | PR and release |
| L5 Contract conformance | The pack contract's promises hold | NIC (as defined by ADR-0023's conformance policy) | Every release, on every target | The release |
| L6 Pack user journeys | A pack's critical paths work on the latest NIC release | Each pack | Pack PRs (fast tier); merge queue (full tier) | The merge |
| L7 Compatibility and upgrade | NIC release candidates keep packs working; upgrades keep data | NIC | Each release candidate | The release |

### The layers in detail

#### L1: Unit tests

- **Tests:** functions and modules in isolation. In NIC: config parsing, provider logic, manifest templating. In packs: their own services and charts.
- **Why it matters:** it is the cheapest and fastest feedback, and it pinpoints the broken code.
- **Can't catch:** anything that depends on a real cluster or on another component.

#### L2: Integration tests

- **Tests:** one component together with real dependencies. Examples: chart rendering, the operator reconciling against a Kubernetes API, a pack's services against each other.
- **Why it matters:** it catches wiring mistakes without the cost of a full platform.
- **Can't catch:** behaviour that needs the full foundational stack.

#### L3: Health checks

- **Tests:** whether the platform, and then a pack, is ready, using one shared definition per level. Each level runs only after the level below passes, and a failure names the level that failed.

| Level | Question | Pass criteria | Owner |
|-------|----------|---------------|-------|
| H0 | Does the cluster answer? | API server responds; every node is Ready | Deploy action |
| H1 | Is the foundational software running? | Every `nebari-foundational` Application is Synced and Healthy; no pod is crash-looping or failing to pull its image | `nic health check` (new subcommand), used by the deploy action and by `test_smoke.py` |
| H2 | Can users reach the platform? | Valid gateway certificate; Keycloak OIDC discovery answers; the landing page loads | NIC user journeys |
| H3 | Is the pack installed? | Application Synced at the expected revision and Healthy; `NebariApp` `Ready=True` | `add-software-pack`, then an Argo CD health check once #702 is resolved |
| H4 | Does the pack work? | Defined by the pack (for example, its main page loads behind SSO) | The pack |

- **Why it matters:** today readiness is decided in several places with different rules. One definition removes the workarounds, makes failures name their layer, and gives every later layer a known-good starting point.
- **Can't catch:** whether users can actually do their work. That is L4 and L6.

#### L4: Platform user journeys (NIC)

- **Tests:** what a user can do on the foundational platform: sign in through Keycloak, be admitted to or refused from a UI, keep data across a pod restart, reach the gateway over valid TLS (ADR-0017).
- **Why it matters:** a platform where every component reports Healthy can still refuse every sign-in. This layer checks behaviour, not status.
- **Additions:** a backup is restored and the data matches; an Argo CD user outside the admin group cannot change Applications.
- **Can't catch:** whether a specific pack works.

#### L5: Contract conformance

- **Tests:** each promise of the pack platform contract (ADR-0023) on a real cluster, using a reference pack. The suite design is in ADR-0023's conformance policy and is not repeated here.
- **Why it matters:** packs are built against the contract. If a NIC or operator change breaks a promise, every pack using it breaks. This layer protects backwards compatibility.
- **Can't catch:** a pack that relies on something outside the contract.

#### L6: Pack user journeys

- **Tests:** each pack's critical user paths on the latest NIC release. Examples: Data Science, a user launches JupyterLab; Nebi, a user creates an environment; LLM Serving, a user mints an API key and calls a model. Every suite also checks two refusals: a request without sign-in is refused, and a user outside the allowed group is denied.
- **Why it matters:** if a critical path is broken, the pack is broken, whatever its unit tests say. Running on the real platform catches integration failures that a hand-built cluster hides.
- **Rules:**
  - A kubeconfig is the only required input. The domain and OIDC issuer are discovered from the `Gateway` in `envoy-gateway-system`.
  - No port-forwards, and no reliance on the Keycloak Service host.
  - Cluster setup, pack install and H0–H3 come from the shared tooling. The pack writes only H4 and its journeys.
  - Keycloak test users: see Open Questions.
- **CI shape:** a fast tier on every pack PR, and the full tier in the merge queue, blocking the merge on failure. The LLM Serving pack already works this way and is the reference.
- **Can't catch:** a future NIC release breaking the pack. That is L7.

#### L7: Compatibility and upgrade (NIC release candidates)

- **Tests:**
  - **Compatibility:** supported packs' L6 journeys against each NIC release candidate.
  - **Upgrade:** deploy the previous minor release with user data (a file in a user volume, a row in a CloudNativePG database), upgrade with `nic deploy`, and check that the data is kept and the same users can sign in.
- **Why it matters:** this is the "NIC → packs" direction. It catches a NIC change that breaks a pack, or an upgrade that loses data, before release. ADR-0023 requires clusters to reach a new contract version without being recreated, and this layer proves it.
- **Release gate rules:**
  - Packs are tiered by criteria, not by name. Release-critical supported packs block the release and run on `local` plus one cloud provider. Other supported beta packs block on `local`. Alpha and experimental packs do not block; they can be run on demand and only report.
  - Pack releases are pinned by commit SHA or digest.
  - Pack tests run in a job without cloud credentials.
  - Flaky tests go on a known-failures list (issue link and date required; the test keeps running), with a retry count and a time budget.

### When tests run

| Trigger | Runs | Environment | Blocks |
|---------|------|-------------|--------|
| PR in any repository | L1, L2; L4 for NIC; L6 fast tier for packs | Kind | The PR |
| Pack merge queue | L6 full tier | Local NIC cluster | The merge |
| NIC release candidate | L5, L7, backup restore | Local, then one cloud provider | The release |
| NIC release | L4 on every provider | AWS, Azure, Hetzner, local, existing | The release |
| Manual or labelled run | Any layer, on a chosen provider | Any | Nothing |

### Consequences

**Good:**
- Every layer has a stated purpose, an owner and a place, so a failure points to one component.
- One health definition replaces separate waits and workarounds.
- NIC changes and pack changes are checked against each other before they ship.
- The worst failures, lost data and wrong access, are tested early.
- New packs inherit the right test layout from the template.

**Bad:**
- The shared helper library becomes an API NIC must keep stable. Publishing it amends ADR-0017, which kept the journey suite a test harness rather than a package.
- Release candidates take longer and cost more.
- Packs must change their CI to adopt the shared tooling.
- More tests make CI slower until the speed work in the roadmap is done.

## Options Detail

### Option 1: Status quo

Each repository keeps its own tests and setup.

**Pros:**
- No migration work.

**Cons:**
- Every gap in the Context stays open.
- Setup code keeps being copied, and fixes don't spread.
- No NIC release is checked against packs.

### Option 2: One central end-to-end suite in NIC

NIC installs every pack and tests them all.

**Pros:**
- One place to look.
- NIC releases are always checked against packs.

**Cons:**
- NIC must know every pack's behaviour, and it grows with every new pack.
- Every NIC PR gets slower.
- Pack teams lose ownership of their own tests.
- A pack change is still not checked until NIC runs.

### Option 3: Layered, owned by component, on shared tooling (chosen)

**Pros:**
- Each team tests what it changes, at the cheapest level that works.
- Both directions are covered: pack PRs against NIC, and NIC release candidates against packs.
- Shared tooling removes copied setup.

**Cons:**
- Shared tooling must be built and kept stable first.
- Needs agreement across several repositories.

### Option 4: Staging cluster and manual QA

A long-running cluster where changes are tried by hand before release.

**Pros:**
- Realistic.
- Catches problems tests didn't foresee.

**Cons:**
- Slow and not repeatable.
- Finds regressions only at release time.
- Costs human time on every release.

Manual or preview environments stay useful for exploratory checks, but not as the main safety net.

## Roadmap

Tracked as one epic in this repository, with sub-issues in each repository involved. This is the proposed order; it may change after review, and owners are to be assigned.

| Phase | Work | Repositories |
|-------|------|--------------|
| 1. Health | `nic health check` (H1); the deploy action and `test_smoke.py` use it; H2 checks for OIDC discovery and the landing page | NIC, deploy-nebari-action |
| 2. Data safety | Upgrade test from the previous minor release with data; backup restore test | NIC |
| 3. Access control | Refusal checks for packs; Argo CD refuses changes from non-admins | NIC, nebari-operator |
| 4. Packs | The template ships an L6 suite on the kubeconfig-only rule; release-critical packs adopt it; merge-queue gates turned on | software-pack-template, each pack |
| 5. Release gate | Supported packs against each NIC release candidate; contract conformance once ADR-0023 is merged | NIC |
| 6. Speed | Move checks to the cheapest level that catches them; caching; run only the tests a change affects | All |

## Open Questions

1. Keycloak test users for pack journeys: does a shared helper read the admin Secret (the kubeconfig then counts as cluster-admin, as in ADR-0017), or do packs require provided test users (`NEBARI_TEST_USER`, `NEBARI_TEST_PASSWORD`)?
2. Which packs are release-critical, who may approve a waiver, and which cloud provider the release gate uses?
3. ADR-0024 proposes removing the `existing` provider. Do release tests on existing clusters continue?
4. Owners for each phase.

## Links

- [ADR-0017: User Journey Tests for Foundational Software](0017-user-journey-tests-for-foundational-software.md)
- [ADR-0023: Pack Platform Contract (draft, #781)](https://github.com/nebari-dev/nebari-infrastructure-core/pull/781)
- [ADR-0024: Scope NIC to the cluster Nebari runs on (draft, #805)](https://github.com/nebari-dev/nebari-infrastructure-core/pull/805)
- [#702: Argo CD health check for NebariApp](https://github.com/nebari-dev/nebari-infrastructure-core/issues/702)
- [#342: Remove LocalStack references](https://github.com/nebari-dev/nebari-infrastructure-core/pull/342)
- [LLM Serving pack journeys (reference for L6)](https://github.com/nebari-dev/llm-serving-pack/tree/main/tests/journeys)
- [Testing strategy design doc](../design-doc/operations/12-testing-strategy.md)
