# ADR-0025: Testing Strategy for Nebari

## Status

Proposed

## Date

2026-12-11

## Context

Nebari is made of several repositories that must work together:

- **NIC**: creates the cluster and installs the foundational software
- **deploy-nebari-action**: deploys Nebari in CI
- **nebari-operator**: connects software packs to the platform
- **software-pack-template**: the starting point for new packs
- **Software packs**: data-science, nebi, llm-serving and others

Each repository tests itself in its own way. Because of that, CI does not give us high confidence to release.

### Where we are today

| Repository | What works | What is missing |
|---|---|---|
| NIC | Unit tests; user journeys on kind for every PR; `deployment-tests.yml` deploys to AWS, Azure, Hetzner, local and existing clusters and runs the same journeys on every release | Few journeys; no software pack is tested before a NIC release; no upgrade tests |
| deploy-nebari-action | Deploys, waits until ready, destroys | Its "ready" check is different from NIC's |
| nebari-operator | Its own e2e tests | Runs on a hand-built cluster, not a real Nebari |
| software-pack-template | Has an integration test | Builds the cluster by hand, so every new pack copies this |
| data-science-pack | Many tests | Builds its own cluster, uses port-forward and admin passwords |
| nebi-pack | Uses the shared deploy action (good) | No real test suite, only two shell checks |
| llm-serving-pack | Strong journey suite | Builds its own cluster instead of using the shared action |

Pack tests do pass today, but each pack checks itself in its own CI with its own setup. Nothing runs them against a new NIC release. The current [testing strategy doc](../design-doc/operations/12-testing-strategy.md) covers NIC only and does not mention software packs.

This ADR keeps everything that already works and builds on it. It does not replace the existing tests.

### Main problems

1. There is no shared meaning of "healthy".
2. Packs copy cluster setup code.
3. Pack tests only work on the cluster they created themselves.
4. A new NIC release is never tested against packs.
5. Nothing tests the pack contract (ADR-0023).
6. Upgrades are not tested.

## Decision

### 1. Each repository tests what it owns, using shared tools

- **NIC** tests the foundational software, the pack contract, and upgrades.
- **The operator** tests its own logic.
- **Each pack** tests only its own features.
- **Shared tools** (the deploy action, `add-software-pack`, a shared health check, and a shared test helper library) do the common work, so no repository repeats it.

### 2. One definition of "healthy"

| Level | Check | Owner |
|---|---|---|
| H0 | Cluster is up | deploy action |
| H1 | Foundational software is running | NIC (shared) |
| H2 | Users can log in and reach the platform | NIC |
| H3 | Pack is installed and Ready | add-software-pack |
| H4 | Pack works | the pack |

Each level is checked only after the one before it passes.

### 3. Simple rule for pack tests

Pack tests need **only a kubeconfig**. They do not create clusters, port-forward, or use admin passwords, which means they can run on any cluster.

Every pack's CI follows the same steps:

```mermaid
flowchart LR
  A[Deploy Nebari] --> B[Install pack] --> C[Health check] --> D[Pack tests] --> E[Destroy]
```

The pack writes only the "Pack tests" step. Everything else is shared.

### 4. Test in both directions

- **Pack → NIC:** each pack PR is tested against a NIC release.
- **NIC → packs:** before each NIC release, the important packs' tests are run against it. If they fail, NIC does not release.

### 5. When tests run

| When | What runs |
|---|---|
| Every PR | Unit tests and kind tests (fast) |
| Release candidate | Cloud tests, contract tests, pack tests, upgrade tests |
| Later | Make CI faster (caching, running only the tests a change affects) |

## How we get there

1. **Agree** on this ADR, the health levels, and the list of important packs.
2. **Build the shared tools**: a single health check and a shared test helper library.
3. **Fix the template** so new packs start with the right CI.
4. **Move the important packs** (data-science, nebi, llm-serving) to the new pattern.
5. **Add release gates**: contract tests and pack tests on each NIC release candidate.
6. **Add upgrade tests.**
7. **Make CI faster.**

Each step becomes a sub-issue under one epic in the NIC repository.

## Open questions

1. Should operator tests run on a real Nebari cluster?
2. Which packs count as "important" and block a release?
3. Should pack health (H4) be part of the pack contract?

## Links

- [ADR-0017: User journey tests](0017-user-journey-tests-for-foundational-software.md)
- [ADR-0023: Pack contract (PR #781)](https://github.com/nebari-dev/nebari-infrastructure-core/pull/781)
- [Epic #625](https://github.com/nebari-dev/nebari-infrastructure-core/issues/625)
- [Testing strategy design doc (NIC detail)](../design-doc/operations/12-testing-strategy.md)
- [deployment-tests.yml](https://github.com/nebari-dev/nebari-infrastructure-core/actions/workflows/deployment-tests.yml)
- [PR #811: detailed current state](https://github.com/nebari-dev/nebari-infrastructure-core/pull/811)
