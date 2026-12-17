# Bumping a pinned image

NIC sets the image of its foundational Argo CD apps in its own values, by tag and digest, instead of inheriting each chart's default. The digest decides which image is pulled; the tag records the version for people and for `make images-plan`, which checks that the tag still resolves to the digest. Images that still come from upstream charts or controllers (Argo CD and its Redis, and the landing page chart's redis, kubectl and busybox:1.36) are not covered here. The OpenTelemetry Collector's `ensure-overrides` init container also runs busybox, but NIC sets that image in its own values; it is in the table of images versioned apart from their chart. This page is the procedure for changing one. [Foundational software, §10.9](../design-doc/implementation/10-foundational-software.md#109-versions) says where the versions live.

## Images that follow their chart

cert-manager (five images), Envoy Gateway (control plane), trust-manager, nebari-operator and the landing page (frontend and webapi) run the image version that matches their chart. Bump both in one change:

1. Change `targetRevision` in `pkg/argocd/templates/apps/<app>.yaml`.
2. Change the image `tag` in `pkg/argocd/templates/values/<app>/base.yaml` to match the chart version in `targetRevision` (for these charts the chart version equals the chart's `appVersion`; keep or drop the leading `v` to match the image's own tags), and remove the old digest: where the image has a `digest:` field (cert-manager, trust-manager), delete that field; where the `tag` or the full image reference carries `@sha256:…` (Envoy Gateway, nebari-operator, the landing page), drop that part.
3. Check the new chart's `values.yaml` for renamed image keys.
4. Run `make images-plan` (needs network). For each image now set by tag alone it prints the values file, the YAML path and the lines to write, with the digest the new tag resolves to; apply them. Run it again: the bumped images should be listed under IMAGE UNCHANGED. It exits 1 if a pin's tag and digest disagree, a tag can't be looked up, an edit can't be placed, or a NIC-set image is pinned by digest with no tag recorded (DIGEST WITHOUT TAG).
5. Run `go test ./pkg/argocd/`. `TestChartAppVersionMatchesImageTag` fails if a tag and its chart disagree, `TestFoundationalImages_TagPinned` fails if a pin is removed or set to `latest`, and `TestFoundationalImages_DigestPinned` fails if a digest is missing or not a sha256 digest. These tests are offline: they check the digest's form, not that it matches the tag; step 4 checks that.
6. Run `make images-list` and check the new version shows with SET BY `NIC`.

Envoy's rate limit and data-plane proxy images are set in the same Envoy Gateway values file but are versioned apart from the chart; see the next section.

## Images versioned apart from their chart

| Image | Where | Notes |
|---|---|---|
| CloudNativePG operator | `values/cloudnative-pg/base.yaml` `image.tag` (`tag@sha256:…`) | Chart 0.29.0 ships operator 1.30.0. Check the chart's `appVersion` when bumping either. |
| OpenTelemetry Collector | `values/opentelemetry-collector/base.yaml` `image.tag`, `image.digest` | Chart 0.143.0 ships collector 0.143.0, but chart version equals `appVersion` only for some releases from 0.136.0 to 0.149.0 (not, for example, 0.143.1 or 0.146.0), and chart 0.185.0 ships collector 0.167.0. Check the chart's `appVersion` when bumping either. |
| Keycloak server | `values/keycloak/base.yaml` `image.tag`, `image.digest` | `TestKeycloakTemplate_ImagePin` asserts the exact tag, so update it too. Minor upgrades run schema migrations; back up the database first. |
| Keycloak realm setup | `manifests/keycloak/realm-setup-job.yaml` `image` (`repo:tag@sha256:…`) | |
| Keycloak database | `manifests/keycloak/keycloak-db-cluster.yaml` `imageName` (`repo:tag@sha256:…`) | Changing it restarts the Keycloak database. |
| Envoy rate limit | `values/envoy-gateway/base.yaml` `global.images.ratelimit.image` (`repo:tag@sha256:…`) | Set it to the Envoy Gateway release's `DefaultRateLimitImage` (`api/v1alpha1/shared_types.go`, tag and digest) whenever Envoy Gateway is bumped. The rate limit service runs only if Envoy Gateway rate limiting is configured. |
| Envoy data-plane proxy | `values/envoy-gateway/base.yaml` `global.images.envoyProxy.image` (`repo:tag@sha256:…`) | Set it to the release's `DefaultEnvoyProxyImage` whenever Envoy Gateway is bumped. Changing it restarts the gateway's proxy pods. It applies because `manifests/networking/envoyproxy.yaml` sets `mergeType: StrategicMerge`; `TestEnvoyProxy_MergesOverDefault` fails without it. |
| trust-manager CA package | `values/trust-manager/base.yaml` `defaultPackageImage.tag`, `defaultPackageImage.digest` | Changes the CA roots copied into every namespace; list the added and removed roots in the PR. |
| Collector `ensure-overrides` init container | `values/opentelemetry-collector/base.yaml` `initContainers[0].image` (`busybox:tag@sha256:…`) | busybox, set by NIC, not tied to the collector chart. To bump it, change the tag and keep the old digest, then run `make images-plan`: it lists the pin under TAG AND DIGEST DISAGREE with the edit that writes the new tag's digest. With the digest removed instead, `plan` lists it under NOT PLANNED and prints no edit. `TestCollectorInitContainer_DigestPinned` fails while the digest is missing. |

Each of these images is also pinned by digest. To bump one (other than the collector's init container, above), change its tag (in the `tag` field or the manifest reference) and remove the old digest as in step 2 above, then run `make images-plan` and apply what it prints, as in step 4. For the two manifests it prints the reference to replace and the reference to write. `TestFoundationalImages_DigestPinned` and `TestKeycloakManifests_ImagePin` fail while a digest is missing.

## Chart versions set in Go

Some charts are installed from Go rather than from `apps/*.yaml`: Argo CD (`pkg/argocd/config.go`), the AWS Load Balancer Controller and cluster autoscaler (`pkg/providers/cluster/aws/config.go`), the GPU operator (`pkg/providers/cluster/aws/gpu_operator.go`) and Longhorn (`pkg/storage/longhorn/config.go`). Each constant has a `// renovate:` comment naming its chart and repository; keep it directly above the constant when editing, so update tooling can find the version.
