# Nebari Operator

## 11.1 Scope (and What This Document Is Not)

The Nebari Operator is **not implemented in this repository**. It lives in its own project at [`github.com/nebari-dev/nebari-operator`](https://github.com/nebari-dev/nebari-operator) with its own release cadence, CRD schema, and reconciliation logic.

NIC's only role with respect to the operator is to **deploy it as a foundational ArgoCD application** so that user-installed software packs can rely on its CRDs being present.

This document describes:

1. How NIC deploys the operator
2. The contract NIC depends on the operator providing (the `NebariApp` CRD)
3. The provider-shaped capabilities NIC passes into the operator

For the operator's CRD schema, reconciliation rules, controller code, and release notes, see the upstream repository.

## 11.2 How NIC Deploys the Operator

The operator is deployed as a foundational ArgoCD application from `pkg/argocd/templates/apps/nebari-operator.yaml`, which installs the operator's released Helm chart (`nebari-operator` from the `quay.io/nebari/charts` OCI registry, release name `nebari-operator`) and layers NIC's settings on top through Helm values, the same `valueFiles` seam the other Helm-based foundational apps use (ADR-0014):

```
pkg/argocd/templates/
├── apps/nebari-operator.yaml           # Chart + pinned version, and the GitOps
│                                       # repo as the $values ref
└── values/nebari-operator/base.yaml    # manager.envOverrides: Keycloak integration
                                        # (URL, realm, admin secret name/namespace,
                                        # issuer context path, external URL) and the
                                        # TLS cluster-issuer name; resources; RBAC helpers
```

Overrides go in `values/nebari-operator/overlays/*.yaml` in the GitOps repo and survive `--regen-apps`. NIC sets its environment variables in the chart's `manager.envOverrides` map, so an overlay overrides one by key (`manager.envOverrides.KEYCLOAK_REALM: ...`). Don't set one of them in `manager.env`: the chart renders `env` and then appends `envOverrides` without de-duplicating, and server-side apply rejects the duplicate name.

The chart does not create its namespace; `CreateNamespace=true` in the Application's `syncOptions` does, as for every other foundational app.

NIC v0.14.0 and earlier installed the operator with Kustomize from `manifests/nebari-operator/`. The chart keeps every object name, so the CRD, the cluster RBAC and existing NebariApps carry over. The chart does not render the Namespace the Kustomize install declared, so ArgoCD prunes it, and the namespace is recreated along with the operator's Deployment, ServiceAccount, Role, RoleBinding and Service. If the app is left OutOfSync after a failed sync once the old namespace has finished terminating, sync it again. No Application reads `manifests/nebari-operator/` any more; delete it after the regen to tidy the repo.

The operator runs in its own namespace and watches for `NebariApp` CRs across the cluster.

## 11.3 The `NebariApp` CRD

The CRD shape is owned by the upstream operator. The relevant fields, at a high level (consult the upstream repo for the authoritative schema):

```yaml
apiVersion: reconcilers.nebari.dev/v1
kind: NebariApp
metadata:
  name: jupyter-hub
  namespace: jupyter
spec:
  hostname: jupyter.example.com
  service:
    name: jupyterhub
    port: 8000
  routing:
    routes:
      - pathPrefix: /
    publicRoutes: []           # Paths that should bypass OIDC
    tls: { ... }
  auth:
    enforceAtGateway: true     # If true, operator creates a SecurityPolicy
  landingPage:
    displayName: "JupyterHub"
    icon: "..."
```

Critically:

- **`spec.routing.routes`** drives the main `HTTPRoute` that the operator creates. The operator's `SecurityPolicy` targets this main route when `auth.enforceAtGateway` is true.
- **`spec.routing.publicRoutes`** drives a *second*, separate `HTTPRoute` that is intentionally not protected by the SecurityPolicy.
- **`auth.enforceAtGateway`** is orthogonal to `publicRoutes`. The operator creates the SecurityPolicy if and only if `enforceAtGateway` is true (or unset, since it defaults to true).
- **Cert and landing page** depend on `spec.hostname` (for the cert) and `spec.landingPage` + `spec.hostname` (for the landing page entry), independent of any `routes` block.

Operators of Nebari clusters and software-pack authors should treat the upstream operator's docs as authoritative.

## 11.4 Values Rendered Into the Operator's Helm Values

`values/nebari-operator/base.yaml` is a Go template rendered by `pkg/argocd` with values that come from a mix of `provider.InfraSettings(cfg)`, `cfg.Domain`, and NIC-internal Keycloak/cert-manager defaults. The fields below correspond to env vars set on the `nebari-operator-controller-manager` container.

| Template field | Source | Operator use |
|----------------|--------|--------------|
| `KeycloakBasePath` | `InfraSettings.KeycloakBasePath` | Path prefix appended to the in-cluster Keycloak URL (`/auth` for the keycloakx chart used today; empty for upstream/Bitnami). Surfaces as `KEYCLOAK_ISSUER_CONTEXT_PATH`. |
| `Domain` | `cfg.Domain` | Used to compute `KEYCLOAK_EXTERNAL_URL` (`https://keycloak.<domain><base-path>`). |
| `KeycloakServiceURL` | NIC default (`http://keycloak-keycloakx-http.keycloak.svc.cluster.local:8080<base-path>`) | In-cluster URL the operator uses to reach Keycloak. Surfaces as `KEYCLOAK_URL`. |
| `KeycloakRealm` | NIC default (`nebari`) | Realm the operator talks to. Surfaces as `KEYCLOAK_REALM`. |
| `KeycloakAdminSecretName` | NIC default | Name of the K8s secret the operator reads for Keycloak admin credentials. Surfaces as `KEYCLOAK_ADMIN_SECRET_NAME`. |
| `KeycloakNamespace` | NIC default (`keycloak`) | Namespace containing the admin secret. Surfaces as `KEYCLOAK_ADMIN_SECRET_NAMESPACE`. |
| `CertificateIssuer` | NIC choice by `certificate.type` (`nebari-ca-issuer` for `selfsigned`, `letsencrypt-issuer` for `letsencrypt`, `selfsigned-issuer` for `existing`) | cert-manager `ClusterIssuer` name the operator should reference when creating Certificate resources. Surfaces as `TLS_CLUSTER_ISSUER_NAME`. |

The operator does not see any other parts of `NebariConfig`. In particular, it does not know which cluster provider is in use.

## 11.5 NIC's Responsibilities (Summary)

- Pin a known-good operator chart version in `pkg/argocd/templates/apps/nebari-operator.yaml`
- Render the operator's ArgoCD Application into the GitOps repo with the correct sync wave (after Keycloak, cert-manager, and Envoy Gateway are ready)
- Render `values/nebari-operator/base.yaml` with the Keycloak integration env vars and TLS issuer name listed in §11.4

That's it. NIC does not reconcile `NebariApp` CRs, does not implement the operator's controller, and does not ship any `api/v1alpha1/` package. If you find documentation that says otherwise, it is out of date.

## 11.6 Operator Upgrade Path

Bumping the operator version:

1. Update the chart `targetRevision` in `pkg/argocd/templates/apps/nebari-operator.yaml` to the new release (chart versions drop the `v`, e.g. `0.1.2`).
2. Update `manager.image.tag` in `pkg/argocd/templates/values/nebari-operator/base.yaml` to the same release (with the `v`, e.g. `v0.1.2`), dropping the old `@sha256:…` digest, then run `make images-plan` and set the tag to the `tag@sha256:…` value it prints. NIC pins the image there, so the chart's default image tag is not used: bumping only the chart leaves the old operator running. `TestChartAppVersionMatchesImageTag` fails if the two disagree.
3. Check the chart's `values.yaml` for renamed or new keys that `values/nebari-operator/base.yaml` relies on (`manager.image`, `manager.env`, `manager.envOverrides`, `manager.resources`, `rbac.helpers`). `base.yaml` sets `manager.env: []`, which replaces the chart's whole default list, so a variable a new chart adds there is dropped unless it is moved into `envOverrides`.
4. Land the change, then run `nic deploy --regen-apps` on existing clusters so the GitOps repository gets the new values; Argo CD rolls out the new operator version on its next sync.

## 11.7 References

- Upstream operator repo: <https://github.com/nebari-dev/nebari-operator>
- ArgoCD app manifest: `pkg/argocd/templates/apps/nebari-operator.yaml`
- Helm values: `pkg/argocd/templates/values/nebari-operator/base.yaml`
- Operator chart: `oci://quay.io/nebari/charts/nebari-operator`
- Related discussion of `publicRoutes` + `enforceAtGateway` interaction: [`nebari-operator#118`](https://github.com/nebari-dev/nebari-operator/issues/118)
