---
promise: P4
level: stable
state: planned
conformance_test: pending
changes:
  - date: 2026-11-17
    kind: founding
    hash: bba0e7cf0dc717dd
---
# P4: Postgres through NebariApp

## Promise

A pack gets a Postgres database by asking for one in its NebariApp, instead of bundling its own Postgres or depending on a particular Postgres operator. About twelve packs bundle their own today.

## Level

stable

## State

planned. The NebariApp `database` field does not exist in the operator yet. NIC deploys the CloudNativePG operator on every cluster (the `cloudnative-pg` chart, pinned at 0.29.0 today), which is the implementation the field will use, and llm-serving-pack and unity-catalog-pack already create CloudNativePG resources directly (see [Provided, not promised](provided-not-promised.md)). Tracking issue: to be filed when the contract is accepted.

## Interface

The NebariApp `database` field ([ADR-0007](../adr/0007-cloudnativepg-managed-databases.md)). A pack sets `spec.database.enabled: true` on its NebariApp, and the operator provisions a Postgres database for it in the pack's namespace and writes a Secret named `<nebariapp-name>-db-credentials` in that namespace with the keys `host`, `port`, `username`, `password`, `database` and `uri`. The pack's workloads read the Secret through `envFrom`, `env` or a volume. Storage for the database comes from P3.

The field names no product. Which Postgres operator provisions the database is the platform's choice, so any operator that provides Postgres can satisfy this promise without changing packs. Sizing fields are part of the interface the operator specification defines when the field is built; until then they may change.

## Packs may rely on

- `spec.database.enabled: true` on a NebariApp giving the pack a Postgres database in its own namespace.
- The Secret `<nebariapp-name>-db-credentials` in the pack's namespace, with the keys `host`, `port`, `username`, `password`, `database` and `uri`, which the pack's workloads may read.
- The database's storage coming from the default StorageClass (P3).

## Packs must not rely on

- Which Postgres operator provisions the database, or any of its resources, such as a CloudNativePG `Cluster`, `Database` or `Pooler`.
- The names of the Services, Pods or other objects behind the database, other than the `host` the Secret gives.
- The operator's namespace.
- Backups to object storage. They depend on buckets, which the contract does not create yet.

## Per-target notes

No difference.

## Conformance test

Planned: the `pack_contract` journey group (ADR-0017 suite) will test this on every target. A reference pack sets `spec.database.enabled: true` on its NebariApp and connects to the database with the credentials Secret on every target.
