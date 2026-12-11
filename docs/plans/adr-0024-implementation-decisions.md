# ADR-0024: decisions left for the implementation

The proof of concept for [ADR-0024](../adr/0024-scope-nic-to-the-cluster-nebari-runs-on.md) (PR #812, issue #729) was built between 2026-12-07 and 2026-12-11, on this branch and on `main` of [nebari-charts](https://github.com/nebari-dev/nebari-charts). It was meant to show that the design holds, not to be merged, so many decisions were deliberately left for the real implementation. This document lists them, so that whoever picks this up, including me, can judge how much work is left before deciding to do it.

Each item says what the PoC does today and, where there is one, the direction we lean towards. Items marked **Workaround** are in the PoC's code and have to be replaced before anything ships.

## Migration of existing clusters

This is the biggest open item and the one that decides whether the change can be adopted at all. Every cluster deployed today has its foundational software as manifests NIC rendered and committed to a GitOps repository, synced by about 16 Argo CD Applications under a root App-of-Apps. After this change the same software comes from three charts installed by two Applications, with different resource ownership (Helm labels instead of NIC's), and the DNS records are owned by external-dns instead of NIC. Nothing in the PoC moves a cluster from one model to the other. It was only tested on fresh clusters.

To decide:

- Whether there is a migration tool, or a detailed guide, or both. Discussed on 2026-12-11: a tool is preferred for clusters we and our users operate (JATIC, our internal platform).
- Which resources can be adopted in place by the new Applications and which have to be recreated. Keycloak's database, the CloudNativePG clusters, PVCs and certificates must survive. The names were kept identical to NIC's on purpose, which helps adoption.
- How to retire the old Applications without Argo CD pruning what the new ones are about to adopt (non-cascading deletes, `Prune=false`).
- How external-dns takes over records NIC created. Today NIC's records have no TXT ownership marker, so external-dns will not touch them, and the CNAMEs it wants to create collide with them.
- What happens to the manifests in the existing GitOps repositories, and to the user changes in them.
- How software packs installed the old way keep working, for example those that name the `nebari-apps` Argo CD project, which the PoC does not create.
- What a rollback looks like if the migration fails halfway.

## NIC

- **The repository stays required.** The PoC still requires `repository` in validation. The ADR makes it optional, so everything installs with defaults without one. To build.
- **Writing to git.** The PoC removes every git write. On 2026-12-11 Chuck argued for keeping an optional write of the Applications to an existing repository, as a convenience that does not grow NIC's scope, as long as NIC does not create repositories. To decide between that and the ADR's `nic app`, which prints the file for the user to commit. Neither is built.
- **One read-only credential.** Argo CD only reads the repository now. The write credential and `argocd_auth` have no job left. To remove from the config.
- **Workaround: values NIC puts on `nebari-root`.** `nebariRootValues` in `pkg/nic/deploy.go` sets the certificate type, the operator's issuer, the trust bundle and a generated Redis password, only when it creates `nebari-root`. A later change in `config.yaml` is ignored silently, and committing `nebari-root` to a repository puts the Redis password there in plain text. Direction: the certificate settings become shared keys on the cluster Secret at every deploy, like the domain, the `nebari-argocd` wrapper maps them to the charts, and the Redis password goes away when the landing page creates its own. Then `nebariRootValues` is empty.
- **`certificate.files` and `certificate.env`.** NIC creates a TLS Secret from local files for the `existing` certificate type. To decide where that goes when NIC stops touching Nebari's namespaces.
- **Workaround: pinned revisions.** The add-ons Application reads `charts/nebari-addons` from this branch by name, and `nebari-root` reads `nebari-charts` from `main`. Direction: the add-ons follow the version of the `nic` binary (its tag, or its commit for a development build), and Nebari is pinned to the version the NIC release was tested with. Later, both come from packaged charts in a registry.
- **Argo CD versions a user pinned.** When a user pins Argo CD or an add-on in `values/addons.yaml`, a newer NIC does not move it. The ADR says NIC warns about it. The warning is not built.
- **Argo CD install failures.** A failed Argo CD install is only a warning and `nic deploy` exits 0, and it leaves the Helm release in `pending-install`, which blocks the next deploy until a manual uninstall. Both exist on `main` too. The 1.4 MB ApplicationSet CRD timed out once on a new EKS cluster, and not on later runs. To fix on a branch of its own.
- **What `nic deploy` reports.** It waits up to 5 minutes for the load balancer and reports only that. When the add-ons chart fails to render, the user sees a timeout and not the reason. Direction: wait for the add-ons and `nebari-root`, and print the status message of any Application still failing. With a DNS provider configured it prints nothing about DNS at all, so a closing line saying external-dns creates `<domain>` and `*.<domain>` is worth adding. The closing banners still mention Keycloak and an Argo CD hostname from the old flow.
- **Argo CD login through Keycloak.** It works on `main` and not in the PoC, because it relied on NIC knowing both Argo CD and the realm. Direction: the `nebari-argocd-ui` NebariApp provisions the client, the operator writes its Secret into `argocd`, and Argo CD's settings point at it. To check: whether Argo CD reads a Secret without its label, who applies Argo CD's settings, and how Argo CD trusts Keycloak on a self-signed cluster.
- **An Argo CD project for packs.** NIC creates `nebari-apps` for packs today and locks down `default`. The PoC creates neither.
- **Longhorn.** Still installed from Go, and its backups are not configured on the branch (the credential Secret and role came from the old foundational install). To decide whether Longhorn becomes an add-on, which Hetzner needs, while it leaves AWS (#711).
- **Code that is no longer called.** `pkg/argocd`'s templates, `writer.go`, most of `foundational.go` and `project.go`, `pkg/git`, the push side of the repository providers, the local repository provider, `--regen-apps` and `DeployOptions.RegenApps`. To remove. What stays in `pkg/argocd` is installing Argo CD, the cluster Secret and the two Applications.
- **Config fields that became chart values.** `aws_load_balancer_controller.chart_version`, `cluster_autoscaler.chart_version` and `image_tag`. To decide whether they go.
- **`cmd/imagepin`.** It reads the add-ons' chart versions from Go code that was deleted, so its tests fail on the branch. It has to render `charts/nebari-addons` instead, and the image scanning of Nebari's own images probably moves to `nebari-charts`.
- **Docs.** `AGENTS.md`, the design docs and the generated reference describe the old flow.

## DNS

- **No DNS block.** external-dns is only installed when `config.yaml` has a `dns` block. Without one, NIC should print the records to create by hand, as today. Not tested on the branch. This is the case of environments where DNS records are requested from another team, and it has to degrade cleanly, with no external-dns errors.
- **Other DNS providers.** Only Cloudflare is mapped. Route53 and Azure DNS should use a workload identity created by the infrastructure instead of a token.
- **Shared zones.** A Cloudflare token is scoped to a zone and not to a subdomain, so the credential in the cluster can edit the whole zone, whatever external-dns is told. Clusters that share a parent domain and must not affect each other need a delegated zone each. To document, or to require.
- **external-dns deletes records when it is told the wrong thing.** With `policy: sync`, a wrong annotation prefix made it delete every record it owned, and nothing warned. Needs a test that renders the Nebari charts with NIC's load balancer annotations and checks the gateway's Service carries the annotation under the prefix of the pinned external-dns version.
- **Destroy timing.** NIC deletes the Gateways and does not wait for external-dns. On AWS the records were gone after destroy, but how long it took was not measured. A cluster torn down quickly can leave records behind.
- **Certificates per hostname.** The wildcard record does not change that the operator issues one certificate per hostname, which counts against Let's Encrypt's limits on domains with many apps. A wildcard certificate needs DNS-01 and the DNS credential in cert-manager.

## Add-ons chart

- **One render for every add-on.** A mistake in one add-on's template, or a user value that does not match it, stops every add-on, including the load balancer controller everything else needs. To decide whether a missing value skips that add-on instead of failing the chart. Needs a CI test that renders the chart with the `infra` value each provider's Go code produces, and a schema for `infra`.
- **How overrides merge.** `mergeOverwrite` merges maps and replaces lists, so a user's `tolerations` drops the ones from `infra`. To document in the ADR and the user docs, as asked on 2026-12-11.
- **Untested add-ons.** The GPU Operator and the EFS StorageClass are written and were never run. The Azure Files NFS class (#766) and a Longhorn template are not written.
- **Argo CD managing itself.** Argo CD is an add-on after the first install, so a user can patch it without a NIC release. If an upgrade breaks it, the fix is a manual `helm upgrade`. To confirm with the team, as it was raised as possibly controversial.

## nebari-charts

- **Workaround: Keycloak passwords.** A plain Job creates them. Direction: the nebari-operator creates them at startup when missing. Its admin credential is already loaded lazily and its ClusterRole can create Secrets. Not checked: leader election with several replicas.
- **Who generates passwords in general.** Preferred: each owner generates its own (the operator for Keycloak, the landing page for Redis). A general generator was considered and not chosen. ADR-0022's `user-secrets-kek` is another one coming. Requirements: works out of the box, the user supplies nothing, no external store, the same under Helm and Argo CD.
- **The realm setup Job.** Direction: Keycloak imports the realm at startup and the operator owns the `groups` scope. This departs from ADR-0009, which has to be revisited.
- **The operator's issuer.** The certificate type has to be set in two charts today. Direction: the `nebari` chart records the issuer on the Gateway and the operator reads it there, with the environment variable as a fallback.
- **CI.** The helmfile install on kind, a lint that fails on hooks and sync waves in any chart that depends on another, and an Argo CD install test that guards the no-hooks rule across Argo CD upgrades.
- **Where the platform contract's tests live.** In `nebari-charts` or in the operator. Undecided.
- **Packaging and publishing** through `helm-repository` to `quay.io/nebari/charts`.
- **Ported without review.** The charts copied what NIC renders today to make the first comparison exact: name overrides, the namespace layout, resources and probes, the collector's debug exporter, `keycloakBasePath`, the `gateway.hostPorts` block. Each needs a decision.
- **What happens when an annotation is missing on the cluster Secret.** Not tested.
- **Single-namespace installs.** Out of scope, but the `nebari` chart should keep its cluster-scoped resources few and switchable so they are not ruled out.
- **Pod Security labels** on the namespaces.
- **Out of sync resources.** On Argo CD 3.4.4 the `nebari` Application stays OutOfSync on the ClusterIssuer, the Gateway and two HTTPRoutes, and the Nebi pack on its Postgres StatefulSet, while Healthy. The Gateway's case is the operator adding listeners. To fix with ignore rules or server-side diffs.

## Other repositories

- **nebari-landing.** No hook for the Redis password and no hard-coded Argo CD annotation.
- **nebari-operator.** Create the Keycloak credentials, read the issuer from the Gateway, own the `groups` scope, a namespace override in its chart, and the landing page visibility fields (`landingPage.visibility`, `requiredGroups`) in a released CRD so the Argo CD card shows for admins only.

## Testing

- **Hetzner and Azure.** Only AWS and kind were run. Azure should be straightforward. Hetzner needs Longhorn.
- **The user journey suite** was not run against a cluster deployed this way. Its constants for the `argocd` client and groups, and `pkg/argocd/python_constants_test.go`, have to follow.
- **The deployment tests and `deploy-nebari-action`** have to change, since NIC no longer commits to the CI GitOps repository. Installing a pack no longer needs a commit when the repository is optional.
- **Helm 3** for the charts. Only Helm 4 was used.
