# Bumping a pinned image

NIC sets the image tag of its foundational Argo CD apps in its own values, instead of inheriting each chart's default. Images that still come from upstream charts or controllers (Argo CD and its Redis, the landing page chart's redis, kubectl and busybox, and the Envoy proxy and ratelimit images) are not covered here. This page is the procedure for changing one. [Foundational software, §10.9](../design-doc/implementation/10-foundational-software.md#109-versions) says where the versions live.

## Images that follow their chart

cert-manager (five images), Envoy Gateway (control plane), trust-manager, nebari-operator and the landing page (frontend and webapi) run the image version that matches their chart. Bump both in one change:

1. Change `targetRevision` in `pkg/argocd/templates/apps/<app>.yaml`.
2. Change the image `tag` in `pkg/argocd/templates/values/<app>/base.yaml` to match the chart version in `targetRevision` (for these charts the chart version equals the chart's `appVersion`; keep or drop the leading `v` to match the image's own tags).
3. Check the new chart's `values.yaml` for renamed image keys.
4. Run `go test ./pkg/argocd/`. `TestChartAppVersionMatchesImageTag` fails if a tag and its chart disagree, and `TestFoundationalImages_TagPinned` fails if a pin is removed or set to `latest`.
5. Run `make images-list` and check the new version shows with SET BY `NIC`.

The Envoy data-plane proxy image is not set in NIC's values: the Envoy Gateway controller's built-in default applies, so it moves with the chart.

## Images versioned apart from their chart

| Image | Where | Notes |
|---|---|---|
| CloudNativePG operator | `values/cloudnative-pg/base.yaml` `image.tag` | Chart 0.29.0 ships operator 1.30.0. Check the chart's `appVersion` when bumping either. |
| OpenTelemetry Collector | `values/opentelemetry-collector/base.yaml` `image.tag` | Chart 0.143.0 ships collector 0.143.0, but chart version equals `appVersion` only for some releases from 0.136.0 to 0.149.0 (not, for example, 0.143.1 or 0.146.0), and chart 0.185.0 ships collector 0.167.0. Check the chart's `appVersion` when bumping either. |
| Keycloak server | `values/keycloak/base.yaml` `image.tag` | `TestKeycloakTemplate_ImagePin` asserts the exact tag, so update it too. Minor upgrades run schema migrations; back up the database first. |
| Keycloak realm setup | `manifests/keycloak/realm-setup-job.yaml` `image` | |
| Keycloak database | `manifests/keycloak/keycloak-db-cluster.yaml` `imageName` | Changing it restarts the Keycloak database. |
| trust-manager CA package | `values/trust-manager/base.yaml` `defaultPackageImage.tag` | Changes the CA roots copied into every namespace; list the added and removed roots in the PR. |

## Chart versions set in Go

Some charts are installed from Go rather than from `apps/*.yaml`: Argo CD (`pkg/argocd/config.go`), the AWS Load Balancer Controller and cluster autoscaler (`pkg/providers/cluster/aws/config.go`), the GPU operator (`pkg/providers/cluster/aws/gpu_operator.go`) and Longhorn (`pkg/storage/longhorn/config.go`). Each constant has a `// renovate:` comment naming its chart and repository; keep it directly above the constant when editing, so update tooling can find the version.
