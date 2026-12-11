# Provided but not promised

These exist on some or all targets and you may use them, but your pack must work, or fail with a clear message, where they are missing.

- The CloudNativePG operator and its `postgresql.cnpg.io/v1` API. NIC installs it on every cluster today and it is how P4 will be implemented, but P4 promises a database through NebariApp, not this API. A pack that creates CloudNativePG resources directly, for pooling, extra databases or extensions, depends on one product that the platform may replace.
- Longhorn and its ReadWriteMany volumes. Hetzner has it by default. AWS and existing clusters have it by opt-in.
- The EFS class `efs-sc` on AWS.
- The GPU operator on AWS.
- The ADR-0014 values overlay seam. It is for human-authored overlays only.
- The ADR-0008 collector override. It has a single owner.
