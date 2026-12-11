---
promise: P7
level: stable
state: built
conformance_test: pending
changes:
  - date: 2026-11-17
    kind: founding
    hash: 815e0261fbc6b30e
---
# P7: Trust bundle

## Promise

A pack can verify TLS to platform endpoints without disabling certificate checks, on every cluster.

## Level

stable

## State

built. NIC installs trust-manager on every cluster, and the ConfigMap `nebari-trust-bundle` is projected into every namespace whether or not `trust_bundle` is set (#787). It holds the system roots, the cluster's root CA (#776, run on every certificate type by #787) and the organisation CA when `trust_bundle` is set. data-science-pack uses it today. Tracking issue: to be filed when the contract is accepted.

## Interface

ConfigMap `nebari-trust-bundle`, key `ca-certificates.crt`, in every opted-in namespace on every cluster, whether or not `trust_bundle` is set, so packs can mount it unconditionally. It holds the system roots, the organisation CA when one is configured, and the root of the cluster's private CA, which signs the platform's own certificates in self-signed mode and internal certificates (P18) on every cluster. Packs point `SSL_CERT_FILE`, `REQUESTS_CA_BUNDLE` or the language equivalent at it.

## Packs may rely on

- The ConfigMap name and the key `ca-certificates.crt`.
- The bundle verifying the platform's own certificates, including the Keycloak issuer URL.

## Packs must not rely on

- Other key names such as `ca.crt` or `ca-bundle.crt`.
- The trust-manager `Bundle` resource.

## Per-target notes

- AWS: No difference.
- Azure: No difference.
- Hetzner: No difference.
- local (kind): No difference.
- existing: No difference.

## Conformance test

Planned: the `pack_contract` journey group (ADR-0017 suite) will test this on every target. A pod with the bundle mounted verifies the issuer URL's certificate on every target, with and without `trust_bundle` set.
