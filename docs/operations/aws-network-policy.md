# NetworkPolicy enforcement on AWS

NIC now turns on NetworkPolicy enforcement in the VPC CNI on every EKS cluster it builds. Before this release, NIC never set `enableNetworkPolicy` on the addon, so a NetworkPolicy on an EKS cluster was accepted by the API server and enforced by nothing.

New clusters get enforcement from the start. On an existing cluster, the first `nic deploy` after upgrading turns it on, and every NetworkPolicy already on the cluster starts doing what it says. A policy that was written wrong, or that no one has looked at since it was added, can start blocking traffic a workload depends on.

A pod no NetworkPolicy selects stays open. Only pods that a policy selects are affected.

Until `network_policy.enabled` is set in the config, `nic deploy` prints a warning pointing here. Set it to `true` or `false` to silence it.

## Before you upgrade

List the NetworkPolicies on the cluster:

```bash
kubectl get networkpolicy -A
```

Every one of these starts being enforced. For each, check that it allows the traffic its pods need, DNS included. A policy with `policyTypes: [Egress]` and no rule for port 53 to kube-dns cuts the pod off from DNS.

If the cluster runs the data-science pack, its JupyterHub chart (z2jh 4.4.0) ships policies for the hub, the proxy and the user servers. The user-server policy blocks egress to private IP ranges (`singleuser.networkPolicy.egressAllowRules.privateIPs: false`). Those rules were inert on AWS until now, so after the upgrade notebooks can no longer reach in-VPC addresses directly, such as an RDS database or an internal service. To allow it, set `privateIPs: true` under `jupyterhub.singleuser.networkPolicy.egressAllowRules` in the pack's values, or add a narrower egress rule under `jupyterhub.singleuser.networkPolicy.egress`.

NIC now sends the vpc-cni addon its full configuration on every deploy, and EKS replaces the addon configuration rather than merging into it. Anything set on the addon by hand (in the console, with `aws eks update-addon`, or by editing the `aws-node` DaemonSet) is reverted on every deploy, including with `enabled: false`. NIC has no way yet to pass other vpc-cni settings through, such as prefix delegation or `WARM_IP_TARGET`. Check what is set now with:

```bash
aws eks describe-addon --cluster-name <cluster> --addon-name vpc-cni --query addon.configurationValues
```

That includes strict mode. If someone turned it on by hand (`NETWORK_POLICY_ENFORCING_MODE=strict` on the addon), the first deploy after the upgrade puts the cluster back in standard mode. In standard mode a pod no policy selects accepts all traffic, so those pods lose the default-deny they had, and `enabled: false` does not avoid it. Before upgrading such a cluster, give every pod that relied on strict mode a policy of its own. Strict mode through NIC is tracked in [#800](https://github.com/nebari-dev/nebari-infrastructure-core/issues/800).

## Configuration

```yaml
cluster:
  aws:
    network_policy:
      enabled: true      # default: true
      event_logs: false  # default: false
```

To upgrade without turning enforcement on, set `enabled: false` before the first deploy. Policies stay inert, as before. If enforcement is already on, see [Turning it off again](#turning-it-off-again) instead.

`event_logs: true` makes the network policy agent log allow and deny decisions on each node, which helps when working out why traffic is blocked. The decisions are written to `/var/log/aws-routed-eni/network-policy-agent.log` on the node, not to CloudWatch. AWS says the logs need about [1 extra vCPU](https://docs.aws.amazon.com/eks/latest/userguide/network-policies-troubleshooting.html#network-policies-troubleshooting-flowlogs) for the agent container on each node, so leave it off outside debugging.

Strict mode, where a pod no policy selects gets no traffic at all, is not available yet. It needs a NetworkPolicy for each of NIC's own namespaces first. See [#800](https://github.com/nebari-dev/nebari-infrastructure-core/issues/800).

## Turning it off again

Do not just set `enabled: false` on a cluster where enforcement is on. AWS requires that [every NetworkPolicy is deleted before enforcement is disabled](https://docs.aws.amazon.com/eks/latest/userguide/network-policy-disable.html), and the agent maintainers say disabling it with policies still attached [leaves those pods in a bad state](https://github.com/aws/aws-network-policy-agent/issues/135#issuecomment-1804070054).

1. Make sure nothing puts the policies back. ArgoCD apps that NIC deploys self-heal, so a policy that comes from a chart (the data-science pack's JupyterHub policies, for example) is recreated after you delete it. Turn it off in that chart's values (for z2jh, `hub.networkPolicy.enabled`, `proxy.chp.networkPolicy.enabled` and `singleuser.networkPolicy.enabled`; the data-science pack also renders a few policies of its own) and let ArgoCD sync, or pause auto-sync on that app.
2. Delete every remaining NetworkPolicy:

   ```bash
   kubectl get networkpolicy -A
   kubectl delete networkpolicy -n <namespace> <name>
   ```

3. Confirm `kubectl get networkpolicy -A` returns nothing.
4. Set `network_policy.enabled: false` and run `nic deploy`.

## How VPC CNI enforcement differs

A policy that behaves as expected on Hetzner (k3s) or a local cluster can behave differently here:

- Traffic from the pod's own node is always allowed, whatever the policy says ([AWS best practices](https://docs.aws.amazon.com/eks/latest/best-practices/network-security.html#iam-network-policy)).
- For an egress `to.podSelector` rule to allow traffic to a Service's ClusterIP, the Service's `spec.selector` must contain every label in that `podSelector`. Otherwise the rule does not match the ClusterIP, even when the Service's pods match the selector ([AWS considerations](https://docs.aws.amazon.com/eks/latest/userguide/cni-network-policy.html#cni-network-policy-considerations)).
- Host-network pods are never selected by a policy ([agent source](https://github.com/aws/aws-network-policy-agent/blob/v1.5.0/controllers/policyendpoints_controller.go#L860-L863)).

## What to expect during the deploy

The addon update changes the `aws-node` DaemonSet, so its pods restart. The upstream chart rolls them with `maxUnavailable: 10%`, rounded up, so a cluster with more than 10 nodes restarts several at once (three at a time on 30 nodes). AWS does not document the value the managed addon uses; check it on your cluster with:

```bash
kubectl get daemonset aws-node -n kube-system -o jsonpath='{.spec.updateStrategy}'
```

In the strict-mode trial in [#675](https://github.com/nebari-dev/nebari-infrastructure-core/issues/675), when a policy first selected a running pod, replies on connections opened before the policy attached were dropped for about 25 seconds, until clients reconnected. Expect the same for pods your existing policies select when enforcement first turns on. Pods no policy selects are not affected.
