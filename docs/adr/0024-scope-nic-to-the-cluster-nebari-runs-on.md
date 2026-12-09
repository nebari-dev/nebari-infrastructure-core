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

NIC is scoped to the cluster Nebari runs on. This means it creates the infrastructure, installs Argo CD and the add-ons, and installs Nebari once. It stops managing the foundational software and the operator. Both are versioned as Helm charts that install on any cluster that meets the cluster requirements, via Helm directly, or using GitOps tools like Flux or Argo CD. The add-ons stay in NIC because they depend on the infrastructure it creates, but they are packaged in a Helm chart that is applied via Argo CD so users can change them and add their own overrides if needed. Furthermore, NIC does not commit and push manifests to a git repo, nor handles DNS directly.

The following table shows the responsibilities that are removed from NIC and the way they will be handled instead:


| Removed from NIC | Handled by | Section |
|---|---|---|
| Rendering manifests, committing and pushing them to a git repo | Charts pulled from a registry. The repo belongs to the user, and NIC only reads it | [The user repo](#the-user-repo) |
| Holding git write credentials and an integration per git host | A read-only token, only for a private repo | [The user repo](#the-user-repo) |
| Creating DNS records | external-dns, an add-on | [Add-ons](#add-ons) |
| Generating the platform's credentials (Keycloak admin, OIDC clients) | The charts and the operator, inside the cluster | [Foundational software](#foundational-software) |
| Building add-on values in Go and reinstalling them on every deploy | A chart that Argo CD applies, with user overrides | [Add-ons](#add-ons) |
| Upgrading Nebari | The user bumps a version, and Argo CD applies it | [Upgrades and patches](#upgrades-and-patches) |
| Installing on clusters it did not create (the `existing` provider) | The Nebari charts, with Helm | [Infrastructure](#infrastructure) |

One `config.yaml` still deploys a working cluster on every supported provider, including kind. Turning one config into working infrastructure on each of the providers is where NIC still adds the most value.

## Design

The design keeps the six layers mentioned in this ADR's context but changes who owns each one. NIC owns the infrastructure, Argo CD and the add-ons, Nebari becomes the foundational software and the operator, and software packs belong to their authors.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../assets/adr-0024-layers-dark.png">
  <source media="(prefers-color-scheme: light)" srcset="../assets/adr-0024-layers-light.png">
  <img alt="The layers, the two contracts between them, and who owns each one" src="../assets/adr-0024-layers-light.png">
</picture>

There are two contracts separate the layers. First, the cluster requirements are things a cluster has to provide for Nebari to be able to run on top of it. A cluster deployed via NIC meets these requirements out of the box but any other cluster deployed outside of NIC can also meet them on its own. Second, the platform pack contract ([ADR-0023](https://github.com/nebari-dev/nebari-infrastructure-core/pull/781)) describes what Nebari offers to software packs.

The workflow of deploying a cluster via NIC to run Nebari on top of it would look like this:

1. **Infrastructure**: NIC reads a `config.yaml` file and creates the cluster and the required cloud resources. It then writes the infra outputs into the cluster (e.g., the domain, the storage classes, the provider keys) so they can be read by the add-ons afterwards.
2. **Delivery**: NIC installs Argo CD and creates two Applications, one for Nebari and one for the add-ons. If `config.yaml` specifies a repo, NIC also points Argo CD at it. Users keep the Nebari version, their overrides, and their own apps there.
3. **Add-ons**: Argo CD pulls the add-ons chart and installs the relevant ones based on the infra outputs. NIC waits until they are healthy. At that point, the cluster has met the requirements (i.e., the first contract).
4. **Foundational software**: Argo CD pulls the Nebari charts and installs them, providing the foundational software. NIC waits until they are healthy.
5. **Operator**: it is installed by the same Nebari charts. It reports the platform's health in one resource, `NebariPlatform`. NIC waits until that resource is Ready, concluding a successful deployment. At that point, Nebari is running and software packs can be added (i.e., the second contract).
6. **Software packs**: users install them, using a tool like Argo CD or with Helm. The operator gives each one routing, TLS, SSO, and everything else offered as part of the second contract.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../assets/adr-0024-architecture-dark.png">
  <source media="(prefers-color-scheme: light)" srcset="../assets/adr-0024-architecture-light.png">
  <img alt="What NIC creates, what Argo CD installs, and where each chart comes from" src="../assets/adr-0024-architecture-light.png">
</picture>

Every chart is published to an OCI registry and lives in one of three places:

| Repo | Contains |
|---|---|
| NIC | the CLI, the add-ons wrapper chart and a small chart with the StorageClasses |
| Nebari charts | the `nebari-base` and `nebari` charts, and the `nebari-argocd` wrapper |
| One per pack | specific software packs |

The add-ons chart is released with NIC, and Nebari has its own independent version. Specific things to Argo CD live in wrapper charts, so the Nebari charts keep working with plain Helm.

The sections below describe each layer in more detail.

### Infrastructure

NIC remains the CLI tool to parse a config.yaml file and deploy a local or cloud Kubernetes cluster and associated resources. It stops building the add-ons' values in Go and overwriting them on every deploy, and it stops rendering, committing and pushing the manifests with the foundational software and the operator. It also stops provisioning DNS records, which will be handled by [external-dns](https://github.com/kubernetes-sigs/external-dns), an add-on.

In the infrastructure step, NIC translates `config.yaml` into backend inputs (tfvars, hetzner-k3s, or kind config), creates the state backend and resolves `tofu` where relevant, and creates or upgrades the cluster. It then writes infra outoputs in a `nebari-infra` ConfigMap and the Secrets it owns (e.g., DNS credentials, org CA). The `nebari-infra` ConfigMap could look something like this, with top-level keys being shared by all providers and nested ones being provider-specific:

```yaml
provider: aws
clusterName: my-nebari
domain: nebari.example.com
rwxStorageClass: nebari-rwx
httpsPort: "443"
gatewayHostAddress: ""
loadBalancerAnnotations: '{"service.beta.kubernetes.io/aws-load-balancer-type": "external"}'
gpu: "true"
gpuTaints: "nvidia.com/gpu=true:NoSchedule"
clusterAutoscaler: "true"
dns.provider: route53
dns.zone: example.com
aws.region: us-west-2
aws.vpcId: vpc-0123
aws.loadBalancerControllerRoleArn: arn:aws:iam::0123:role/lbc
aws.clusterAutoscalerRoleArn: arn:aws:iam::0123:role/ca
aws.externalDnsRoleArn: arn:aws:iam::0123:role/external-dns
```

The shared keys only grow. The `nebari-argocd` wrapper reads them by name and passes them to the charts as values, and it is released with Nebari, not with NIC. So NIC never renames or removes one without a deprecation period, and an older Nebari keeps working on a newer NIC. The provider keys can change freely, because only the add-ons read them and they are released with NIC. A user who takes the add-ons over (see Add-ons) keeps the wrapper matched to their NIC version.

NIC copies the keys to Argo CD's cluster Secret. The ones that enbable features, such as `gpu`, go as labels, and the rest go as annotations.[^gitops-bridge] The ApplicationSets in the wrapper charts select on the labels and template the annotations into chart values. On a cluster NIC did not create, the user writes the same values by hand in `cluster.yaml` (see Foundational software).

Running `nic deploy` again is idempotent and only changes the infra and its outputs when the `config.yaml` file has changed. It can also change the version of Argo CD and the add-ons if a new binary shipping new versions is used, and that's how users are expected to upgrade those components. NIC never changes Nebari, the software packs, or any user overrides.

`nic destroy` runs in this order:

1. Pauses Argo CD, so nothing recreates what it deletes. NIC scales its application controller to zero.
2. Deletes every Gateway and every LoadBalancer Service, and waits for them to go. NIC does not look for them by name, so it needs no knowledge of the foundational software. Today the AWS provider deletes `nebari-gateway` in `envoy-gateway-system` by name.
3. Sweeps what is left through the cloud's API, by cluster tag. This includes load balancers, target groups and security groups. This works whoever created them, and when the cluster is unreachable.
4. Destroys the cluster.

Given that NIC becomes the tool to bootstrap and manage a cluster, and does not install Nebari directly, the `existing` provider becomes obsolete and is removed.

A cluster deployed via NIC meets the cluster requirements. These include a Kubernetes version range, a default StorageClass, optionally an RWX one, LoadBalancer Services or a gateway host address, GPU nodes if needed, and the infra outputs described above.

### Delivery

NIC always installs Argo CD and uses it to deliver everything that goes in the cluster. All charts can still be installed directly via Helm, but having Argo CD means NIC only needs one way of installing things, which is creating Applications. Since Argo CD pulls charts from a registry and an Application is just a resource in the cluster, a GitOps repo is not strictly needed, so it becomes optional.

NIC creates two Applications and that's the only way it interacts with ArgoCD:

| Application | Points at | After the first deploy |
|---|---|---|
| Add-ons | the add-ons wrapper chart, at the version of the `nic` binary | NIC keeps the version matched to the binary, unless the user took it over |
| Nebari | the `nebari-argocd` wrapper chart, at the exact version this NIC release was tested with | NIC creates it if missing and never touches it again. Users bump the version |

Both point at wrapper charts that contain ApplicationSets instead of plain Applications. The reason is that an ApplicationSet can read the infra outputs from Argo CD's cluster Secret and pass them to the charts as values, which a plain Application can't do.[^cluster-generator] This is what allows NIC to create the Nebari Application once and never touch it again. In the case of Nebari, the wrapper (`nebari-argocd`) also pins the versions of `nebari-base` and `nebari` that were tested together, so upgrading Nebari means bumping one number. It also contains one Application that syncs the `apps/` directory of the user repo, if one is configured.

Argo CD itself is installed via the Helm SDK and upgraded on every deploy to the version the binary was tested with, the same as the add-ons. NIC only configures what Argo CD needs to be able to pull charts (i.e., the org CA, the proxy settings, and the repository credentials if the user repo is private). SSO is enabled once Nebari is running, as the identity provider doesn't exist before that. `NebariPlatform` contains the issuer URL in its `spec`, so once it is Ready, NIC reads it and upgrades Argo CD with SSO turned on. This only requires NIC to know about OIDC and not about Keycloak. Who creates the client and its secret is still open (see Consequences).

As mentioned before, NIC does not write to a local nor a remote git repo. Writing to a repo means NIC would need push credentials, an integration per git host, and code to handle conflicts with what users committed. Teams already know how to create a repo and open a PR, and they do it with their own review process.

The user repo is optional. Without one, everything is installed from the registry with default values. With one, `config.yaml` points at it:

```yaml
repository:
  url: https://github.com/my-org/platform
  path: clusters/prod       # optional, the directory for this cluster. Default is the repo root
  revision: main
  token_env: GIT_TOKEN      # only for a private repo
```

NIC only reads from this repo. It tells Argo CD which directory to sync, adds the repo to the add-ons Application as the source of `values/addons.yaml`, and creates a read-only repository Secret if the repo is private.

`path` is the directory for one cluster, so one repo can hold several clusters. Under it, two locations are hardcoded by convention:

```
apps/                 # Applications that Argo CD syncs: nebari.yaml, packs, anything else
values/addons.yaml    # overrides for the add-ons, created by the user when needed
```

`apps/nebari.yaml` is the Nebari Application, and it is where users bump the Nebari version and set their overrides:

```yaml
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: nebari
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
    #     nebari-base: {}
  destination:
    name: in-cluster
```

Overrides go in one section per chart (`nebari-base` and `nebari`), and the wrapper rejects sections it does not know, so a misplaced key results in an error instead of being silently ignored. Cluster values are not part of this file, as the wrapper reads them from the cluster Secret.

To make it easier to get started, a new `nic app` command prints this file so users can commit it to their repo, similar to `flux install --export`:

```
nic app > nebari.yaml
nic app -o ~/platform/clusters/prod/apps/nebari.yaml
nic app --version 1.4.0 > nebari.yaml
```

It needs neither a `config.yaml` nor a cluster. The version is the one the `nic` binary was tested with, unless `--version` is passed. Users with a prepared repo don't need to run it.

The first deploy works with a single command, regardless of whether the file has been pushed, because NIC creates the Application in the cluster with the version the binary was tested with. Without a repo, users change the version in the cluster directly, with `kubectl` or the Argo CD UI. With a repo, the copy in `apps/nebari.yaml` takes over as soon as it is pushed, even if its version differs from the one NIC installed. Until then, the Application that syncs `apps/` shows an error in Argo CD and the cluster runs on defaults.

Updating a chart should not run Terraform, and it should not risk rolling nodes because an AMI changed. Software changes go through the delivery tool, such as ArgoCD, which already knows how to sync, retry and roll back.

The following table shows how each component is upgraded, and how a fix can be applied without waiting for a release:

| What | Normal path | Without waiting for a release |
|---|---|---|
| Argo CD | a new NIC release, then `nic deploy` | the image tag under `argocd.values`, then `nic deploy` |
| Add-ons | a new NIC release, then `nic deploy` | the image tag in `values/addons.yaml`, or taking the Application over |
| Nebari | bump the version in `apps/nebari.yaml` | the image tag of one component, in the same file |

### Add-ons

The add-ons are the components a NIC cluster needs to meet the cluster requirements (e.g., a load balancer controller, an autoscaler, external-dns). They are not part of Nebari, as users with their own cluster already have their own, and they depend on the infrastructure NIC creates. For example, the autoscaler's version has to match the cluster's Kubernetes version, and the load balancer controller needs the VPC and a role created in tofu. This is why they stay in NIC.

They are packaged as one wrapper chart in the NIC repo, released with NIC under the same version. The wrapper contains no add-on code. It is a chart of ApplicationSets, one per add-on, each one pointing at the upstream chart and its version, and enabled by an infra output. This means Argo CD only pulls the charts of the add-ons that are enabled, so a Hetzner cluster never downloads the AWS Load Balancer Controller, and each add-on has its own health and sync status.

The following table shows the add-ons, what enables each one, and how they differ between providers:

| Add-on | Enabled by | Provider differences |
|---|---|---|
| AWS Load Balancer Controller | `provider: aws` | AWS only |
| Cluster Autoscaler | `clusterAutoscaler: "true"` | role and cluster name from provider keys |
| GPU Operator | `gpu: "true"`, set when any node group has GPUs | which components run, for example no driver on the EKS NVIDIA AMI |
| external-dns | `dns.provider`, set when `config.yaml` has a `dns` block | a token Secret for Cloudflare, a workload identity for Route53 or Azure DNS |
| StorageClasses | always | which classes exist and what backs them (see [Storage](#storage)). They have no upstream chart, so they are a small chart in the NIC repo |
| Longhorn | `provider: hetzner` | Hetzner only, where no managed shared filesystem exists |

There is no list of add-ons in `config.yaml`, as the infra already knows whether it has GPUs, an autoscaler or a DNS zone, and NIC writes that as infra outputs. The `dns` block stays in `config.yaml` with the provider, the zone and the env var holding the credential, but NIC no longer creates records. It only uses the block to write the infra output and to create the credential Secret or the workload identity that external-dns needs.

There will always be a setting nobody exposed yet. Today that means a hand patch that the next deploy reverts, so teams hold deploys until NIC ships the option. With the add-ons applied via Argo CD, users can change them in three ways:

- Changing settings in `values/addons.yaml` in their repo. This file is applied last and NIC never touches it.
- Enabling or disabling an add-on in that same file, for example to run their own external-dns, or to enable the GPU Operator when the infra outputs left it off.
- Taking the add-ons over, by defining the add-ons Application in their own repo with the annotation `nebari.dev/takeover: "true"`. NIC then stops updating the Application but keeps writing the infra outputs, and the user is responsible for keeping the wrapper matched to their NIC version.

`values/addons.yaml` has one section per add-on, and each section takes `enabled` plus any value of the upstream chart:

```yaml
cluster-autoscaler:
  extraArgs:
    scale-down-unneeded-time: 5m
gpu-operator:
  enabled: true
```

NIC does not create this file, and the add-ons Application ignores it while it is missing. Changes made by hand with `kubectl` are still reverted, in this case by Argo CD, so they need to go in this file.

Nebari needs two kinds of storage from a cluster. For RWO, it uses the cluster's default StorageClass, so nothing needs to be exposed and packs can leave the class name out. For RWX, NIC names the class `nebari-rwx` on every provider and publishes the name as an infra output (`rwxStorageClass`), which is empty when the cluster has no shared storage.

| Provider | RWO (default class) | RWX (`nebari-rwx`) |
|---|---|---|
| AWS | EBS, created by the StorageClasses chart | EFS today, FSx for OpenZFS later |
| Azure | `managed-csi`, built in | Azure Files NFS, opt-in ([#766](https://github.com/nebari-dev/nebari-infrastructure-core/issues/766)) |
| Hetzner | hcloud volumes | Longhorn |
| kind | `standard`, built in | none today |

Packs that create their own shared volume can take the class as a normal Helm value that defaults to `nebari-rwx`. This works out of the box on a NIC cluster, and on any other cluster the value is set to whatever class exists there.

Longhorn leaves AWS ([#711](https://github.com/nebari-dev/nebari-infrastructure-core/issues/711)) but stays as an add-on on Hetzner, where it is the only way to offer RWX. The CSI drivers stay where they are (i.e., managed add-ons in tofu on AWS, built in on Azure).

### Foundational software

Nebari installs on any cluster that meets its requirements, with or without NIC. Teams that already run Kubernetes should be able to try Nebari with two `helm install` commands.

The foundational software and the operator ship as two Helm charts:

| Chart | What it holds |
|---|---|
| `nebari-base` | The controllers and their CRDs: Envoy Gateway, cert-manager, trust-manager, CloudNativePG and the nebari-operator |
| `nebari` | Everything that uses them: the Gateway, issuers, certificates, the Keycloak database, Keycloak, the OTel collector and the landing page |

They are two charts because the resources in `nebari` need the CRDs and the webhooks from `nebari-base` to be in place first.[^crd-charts] Installing Nebari is then two commands:

```
helm install nebari-base oci://.../nebari-base --wait
helm install nebari oci://.../nebari -f cluster.yaml
```

With Argo CD, they are two Applications in two sync waves, instead of the 15 Applications in 6 waves used today.

`cluster.yaml` contains the infra outputs (e.g., the domain, the storage classes, the ports). On a NIC cluster these values come from the cluster Secret, and on any other cluster the user writes the file by hand. The `nebari` chart validates them with its `values.schema.json` and a pre-install hook, so a cluster that does not meet the requirements fails before anything is installed. That schema is the contract between the infrastructure and Nebari, and it is versioned with the chart, which means Nebari does not depend on NIC.

The platform's credentials are created inside the cluster instead of by NIC, which is what makes a plain Helm install possible:

- OIDC client secrets are created by the operator, which already creates a Keycloak client and its Secret for every NebariApp.
- The Keycloak database credentials are created by CloudNativePG.
- The Keycloak admin password and the realm admin's password are created by a hook Job in the `nebari` chart, only if they don't exist yet.

The platform outputs (i.e., `oidcIssuerUrl`, the OTLP endpoints and `contractVersion`) belong to Nebari. The `nebari` chart derives them from the infra outputs and writes them into the `NebariPlatform` resource, and the operator passes them on to packs.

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

`nic deploy` waits for the cluster, then the add-ons, and then `NebariPlatform`, with a timeout. If the platform is not Ready in time, NIC prints the pending conditions and exits with a different code than a failed deploy, as the infrastructure is fine. The usual case is a certificate waiting on a DNS record the user has to create by hand, in which case NIC prints the record. `nic outputs --wait` resumes the wait.

### Software packs

This ADR does not set a format or a location for packs, and NIC does not render or manage them. A pack is a plain Helm release or Argo CD Application that can live in the user repo, in a repo per team, or be applied directly with `kubectl`.

Packs get the platform's values from the operator at runtime, so nothing has to be injected when they are installed. A NebariApp only names a subdomain and the operator adds the domain. The OIDC issuer URL, the app's public URL and the telemetry endpoints are written by the operator into the pack's namespace, next to the client Secret it already creates there, and pods read them as environment variables.

NIC does not read pack metadata or validate pack values either. ADR-0003 planned for NIC to read a `nebari-integration.yaml` from each pack, but that was never built and is superseded by this ADR.

## Consequences

**Good:**

- NIC no longer needs `pkg/git`, `pkg/providers/repository/`, `pkg/providers/dns/`, `pkg/argocd/templates/`, `--regen-apps`, the `existing` provider, or the Go code that builds add-on values and installs Longhorn.
- Updating software never runs Terraform, and a deploy never reverts a user's change to an add-on.
- Anyone with a cluster that meets the requirements can install Nebari with Helm.
- New Nebari features and settings ship as chart releases, instead of NIC releases and new fields in `config.yaml` ([#757](https://github.com/nebari-dev/nebari-infrastructure-core/issues/757), [#389](https://github.com/nebari-dev/nebari-infrastructure-core/issues/389)).
- NIC has one way to install software on a cluster, which is creating Argo CD Applications.

**Bad:**

- Argo CD is required on a cluster NIC creates, and its version follows NIC releases. Users who want Flux or their own Argo CD on a NIC cluster have no supported path.
- Security fixes for Argo CD or an add-on reach users through a NIC patch release and a redeploy, unless they override the image tag.
- The first deploy installs the Nebari version the `nic` binary was tested with, and `config.yaml` does not record it. A new Nebari release also reaches fresh clusters only after the next NIC release.
- Changing add-on settings needs a user repo. Without one, add-ons run with their defaults.
- Users with their own cluster lose the one-command install that the `existing` provider gave them.
- There are three kinds of artifacts to version and release instead of one binary, and the `NebariPlatform` resource is new work in the operator.
- The wrapper charts are templated twice, by Helm and then by the ApplicationSet, which makes them harder to read than a normal chart.
- Packs read the platform's values as environment variables, so existing packs that derive them in their charts need changes, and a change of domain needs their pods restarted.

**Open:**

- The add-ons wrapper is not prototyped. The two parts to see working are the escaping between Helm and the ApplicationSets, and passing a user's section through to an add-on. If it turns out to be too painful, the fallback is plain Applications with the outputs written in by NIC, which loses the outputs after a takeover.
- Whether Argo CD handles the loop in `apps/nebari.yaml`, as the wrapper creates the Application that syncs `apps/`, and `apps/` contains the Application that installs the wrapper. This is not tested yet.
- Who creates Argo CD's OIDC client and its secret. NIC turns SSO on from the issuer URL in `NebariPlatform`, but today it also creates the client secret (`pkg/argocd/oidc_secret.go`), and that code leaves NIC.
- Why `KeycloakBasePath` varies by provider, and whether it is an infra output.
- kind has no RWX class, so packs that need shared storage do not run on the quickstart. Either the quickstart avoids them or the local provider gains one.

**Not in this ADR:**

- Moving Hetzner from `hetzner-k3s` to Terraform.
- Karpenter for workload node pools, which will have its own ADR.
- How sets of packs are grouped and installed together, i.e., spins ([#670](https://github.com/nebari-dev/nebari-infrastructure-core/issues/670)) and the packs a quickstart installs ([#752](https://github.com/nebari-dev/nebari-infrastructure-core/issues/752)). This ADR only decides that NIC does not render or manage them.
- A NIC cluster without Argo CD. If the need shows up, it can be added as NIC stopping after the infra outputs and the user installing the charts.

## Alternatives considered

- Keeping the current model. Every repo stays unique to one cluster, so NIC keeps the git code and push credentials, and software updates keep going through `nic deploy` and Terraform.
- Committing once and then handing off, like `flux bootstrap` or Kubefirst. NIC still needs git code and credentials for the first commit, and the repo still contains manifests rendered for one cluster, so upgrading Nebari means merging upstream changes by hand.
- Making Argo CD optional in NIC, with a mode where NIC installs the add-ons via the Helm SDK. Every behavior gets two versions (e.g., applying add-ons, overrides, destroy, SSO) and the deploy tests double. Nebari without Argo CD is already covered by the charts.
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

[^gitops-bridge]: This follows [GitOps Bridge](https://github.com/gitops-bridge-dev/gitops-bridge), whose [Terraform module](https://github.com/gitops-bridge-dev/gitops-bridge-argocd-bootstrap-terraform) installs Argo CD and creates the cluster Secret with the enabled add-ons as labels and the infrastructure metadata as annotations, and whose [template repo](https://github.com/gitops-bridge-dev/gitops-bridge-argocd-control-plane-template) has one ApplicationSet per add-on.
[^cluster-generator]: The ApplicationSet [cluster generator](https://argo-cd.readthedocs.io/en/stable/operator-manual/applicationset/Generators-Cluster/) exposes the labels and annotations of the cluster Secret as template parameters, and selects clusters by label.
[^crd-charts]: Istio is installed the same way, with a [`base` chart](https://istio.io/latest/docs/setup/install/helm/) that contains the CRDs and has to be installed before `istiod`. Helm's best practices describe [separate charts](https://helm.sh/docs/chart_best_practices/custom_resource_definitions/) as one of the two methods to handle CRDs.
[^status]: Other platforms report their health in a similar way. KubeVirt is [waited on](https://kubevirt.io/user-guide/cluster_admin/installation/) with `kubectl wait kv kubevirt --for condition=Available`, and Calico's [`TigeraStatus`](https://docs.tigera.io/calico/latest/reference/installation/api) reports `Available`, `Progressing` and `Degraded` for each component.
