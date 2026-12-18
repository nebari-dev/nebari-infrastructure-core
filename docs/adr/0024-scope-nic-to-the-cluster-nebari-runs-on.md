# ADR-0024: Scope NIC to the cluster Nebari runs on

## Status

Proposed

## Date

2026-12-01

## Context

We've come to a point where NIC owns too much. Besides creating the Kubernetes cluster, it also:

- Resolves an existing remote repository, holds credentials to push to it, renders the foundational software with the cluster settings, and commits it.
- Installs and configures Argo CD, and generates the platform's credentials (the Keycloak admin and the OIDC clients). It creates them, the rendered manifests reference them, and `nic outputs` reads them back.
- Installs cloud specific add-ons (e.g., the AWS Load Balancer Controller, Cluster Autoscaler and GPU Operator) on every deploy, with versions and values built into the binary.
- Optionally, creates DNS records in Cloudflare pointing to the cluster's load balancer.

It also seems we've been thinking about growing NIC and making it own more things. For example:

- We have discussed providers extensively, not only for the cluster, but also for the [repository](0015-repository-provider-abstraction.md), [DNS](../design-doc/implementation/09-dns-provider-architecture.md), and [certificates](https://github.com/nebari-dev/nebari-infrastructure-core/issues/187). While this follows in principle a modular architecture, and the long term goal is to have the specific implementations [out of tree (à la Terraform)](0004-out-of-tree-provider-plugins.md), it still means having NIC own these different components, and it implies that we, or the community, will write integrations for several providers (e.g., GitHub, GitLab, or [BitBucket](https://github.com/nebari-dev/nebari-infrastructure-core/issues/701) for the repository, and [Route53, Azure DNS and Google Cloud DNS](../design-doc/appendix/16-configuration-reference.md) for the DNS).
- We are designing spins, curated sets of packs that are deployed together, [as something NIC generates](https://github.com/nebari-dev/nebari-infrastructure-core/pull/549). Depending how we answer [both questions about spins](https://github.com/nebari-dev/nebari-infrastructure-core/issues/670), that could potentially mean NIC owning either the wiring, lifecycle, or just rendering of spins in one way or another.
- We keep adding commands and conventions for managing software. [One issue](https://github.com/nebari-dev/nebari-infrastructure-core/issues/793) asks NIC to decide where packs should live in a GitOps repo. A [quickstart that picks packs by persona](https://github.com/nebari-dev/nebari-infrastructure-core/issues/752) makes sense, but only as a pointer to a predefined bundle of packs. If NIC renders and commits the packs itself, it becomes one more way of owning software.
- We keep adding platform features to NIC: [backup and restore](https://github.com/nebari-dev/nebari-infrastructure-core/issues/761), [per-user secrets](https://github.com/nebari-dev/nebari-infrastructure-core/issues/763), [bucket provisioning for packs](https://github.com/nebari-dev/nebari-infrastructure-core/issues/660). Each one of these makes sense and comes from real use cases, but each one ends up, partially or completely, in NIC because it is where the cluster's software is defined today.
- We expose settings one at a time. There is [no override point for EnvoyProxy settings, and `--regen-apps` erases edits to it](https://github.com/nebari-dev/nebari-infrastructure-core/issues/797). [Pod identity for the load balancer controller needs plumbing](https://github.com/nebari-dev/nebari-infrastructure-core/issues/295) through to the EKS module. A [high availability setting for the foundational software](https://github.com/nebari-dev/nebari-infrastructure-core/issues/757) and a [request buffer limit for the gateway](https://github.com/nebari-dev/nebari-infrastructure-core/pull/799) each mean a new field in `config.yaml`. Every setting NIC does not expose becomes an issue, a new configuration option, and eventually a new NIC release.

This ADR is an attempt to redirect our efforts and actually go in the opposite direction: split NIC into different layers, decoupling software from the infrastructure while still having NIC be the tool that creates and manages a cluster where Nebari works out of the box.

[A relevant issue](https://github.com/nebari-dev/nebari-infrastructure-core/issues/729) was opened a while ago to outline how this decoupling could look like. @oldsj offered his experience running NIC and [highlighted two further points that generate friction](https://github.com/nebari-dev/nebari-infrastructure-core/issues/729#issuecomment-7017525934). Based on the original issue and the comment, it seems there are currently six layers in the Nebari ecosystem, all of them involving NIC in some fashion:

| Layer | What | NIC's role |
|---|---|---|
| Infrastructure | Cluster, networking, and other cloud resources | Creates and manages it |
| Delivery | How software gets into the cluster and stays reconciled | Installs Argo CD, configures it and its projects, and writes the repo it syncs |
| Add-ons | Cluster components that depend on the cloud or the hardware (load balancer controller, autoscaler, GPU Operator, external-dns) | Installs them on every deploy, with versions and values built into the binary |
| Foundational software | Keycloak, Envoy Gateway, cert-manager, OTel | Renders the manifests and commits them to the repo |
| Operator | The nebari-operator, which gives packs routing, TLS and SSO on top of the foundational software | Renders and commits the manifests that install it |
| Software packs | The applications users run on top of Nebari | None yet. The [quickstart](https://github.com/nebari-dev/nebari-infrastructure-core/issues/752) and [spins](https://github.com/nebari-dev/nebari-infrastructure-core/pull/549) would have it install packs |

## Decision

NIC is scoped to the cluster Nebari runs on. This means it creates the infrastructure, installs Argo CD once, and creates two Argo CD Applications, one for the add-ons and one for Nebari. It stops managing the foundational software and the operator. Both are versioned as Helm charts that install on any cluster that meets the cluster requirements, via Helm directly, or using GitOps tools like Flux or Argo CD. The add-ons stay in NIC because they depend on the infrastructure it creates, but they are packaged in a Helm chart that is applied via Argo CD. NIC sets their versions and values, and users can override any of them. Argo CD is one of those add-ons, so after the first install it manages itself. Furthermore, NIC does not commit and push manifests to a git repo, nor calls the API of a DNS provider.

The following table shows the responsibilities that are removed from NIC and the way they will be handled instead:


| Removed from NIC | Handled by | Section |
|---|---|---|
| Rendering manifests, committing and pushing them to a git repo | Charts pulled from a registry. The repo belongs to the user, and NIC only reads it | [The user repo](#the-user-repo) |
| Holding git write credentials and an integration per git host | A read-only token, only for a private repo | [The user repo](#the-user-repo) |
| Creating and deleting DNS records, with code for each DNS provider's API | external-dns, an add-on | [Add-ons](#add-ons) |
| Generating the platform's credentials (Keycloak admin, OIDC clients) | The charts and the operator, inside the cluster | [Foundational software](#foundational-software) |
| Building add-on values in Go and reinstalling them on every deploy | A chart that Argo CD applies, with user overrides | [Add-ons](#add-ons) |
| Upgrading Argo CD with Helm on every deploy | Argo CD manages itself, as one of the add-ons | [Delivery](#delivery) |
| Upgrading Nebari | The user bumps a version, and Argo CD applies it | [Upgrades and patches](#upgrades-and-patches) |
| Installing on clusters it did not create (the `existing` provider) | The Nebari charts, with Helm | [Infrastructure](#infrastructure) |

One `config.yaml` still deploys a working cluster on every supported provider, including kind. Turning one config into working infrastructure on each of the providers is where NIC still adds the most value.

## Design

The design keeps the six layers mentioned in this ADR's context but changes who owns each one. NIC owns the infrastructure. Nebari becomes the foundational software and the operator, and software packs belong to their authors. Argo CD and the add-ons are in between, with NIC installing them and deciding their versions and values, but allowing users to override each one of them.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../assets/adr-0024-layers-dark.png">
  <source media="(prefers-color-scheme: light)" srcset="../assets/adr-0024-layers-light.png">
  <img alt="The six layers from infrastructure to software packs, the two contracts between them, and who owns each layer: NIC, Nebari or pack authors" src="../assets/adr-0024-layers-light.png">
</picture>

Ownership is not the same for every layer, and it changes after the first deploy:

| Layer | Who sets it up | Who changes it afterwards |
|---|---|---|
| Infrastructure | NIC | NIC only, from `config.yaml` |
| Delivery (Argo CD) and add-ons | NIC, with versions and values it was tested with | NIC on every deploy, and the user for anything they override. A user's override always wins |
| Foundational software and operator | NIC, once, at the Nebari version it was tested with | The user only. NIC never changes Nebari again |
| Software packs | The user | The user |

Two contracts separate the layers. First, the cluster requirements are things a cluster has to provide for Nebari to be able to run on top of it. A cluster deployed via NIC meets these requirements out of the box but any other cluster deployed outside of NIC can also meet them on its own. Second, the platform pack contract ([ADR-0023](https://github.com/nebari-dev/nebari-infrastructure-core/pull/781)) describes what Nebari offers to software packs.

The workflow of deploying a cluster via NIC to run Nebari on top of it would look like this:

1. **Infrastructure**: NIC reads a `config.yaml` file and creates the cluster and the required cloud resources.
2. **Delivery**: NIC installs Argo CD if the cluster does not have it yet. It then writes what Nebari needs to know about the cluster (e.g., the domain, the storage class, the ports) on Argo CD's cluster Secret, and creates two Applications. The add-ons Application carries what NIC knows about the infrastructure and is rewritten on every deploy. The Nebari Application is only created if it is missing. If `config.yaml` specifies a repo, NIC also points Argo CD at it. Users keep the Nebari version, their overrides, and their own apps there.
3. **Add-ons**: Argo CD pulls the add-ons chart and installs the relevant ones based on what NIC wrote on the Application. Argo CD is one of them, so from this point on it manages itself. NIC waits until they are healthy. At that point, the cluster has met the requirements (i.e., the first contract).
4. **Foundational software**: Argo CD pulls the Nebari charts and installs them, providing the foundational software. NIC waits until they are healthy.
5. **Operator**: it is installed by the same Nebari charts. It reports the platform's health in one resource, `NebariPlatform`. NIC waits until that resource is Ready, concluding a successful deployment. At that point, Nebari is running and software packs can be added (i.e., the second contract).
6. **Software packs**: users install them, using a tool like Argo CD or with Helm. The operator gives each one routing, TLS, SSO, and everything else offered as part of the second contract.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../assets/adr-0024-architecture-dark.png">
  <source media="(prefers-color-scheme: light)" srcset="../assets/adr-0024-architecture-light.png">
  <img alt="How a deployment works. NIC creates the infrastructure, installs Argo CD once, and on every deploy writes the add-ons Application and the cluster values on Argo CD's cluster Secret. The cluster values configure Nebari. Argo CD pulls the charts and syncs the user repo, and installs the software packs, Nebari and the add-ons. Fill colours show who owns each part: NIC, Nebari, pack authors or the user. Dotted areas show who manages it on the cluster: NIC, the user, or NIC unless the user overrides it" src="../assets/adr-0024-architecture-light.png">
</picture>

Every chart is published to an OCI registry and lives in one of three places:

| Repo | Contains |
|---|---|
| NIC | the CLI and the add-ons chart |
| Nebari charts | the `nebari-base`, `nebari-controllers` and `nebari` charts, and the `nebari-argocd` wrapper |
| One per pack | specific software packs |

The add-ons chart is released with NIC, and Nebari has its own independent version. Specific things to Argo CD live in the `nebari-argocd` wrapper, so the Nebari charts contain nothing about Argo CD or NIC and keep working with plain Helm.

The sections below describe each layer in more detail.

### Infrastructure

NIC remains the CLI tool to parse a config.yaml file and deploy a local or cloud Kubernetes cluster and associated resources. It stops building the add-ons' values in Go and overwriting them on every deploy, and it stops rendering, committing and pushing the manifests with the foundational software and the operator. It also stops creating and deleting DNS records, which will be handled by [external-dns](https://github.com/kubernetes-sigs/external-dns), an add-on.

In the infrastructure step, NIC translates `config.yaml` into backend inputs (tfvars, hetzner-k3s, or kind config), creates the state backend and resolves `tofu` where relevant, and creates or upgrades the cluster. It then hands what it knows about the cluster to the two things that need it, in two different places.

What Nebari needs is the same on every provider, and it goes on Argo CD's cluster Secret as annotations.[^gitops-bridge] This Secret is how Argo CD records a cluster it deploys to. It is a Secret because for a remote cluster it holds credentials, but the values NIC adds to it are not secret. They go there because it is the only place in the cluster an ApplicationSet can read them from. The `nebari-argocd` wrapper reads them and passes them to the Nebari charts as plain Helm values. The Nebari charts never read the Secret and know nothing about Argo CD, so a cluster without Argo CD needs neither:

```yaml
metadata:
  labels:
    nebari.dev/cluster: "true"
  annotations:
    nebari.dev/domain: nebari.example.com
    nebari.dev/https-port: "443"
    nebari.dev/gateway-host-ports: "false"
    nebari.dev/load-balancer-annotations: '{"service.beta.kubernetes.io/aws-load-balancer-type": "external"}'
    nebari.dev/storage-class: gp3
    nebari.dev/rwx-storage-class: nebari-rwx
    nebari.dev/certificate-type: letsencrypt
```

What the add-ons need depends on the provider, and it goes on the add-ons Application as the `infra` value of the add-ons chart:

```yaml
infra:
  provider: aws
  clusterName: my-nebari
  region: us-west-2
  kubernetesVersion: "1.34"
  vpcId: vpc-0123
  loadBalancerController: true
  clusterAutoscaler: true
  ebs:
    type: gp3
  gpu:
    enabled: true
  dns:
    provider: cloudflare
    zoneName: example.com
    domain: nebari.example.com
  argocd:
    chartVersion: 9.7.1
    values: {}
```

The two places have different rules because they have different readers. The keys on the cluster Secret only grow. The `nebari-argocd` wrapper reads them by name and it is released with Nebari, not with NIC. So NIC never renames or removes one without a deprecation period, and an older Nebari keeps working on a newer NIC. The `infra` value can change freely, because only the add-ons chart reads it and that chart is released with NIC. NIC already owns the add-ons Application and rewrites it on every deploy, so it does not need the cluster Secret to pass these values. Each cluster provider returns its own typed set of values, and the templates of the chart decide what to do with them. On a cluster NIC did not create, the user writes the same values by hand in `cluster.yaml` (see Foundational software).

Running `nic deploy` again is idempotent and only changes the infra and the values above when the `config.yaml` file has changed. It can also change the version of Argo CD and the add-ons if a new binary shipping new versions is used, and that's how users are expected to upgrade those components, unless they pinned a version themselves. NIC does not run Helm against Argo CD again once it is installed. NIC never changes Nebari, the software packs, or any user overrides.

`nic destroy` runs in this order:

1. Pauses Argo CD, so nothing recreates what it deletes. NIC scales its application controller to zero.
2. Deletes every Gateway and every LoadBalancer Service, and waits for the load balancers to go. NIC does not look for them by name, so it needs no knowledge of the foundational software. Today the AWS provider deletes `nebari-gateway` in `envoy-gateway-system` by name. Deleting the Gateways is also what removes the DNS records: the gateway's Service goes with its Gateway, and external-dns, still running, sees it go and deletes the records it created. NIC does not call the DNS provider and does not wait for external-dns.
3. Sweeps what is left through the cloud's API, by cluster tag. This includes load balancers, target groups and security groups. This works whoever created them, and when the cluster is unreachable.
4. Destroys the cluster.

Given that NIC becomes the tool to bootstrap and manage a cluster, and does not install Nebari directly, the `existing` provider becomes obsolete and is removed.

A cluster deployed via NIC meets the cluster requirements. These include a Kubernetes version range, a default StorageClass, optionally an RWX one, LoadBalancer Services or a gateway host address, GPU nodes if needed, and the values Nebari reads from the cluster Secret or from `cluster.yaml`.

### Delivery

NIC always installs Argo CD and uses it to deliver everything that goes in the cluster. All charts can still be installed directly via Helm, but having Argo CD means NIC only needs one way of installing things, which is creating Applications. Since Argo CD pulls charts from a registry and an Application is just a resource in the cluster, a GitOps repo is not strictly needed, so it becomes optional.

NIC creates two Applications and that's the only way it installs software through Argo CD:

| Application | Points at | After the first deploy |
|---|---|---|
| `nebari-addons` | the add-ons chart, at the version of the `nic` binary | NIC rewrites it on every deploy, with the `infra` value. Users do not edit it. They change the add-ons from `values/addons.yaml` in their repo, which NIC never touches |
| `nebari-root` | the `nebari-argocd` wrapper chart, at the exact version this NIC release was tested with | NIC creates it if missing and never touches it again. Users bump the version |

They are two Applications because they have two owners. NIC keeps writing the first one, and hands the second one over. The Nebari Application is called `nebari-root` because the wrapper it installs already generates an Application called `nebari` for the main chart.

The two charts they point at are built differently. The add-ons chart is a plain Helm chart with one Application per add-on, because NIC writes the values it needs directly on `nebari-addons`. The `nebari-argocd` wrapper contains ApplicationSets instead, because an ApplicationSet can read the cluster Secret and pass its values to the charts, which a plain Application can't do.[^cluster-generator] This is what allows NIC to create `nebari-root` once and never touch it again, even when the domain or another cluster value changes later. The wrapper also pins the versions of `nebari-base`, `nebari-controllers` and `nebari` that were tested together, so upgrading Nebari means bumping one number. It also contains one Application that syncs the `apps/` directory of the user repo, if one is configured.

Argo CD itself is installed via the Helm SDK, only when the cluster does not have it yet. After that it is one of the add-ons: an Application in the add-ons chart points at the upstream `argo-cd` chart, with the same values NIC installed it with. So Argo CD upgrades itself when a new NIC release brings a new version of that chart, and users can change its version and values like those of any other add-on. NIC only configures what Argo CD needs to be able to pull charts (i.e., the org CA, the proxy settings, and the repository credentials if the user repo is private). SSO is enabled once Nebari is running, as the identity provider doesn't exist before that. `NebariPlatform` contains the issuer URL in its `spec`, so once it is Ready, NIC reads it and adds the SSO settings to the values of Argo CD on `nebari-addons`, and Argo CD applies them to itself. This only requires NIC to know about OIDC and not about Keycloak. Who creates the client and its secret is still open (see Consequences). The Argo CD dashboard is exposed like any other app on the platform, as a NebariApp the wrapper creates, so the operator gives it a route and a certificate.

As mentioned before, NIC does not write to a local nor a remote git repo. Writing to a repo means NIC would need push credentials, an integration per git host, and code to handle conflicts with what users committed. Teams already know how to create a repo and open a PR, and they do it with their own review process.

The user repo is optional. Without one, everything is installed from the registry with default values, and NIC needs no git client and no credentials. With one, `config.yaml` points at it:

```yaml
repository:
  url: https://github.com/my-org/platform
  path: clusters/prod       # optional, the directory for this cluster. Default is the repo root
  revision: main
  token_env: GIT_TOKEN      # only for a private repo
```

NIC only reads from this repo. It tells Argo CD which directory to sync, adds the repo to the add-ons Application as the source of `values/addons.yaml`, and creates a read-only repository Secret if the repo is private.

A repo that is configured has to exist and have its branch, even if it is empty. Argo CD cannot sync an Application with a source it cannot resolve, so a missing branch would block the add-ons, and it would only show up after the cluster is created. NIC checks it before provisioning anything, with one read-only request and the same credential Argo CD will use. The files inside are all optional.

`path` is the directory for one cluster, so one repo can hold several clusters. Under it, two locations are hardcoded by convention:

```
apps/                 # Applications that Argo CD syncs: nebari-root.yaml, packs, anything else
values/addons.yaml    # overrides for the add-ons, created by the user when needed
```

`apps/nebari-root.yaml` is the Nebari Application, and it is where users bump the Nebari version and set their overrides:

```yaml
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: nebari-root
  namespace: argocd
spec:
  project: default
  source:
    repoURL: <registry>/nebari-charts
    chart: nebari-argocd
    targetRevision: 1.4.0          # bump this to upgrade Nebari
    # helm:
    #   valuesObject:
    #     nebari:
    #       keycloak:
    #         replicas: 2
    #     nebari-controllers: {}
    #     nebari-base: {}
  destination:
    name: in-cluster
```

Overrides go in one section per chart (`nebari-base`, `nebari-controllers` and `nebari`), and the wrapper rejects sections it does not know, so a misplaced key results in an error instead of being silently ignored. Cluster values are not part of this file, as the wrapper reads them from the cluster Secret. The wrapper merges each section over the values it builds from the Secret, so a value set here always wins. Maps are merged key by key, and any other value, including a list, replaces the one underneath, so users who set `tolerations` give the whole list. A value set to `false`, an empty string or `0` replaces the one underneath too, so users can turn off something the cluster turned on.

To make it easier to get started, a new `nic app` command prints this file so users can commit it to their repo, similar to `flux install --export`:

```
nic app > nebari-root.yaml
nic app -o ~/platform/clusters/prod/apps/nebari-root.yaml
nic app --version 1.4.0 > nebari-root.yaml
```

It needs neither a `config.yaml` nor a cluster. The version is the one the `nic` binary was tested with, unless `--version` is passed. Users with a prepared repo don't need to run it.

The first deploy works with a single command, regardless of whether the file has been pushed, because NIC creates the Application in the cluster with the version the binary was tested with. Without a repo, users change the version in the cluster directly, with `kubectl` or the Argo CD UI. With a repo, the copy in `apps/nebari-root.yaml` takes over as soon as it is pushed, even if its version differs from the one NIC installed, and a later `nic deploy` leaves it as it is. Until then, the cluster runs on defaults.

Updating a chart should not run Terraform, and it should not risk rolling nodes because an AMI changed. Software changes go through the delivery tool, such as ArgoCD, which already knows how to sync, retry and roll back.

The following table shows how each component is upgraded, and how a fix can be applied without waiting for a release:

| What | Normal path | Without waiting for a release |
|---|---|---|
| Argo CD | a new NIC release, then `nic deploy` | the chart version or the image tag under `argocd` in `values/addons.yaml` |
| Add-ons | a new NIC release, then `nic deploy` | the chart version or the image tag of that add-on in `values/addons.yaml` |
| Nebari | bump the version in `apps/nebari-root.yaml` | the image tag of one component, in the same file |

None of the paths in the last column needs a deploy. Argo CD picks the change up from the repo.

### Add-ons

The add-ons are the components a NIC cluster needs to meet the cluster requirements (e.g., a load balancer controller, an autoscaler, external-dns). They are not part of Nebari, as users with their own cluster already have their own, and they depend on the infrastructure NIC creates. For example, the autoscaler's version has to match the cluster's Kubernetes version, and the load balancer controller needs the VPC and a role created in tofu. This is why they stay in NIC.

They are packaged as one chart in the NIC repo, released with NIC under the same version. The chart contains no add-on code. It is a plain Helm chart with one Argo CD Application per add-on, each one pointing at the upstream chart and its version, and rendered only when the `infra` value says the cluster needs it. This means Argo CD only pulls the charts of the add-ons that are enabled, so a Hetzner cluster never downloads the AWS Load Balancer Controller, and each add-on has its own health and sync status. The Go code only passes facts about the cluster, and the templates hold everything that is specific to an add-on.

The following table shows the add-ons, what enables each one, and how they differ between providers:

| Add-on | Enabled by | Provider differences |
|---|---|---|
| Argo CD | always | none. It is the one add-on NIC installs itself first, with Helm |
| AWS Load Balancer Controller | `provider: aws` | AWS only |
| Cluster Autoscaler | `clusterAutoscaler: true` | role and cluster name from the provider's values |
| GPU Operator | `gpu.enabled: true`, set when any node group has GPUs | which components run, for example no driver on the EKS NVIDIA AMI |
| external-dns | `dns.provider`, set when `config.yaml` has a `dns` block | a token Secret for Cloudflare, a workload identity for Route53 or Azure DNS |
| StorageClasses | always | which classes exist and what backs them (see [Storage](#storage)). They have no upstream chart, so they are templates in the add-ons chart |
| Longhorn | `provider: hetzner` | Hetzner only, where no managed shared filesystem exists |

There is no list of add-ons in `config.yaml`, as the infra already knows whether it has GPUs, an autoscaler or a DNS zone, and NIC writes that in the `infra` value.

There will always be a setting nobody exposed yet. Today that means a hand patch that the next deploy reverts, so teams hold deploys until NIC ships the option. With the add-ons applied via Argo CD, NIC sets each add-on up and users can change any part of it from `values/addons.yaml` in their repo. NIC never touches this file, and what it says always wins over what NIC sets:

- Any value of the upstream chart. It is merged over the values NIC sets with the same rules as the Nebari overrides (see [Delivery](#delivery)): maps key by key, while lists and every other value, `false` included, replace what NIC set.
- The version of the upstream chart, with `chartVersion`. NIC warns on deploy when a pinned version differs from the one it was tested with, as the add-on then stops following NIC releases.
- Whether the add-on is installed, with `enabled`. This is how users run their own external-dns, or enable the GPU Operator when the `infra` value left it off.

`values/addons.yaml` has one section per add-on:

```yaml
cluster-autoscaler:
  extraArgs:
    scale-down-unneeded-time: 5m
gpu-operator:
  enabled: true
argocd:
  chartVersion: 9.7.2
```

NIC does not create this file, and the add-ons Application ignores it while it is missing. A change in it reaches the cluster without a deploy, and the next `nic deploy` keeps it. Changes made by hand with `kubectl` are still reverted, in this case by Argo CD, so they need to go in this file. There is no way to take the whole add-ons Application over. Being able to change every value, every version and whether each add-on runs covers what a takeover was for, and NIC keeps one Application it can always rewrite.

Turning an add-on off removes it from the cluster together with what it installed, so users can replace it with their own. There are three exceptions, where removing the add-on would break what depends on it. The load balancer controller keeps running, because removing it while load balancers exist would orphan them. Argo CD keeps running at the version it has. The StorageClasses are left in the cluster, because volumes use them.

DNS is the add-on that changes the most. The `dns` block stays in `config.yaml` with the provider, the zone and the env var holding the credential, but NIC only uses it to tell external-dns where to work and to create the credential Secret or the workload identity it needs. NIC has no code for any DNS provider's API. external-dns creates two records, the cluster's domain and a wildcard under it, both pointing at the gateway's load balancer. NIC adds both names to the load balancer annotations it already writes on the cluster Secret, as `external-dns.kubernetes.io/hostname`, so they land on the gateway's Service, and external-dns only reads Services. The Nebari charts know nothing about external-dns. Every hostname under the domain resolves from the start, so a new software pack needs no record and no deploy. With one record per hostname instead, a name looked up before its record exists gets a "does not exist" answer that resolvers keep for the zone's negative cache time, which was 30 minutes on the zone we tested, and users who open a new pack's URL too early are locked out for that long. It only changes records it created, and it only works on names under the cluster's domain, so the rest of a shared zone is left alone. The zone is selected by its name, so users don't have to look up an identifier. Adding a DNS provider to NIC means mapping its block in `config.yaml` to external-dns settings, instead of writing a client for its API.

Nebari needs two kinds of storage from a cluster. For RWO, it uses the cluster's default StorageClass, so nothing needs to be exposed and packs can leave the class name out. For RWX, NIC names the class `nebari-rwx` on every provider and publishes the name on the cluster Secret (`nebari.dev/rwx-storage-class`), which is empty when the cluster has no shared storage.

| Provider | RWO (default class) | RWX (`nebari-rwx`) |
|---|---|---|
| AWS | EBS, created by the StorageClasses chart | EFS today, FSx for OpenZFS later |
| Azure | `managed-csi`, built in | Azure Files NFS, opt-in ([#766](https://github.com/nebari-dev/nebari-infrastructure-core/issues/766)) |
| Hetzner | hcloud volumes | Longhorn |
| kind | `standard`, built in | none today |

Packs that create their own shared volume can take the class as a normal Helm value that defaults to `nebari-rwx`. This works out of the box on a NIC cluster, and on any other cluster the value is set to whatever class exists there.

Longhorn leaves AWS ([#711](https://github.com/nebari-dev/nebari-infrastructure-core/issues/711)) but stays as an add-on on Hetzner, where it is the only way to offer RWX. The CSI drivers stay where they are (i.e., managed add-ons in tofu on AWS, built in on Azure).

### Foundational software

Nebari installs on any cluster that meets its requirements, with or without NIC. Teams that already run Kubernetes should be able to try Nebari with a few `helm install` commands. The supported targets are a fresh cluster and a NIC cluster. The charts bundle their own controllers, so on a cluster that already runs one of them (e.g., cert-manager), its owner turns that one off with a value.

The foundational software and the operator ship as three Helm charts:

| Chart | What it holds |
|---|---|
| `nebari-base` | The controllers nothing else can start without, and their CRDs: cert-manager and Envoy Gateway |
| `nebari-controllers` | The controllers that need those: trust-manager, CloudNativePG and the nebari-operator |
| `nebari` | Everything that uses them: the Gateway, issuers, certificates, the Keycloak database, Keycloak, the OTel collector and the landing page |

They are three charts because each one needs the CRDs and the webhooks of the previous one to be in place first, and Helm cannot wait for that inside a single release.[^crd-charts] trust-manager, for example, cannot be in the same release as cert-manager, as it needs a certificate from it to start. The charts do not create their namespaces, which are applied first from one file, so all three charts agree on them. Installing Nebari is then:

```
kubectl apply -f namespaces.yaml
helm install nebari-base oci://.../nebari-base -f cluster.yaml --wait
helm install nebari-controllers oci://.../nebari-controllers -f cluster.yaml --wait
helm install nebari oci://.../nebari -f cluster.yaml
```

With Argo CD, they are three Applications generated by the `nebari-argocd` wrapper, which also creates the namespaces, instead of the 15 Applications in 6 waves used today. There is no ordering between them and there are no sync waves. Each one retries until what it depends on is there, with no limit on retries. For this to work, a chart that depends on another chart has no Helm hooks. In a sync that has hooks or waves, Argo CD waits for every resource it applied to be healthy before retrying the ones that failed to apply, so a resource rejected by a webhook that is not up yet can block the sync forever.[^argocd-sync]

`cluster.yaml` is a Helm values file with what Nebari needs to know about the cluster (e.g., the domain, the storage classes, the ports, the certificate settings). The same file is passed to each of the three charts, so they all use the same keys for these values. On a NIC cluster the wrapper builds these values from the cluster Secret, and on any other cluster the user writes the file by hand. The charts validate them with their `values.schema.json`, so a cluster that does not meet the requirements fails before anything is installed. That schema is the contract between the infrastructure and Nebari, and it is versioned with the chart, which means Nebari does not depend on NIC.

The platform's credentials are created inside the cluster instead of by NIC, which is what makes a plain Helm install possible:

- OIDC client secrets are created by the operator, which already creates a Keycloak client and its Secret for every NebariApp.
- The Keycloak database credentials are created by CloudNativePG.
- The Keycloak admin password and the realm admin's password are created by the operator, only if they don't exist yet. A hook Job in the chart is the usual way of doing this, but the charts cannot have hooks.
- Every other component creates its own credentials the same way, without a hook. The landing page does this for its Redis password.

The certificate settings (the type and the ACME account) stay in `config.yaml`, as they are about the cluster and its domain. They reach Nebari on the cluster Secret like the domain does. Two components need them, the Gateway and the operator, which issues one certificate per app, and they have to agree or apps are served with a certificate browsers don't trust. So the setting is given once and the operator reads the issuer from the Gateway.

The platform outputs (i.e., `oidcIssuerUrl`, the OTLP endpoints and `contractVersion`) belong to Nebari. The `nebari` chart derives them from the cluster values and writes them into the `NebariPlatform` resource, and the operator passes them on to packs.

A platform setting becomes a chart value instead of a field in `config.yaml`. Two open requests are good examples of this.

Replicas ([#757](https://github.com/nebari-dev/nebari-infrastructure-core/issues/757)) are values of upstream charts, so users can set them right away without any change in Nebari:

```yaml
helm:
  valuesObject:
    nebari:
      keycloak:
        replicas: 2
    nebari-base:
      cert-manager:
        replicaCount: 2
```

The gateway's request buffer limit ([#389](https://github.com/nebari-dev/nebari-infrastructure-core/issues/389)) belongs to a resource Nebari creates, so it first needs a template and a value in the `nebari` chart:

```yaml
helm:
  valuesObject:
    nebari:
      gateway:
        requestBufferLimit: 20Mi
```

In NIC today, this is [a `gateway` block in `config.yaml`, validation in Go and 33 changed files](https://github.com/nebari-dev/nebari-infrastructure-core/pull/799). In the chart, it is a `ClientTrafficPolicy` template, a default and a schema entry.

### Operator

The nebari-operator, together with the foundational software, is what fulfills the pack contract ([ADR-0023](https://github.com/nebari-dev/nebari-infrastructure-core/pull/781)). It also reports the health of the platform.

The operator reports the platform's health in one cluster-scoped resource, `NebariPlatform`, created by the `nebari` chart. Its `spec` contains the platform's configuration (e.g., the domain, the OIDC issuer URL, the telemetry endpoints, the RWX class, the contract version) and its `status` has a `Ready` condition plus one condition per check, so a failure shows what is pending:

| Condition | True when |
|---|---|
| `GatewayReady` | the Gateway has an address and accepts traffic |
| `CertificateReady` | the certificate for the domain is issued |
| `IdentityReady` | the issuer's discovery document is reachable from inside the cluster, over TLS the trust bundle verifies |
| `OperatorReady` | the operator is reconciling |

This means waiting for Nebari is the same command regardless of how it was installed:

```
kubectl wait nebariplatform/nebari --for=condition=Ready --timeout=20m
```

This is the same pattern NebariApp already uses for packs.[^status] For these checks the operator only observes, and it does not manage the Gateway, the certificate or Keycloak.

`nic deploy` waits for the cluster, then the add-ons, and then `NebariPlatform`, with a timeout. If the platform is not Ready in time, NIC prints the pending conditions and exits with a different code than a failed deploy, as the infrastructure is fine. The usual case is a certificate waiting on a DNS record. Without a `dns` block the user has to create it by hand, and NIC prints the record. With one, external-dns should have created it, so NIC points at its logs, which is where a credential that does not work shows up. `nic outputs --wait` resumes the wait.

### Software packs

This ADR does not set a format or a location for packs, and NIC does not render or manage them. A pack is a plain Helm release or Argo CD Application that can live in the user repo, in a repo per team, or be applied directly with `kubectl`.

Packs get the platform's values from the operator at runtime, so nothing has to be injected when they are installed. A NebariApp only names a subdomain and the operator adds the domain. The OIDC issuer URL, the app's public URL and the telemetry endpoints are written by the operator into the pack's namespace, next to the client Secret it already creates there, and pods read them as environment variables.

NIC does not read pack metadata or validate pack values either. ADR-0003 planned for NIC to read a `nebari-integration.yaml` from each pack, but that was never built and is superseded by this ADR.

## Consequences

**Good:**

- NIC no longer needs `pkg/git`, `pkg/providers/repository/`, the Cloudflare client in `pkg/providers/dns/`, `pkg/argocd/templates/`, `--regen-apps`, the `existing` provider, or the Go code that builds add-on values and installs Longhorn.
- A new DNS provider is whatever external-dns supports plus a small mapping in NIC, instead of an API client per provider.
- Updating software never runs Terraform, and a deploy never reverts a user's change to an add-on.
- Anyone with a cluster that meets the requirements can install Nebari with Helm.
- New Nebari features and settings ship as chart releases, instead of NIC releases and new fields in `config.yaml` ([#757](https://github.com/nebari-dev/nebari-infrastructure-core/issues/757), [#389](https://github.com/nebari-dev/nebari-infrastructure-core/issues/389)).
- NIC has one way to install software on a cluster, which is creating Argo CD Applications. The only exception is the first install of Argo CD.
- Argo CD and the add-ons can be upgraded or patched from the user repo, without a NIC release and without a deploy.
- A new software pack gets its DNS record without a deploy.

**Bad:**

- Argo CD is required on a cluster NIC creates. Users who want Flux or their own Argo CD on a NIC cluster have no supported path.
- A version of Argo CD or an add-on that a user pinned stays there when NIC moves on, so it can drift away from what NIC was tested with. NIC only warns about it.
- An upgrade of Argo CD is applied by the Argo CD being upgraded. If it breaks itself, the fix is a manual `helm upgrade`.
- The first deploy installs the Nebari version the `nic` binary was tested with, and `config.yaml` does not record it. A new Nebari release also reaches fresh clusters only after the next NIC release.
- Changing add-on settings needs a user repo. Without one, add-ons run with their defaults.
- Users with their own cluster lose the one-command install that the `existing` provider gave them.
- There are three kinds of artifacts to version and release instead of one binary, and the `NebariPlatform` resource and the credentials it creates are new work in the operator.
- Nebari is three charts and a namespaces file instead of one chart, because of the order they need.
- The charts bundle cert-manager, against its own advice of not embedding it in another chart. A cluster that already runs it has to turn the bundled one off.
- No chart that depends on another one can use Helm hooks, which rules out a common way of creating secrets and running setup jobs.
- The `nebari-argocd` wrapper is templated twice, by Helm and then by the ApplicationSet, which makes it harder to read than a normal chart.
- NIC cannot tell whether a DNS credential works before the cluster exists. It only checks that it is set, and a wrong one shows up in external-dns after the deploy.
- NIC does not wait for external-dns on destroy, so a cluster that is torn down quickly can leave DNS records behind.
- The operator issues one certificate per hostname, which counts against the issuance limits of a public CA on a domain with many apps. The wildcard record does not change this, because a wildcard certificate needs DNS-01 validation and the DNS credential in cert-manager.
- external-dns removes records when it is told the wrong thing, instead of leaving them alone. It deletes every record it owns that it no longer finds in a Service, and nothing warns. A misspelled annotation prefix took the whole platform offline in testing, which a test in NIC has to guard against.
- Every name under the domain resolves to the gateway, so a mistyped hostname gets a 404 from the gateway instead of a DNS error.
- Packs read the platform's values as environment variables, so existing packs that derive them in their charts need changes, and a change of domain needs their pods restarted.

**Open:**

- Who creates Argo CD's OIDC client and its secret. NIC turns SSO on from the issuer URL in `NebariPlatform`, but today it also creates the client secret (`pkg/argocd/oidc_secret.go`), and that code leaves NIC.
- Why `KeycloakBasePath` varies by provider, and whether it belongs on the cluster Secret.
- [ADR-0009](0009-declarative-keycloak-configuration.md) configures the realm with a Job, which the rule about hooks affects. One option is that Keycloak imports the realm at startup and the operator owns the `groups` scope.
- Whether the Argo CD dashboard shows up on the landing page. It makes sense for admins and not for every user, and the landing page cannot tell them apart today.
- Which Argo CD project packs go in. NIC creates one for them today and restricts the default one.
- kind has no RWX class, so packs that need shared storage do not run on the quickstart. Either the quickstart avoids them or the local provider gains one.

**Not in this ADR:**

- Moving Hetzner from `hetzner-k3s` to Terraform.
- Karpenter for workload node pools, which will have its own ADR.
- How sets of packs are grouped and installed together, i.e., spins ([#670](https://github.com/nebari-dev/nebari-infrastructure-core/issues/670)) and the packs a quickstart installs ([#752](https://github.com/nebari-dev/nebari-infrastructure-core/issues/752)). This ADR only decides that NIC does not render or manage them.
- A NIC cluster without Argo CD. If the need shows up, it can be added as NIC stopping after the infrastructure and the user installing the charts.

## Alternatives considered

- Keeping the current model. Every repo stays unique to one cluster, so NIC keeps the git code and push credentials, and software updates keep going through `nic deploy` and Terraform.
- Committing once and then handing off, like `flux bootstrap` or Kubefirst. NIC still needs git code and credentials for the first commit, and the repo still contains manifests rendered for one cluster, so upgrading Nebari means merging upstream changes by hand.
- Making Argo CD optional in NIC, with a mode where NIC installs the add-ons via the Helm SDK. Every behavior gets two versions (e.g., applying add-ons, overrides, destroy, SSO) and the deploy tests double. Nebari without Argo CD is already covered by the charts.
- Packaging the add-ons as ApplicationSets enabled by labels on the cluster Secret, like the Nebari wrapper. NIC already owns the add-ons Application and can write the values on it, so the cluster Secret adds nothing there, and the chart would be templated twice.
- Letting users take the whole add-ons Application over with an annotation. NIC would then have to keep writing its values somewhere else, and users would have to keep the chart matched to their NIC version. Overriding each add-on from `values/addons.yaml` covers the same cases.
- Upgrading Argo CD with Helm on every deploy. It keeps NIC as the only way to change Argo CD, so a fix needs a NIC release and a deploy, and a deploy reverts what the user changed.
- Keeping the DNS code in NIC, or calling the DNS provider only to check the credential or to clean up on destroy. Any of them means an API client per DNS provider in NIC, which is what external-dns already is.
- One record per hostname, which external-dns reads from the routes on the gateway. Each pack gets its own record and nothing else resolves, but a name looked up before its record exists stays unresolvable for the zone's negative cache time.
- Ordering the Nebari charts with sync waves, or keeping hooks in them. Both make the sync wait on health before retrying, which is what blocks it.
- Having NIC write the scaffold files, in a `nic init` command or during `nic deploy`. This assumes `config.yaml` sits in the repo with a specific layout. `nic app` prints one file and the user places it.
- User-owned Terraform, like EKS Blueprints. There is no NIC to maintain, but kind has no Terraform path, there is no single `config.yaml`, and destroy ordering ([#274](https://github.com/nebari-dev/nebari-infrastructure-core/issues/274)) becomes the user's problem.
- Cluster API. Without a management cluster the cluster has to manage itself, and `clusterctl move` is only tested for bootstrap. It is worth revisiting if Nebari ever runs many clusters from one place.

## Links

- [#729](https://github.com/nebari-dev/nebari-infrastructure-core/issues/729)
- [ADR-0001: Git provider for GitOps bootstrap](0001-git-provider-for-gitops-bootstrap.md), superseded by this ADR
- [ADR-0015: Repository provider abstraction](0015-repository-provider-abstraction.md), superseded by this ADR
- [ADR-0014: Helm valueFiles overlay seam](0014-helm-valuefiles-overlay-seam.md), overlays become Helm values in the user's repo
- [ADR-0003: Software pack codegen](0003-software-pack-codegen.md), its design for NIC reading pack metadata is superseded
- [ADR-0023: Pack platform contract](https://github.com/nebari-dev/nebari-infrastructure-core/pull/781)
- [GitOps Bridge](https://github.com/gitops-bridge-dev/gitops-bridge)
- [Cluster API: clusterctl move](https://cluster-api.sigs.k8s.io/clusterctl/commands/move)

[^argocd-sync]: A sync with hooks, waves or `CreateNamespace=true` runs in several steps, and Argo CD does not move on from a step until what it applied is healthy. See [sync phases and waves](https://argo-cd.readthedocs.io/en/stable/user-guide/sync-waves/).
[^gitops-bridge]: This follows [GitOps Bridge](https://github.com/gitops-bridge-dev/gitops-bridge), whose [Terraform module](https://github.com/gitops-bridge-dev/gitops-bridge-argocd-bootstrap-terraform) installs Argo CD and creates the cluster Secret with the enabled add-ons as labels and the infrastructure metadata as annotations, and whose [template repo](https://github.com/gitops-bridge-dev/gitops-bridge-argocd-control-plane-template) has one ApplicationSet per add-on. This design uses the cluster Secret for Nebari only.
[^cluster-generator]: The ApplicationSet [cluster generator](https://argo-cd.readthedocs.io/en/stable/operator-manual/applicationset/Generators-Cluster/) exposes the labels and annotations of the cluster Secret as template parameters, and selects clusters by label.
[^crd-charts]: Istio is installed the same way, with a [`base` chart](https://istio.io/latest/docs/setup/install/helm/) that contains the CRDs and has to be installed before `istiod`. Helm's best practices describe [separate charts](https://helm.sh/docs/chart_best_practices/custom_resource_definitions/) as one of the two methods to handle CRDs.
[^status]: Other platforms report their health in a similar way. KubeVirt is [waited on](https://kubevirt.io/user-guide/cluster_admin/installation/) with `kubectl wait kv kubevirt --for condition=Available`, and Calico's [`TigeraStatus`](https://docs.tigera.io/calico/latest/reference/installation/api) reports `Available`, `Progressing` and `Degraded` for each component.
