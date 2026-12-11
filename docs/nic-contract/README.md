# NIC contract

This is the reference for what NIC promises about the clusters it builds, separate from what the Nebari platform promises to software packs. The platform's promises are the [pack platform contract](../pack-contract/README.md); the decision that splits the two is [ADR-0023](../adr/0023-pack-platform-contract.md). Like the pack contract, this is proposed and open for feedback; nothing on these pages is a commitment until the ADR is accepted.

The NIC contract is deliberately much smaller than the pack contract. It covers what holds because NIC built the cluster and delivers software onto it, not what the platform provides to packs wherever it runs. Which other promises belong here, how the NIC contract is versioned and governed, and whether CI checks its pages the way `internal/packcontract` checks the pack contract are still open.

Promise pages use the same sections as the pack contract's.

## Promises

| # | Promise | Level | State | Page |
|---|---|---|---|---|
| N1 | Argo CD project for packs | stable | built | [N1](n01-argocd-project.md) |
