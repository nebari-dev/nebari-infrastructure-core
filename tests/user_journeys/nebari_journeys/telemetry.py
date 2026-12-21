"""Actions on NIC's OpenTelemetry collector.

The collector runs as a DaemonSet in the monitoring namespace. Its kubelet
scrape route (direct to the node IP, or through the API server's node
proxy) depends on the cluster provider, so the route is read from the live
collector config rather than assumed. See the collector ClusterRole entry
in docs/architecture/contracts.md.

The probe pods made here run in monitoring, not in a scratch namespace,
because a probe must run as the collector's ServiceAccount and under the
same namespace policies the collector does. They carry the journey label,
and `probe_pod` deletes them even when the journey fails. No action here
asserts; assertions belong in the test files.
"""

import contextlib
import uuid
import warnings
from collections.abc import Iterator
from dataclasses import dataclass

import yaml
from kubernetes.client.rest import ApiException

from nebari_journeys import constants
from nebari_journeys.k8s import JOURNEY_LABELS, ScratchNamespace

# Set by NIC's collector Application (pkg/argocd/templates/apps/
# opentelemetry-collector.yaml: destination namespace monitoring, release
# opentelemetry-collector, daemonset mode); the chart derives the DaemonSet
# name. They are template values rather than Go constants, so they are not
# mirrored in constants.py. docs/architecture/contracts.md records the name
# as a contract.
COLLECTOR_NAMESPACE = "monitoring"
COLLECTOR_DAEMONSET = "opentelemetry-collector-agent"

# The two scrape jobs whose route this checks. Their names are a contract
# (docs/architecture/contracts.md) that dashboards depend on.
KUBELET_JOBS = ("kubernetes-cadvisor", "kubernetes-kubelet")

ROUTE_DIRECT = "direct"
ROUTE_PROXY = "proxy"

# Every proxy-route path goes through /api/v1/nodes/<node>/proxy/metrics;
# the direct route never does.
PROXY_PATH_MARKER = "/proxy/metrics"

# The collector's own telemetry port. It binds the pod IP, so it is read
# from inside the cluster rather than through a port-forward.
TELEMETRY_PORT = 8888

FILELOG_ACCEPTED_METRIC = "otelcol_receiver_accepted_log_records_total"

# What the prometheus receiver logs when a scrape fails. The line carries
# the target's labels, job included.
SCRAPE_FAILURE_TEXT = "Failed to scrape"

# How far back the scrape-failure check reads the collector's log. Enough
# for several scrapes at the receiver's default one-minute interval; short
# enough that one transient failure on a long-lived cluster does not fail a
# healthy run.
SCRAPE_LOG_WINDOW_SECONDS = 300
PERMISSION_DENIED_TEXT = "permission denied"

# Mounted into every pod that runs as a ServiceAccount.
SERVICE_ACCOUNT_DIR = "/var/run/secrets/kubernetes.io/serviceaccount"

CADVISOR_METRIC = "container_cpu_usage_seconds_total"

# Probe pods carry the journey label and this name prefix, so a leftover
# from a crashed run can be told apart from the collector's own pods.
PROBE_POD_PREFIX = "nebari-journey-probe-"

# The longest a probe pod may live. A run killed before its cleanup leaves
# the pod behind, holding a token for the collector's ServiceAccount; the
# deadline makes the kubelet stop it (and its token) on its own.
PROBE_DEADLINE_SECONDS = 600

# The uid the pinned curl image runs as (curl_user).
PROBE_UID = 100


def kubelet_route(config_text: str) -> str:
    """ROUTE_PROXY or ROUTE_DIRECT, read from the collector's config text.

    Raises ValueError when the config has no kubelet scrape job: then there
    is no route to check, and calling it direct would pass journeys that
    tested nothing.
    """
    if not any(job in config_text for job in KUBELET_JOBS):
        raise ValueError(
            f"collector config has neither scrape job {' nor '.join(KUBELET_JOBS)}"
        )
    return ROUTE_PROXY if PROXY_PATH_MARKER in config_text else ROUTE_DIRECT


def cadvisor_url(route: str) -> str:
    """The cAdvisor URL the collector scrapes on `route`, for a probe pod's shell.

    It uses the probe pod's K8S_NODE_IP and K8S_NODE_NAME (see
    probe_pod_manifest), so it names the node the probe runs on, the way
    each collector pod scrapes only its own node.
    """
    if route == ROUTE_DIRECT:
        return "https://${K8S_NODE_IP}:10250/metrics/cadvisor"
    if route == ROUTE_PROXY:
        return (
            "https://kubernetes.default.svc:443"
            "/api/v1/nodes/${K8S_NODE_NAME}/proxy/metrics/cadvisor"
        )
    raise ValueError(f"unknown kubelet route {route!r}")


def filelog_accepted(metrics_text: str) -> float | None:
    """Log records the filelog receiver has accepted, from Prometheus text.

    Sums every series of FILELOG_ACCEPTED_METRIC labelled receiver="filelog".
    None when there is no such series, which is not the same as 0: it means
    the receiver is not running at all.
    """
    total = None
    for line in metrics_text.splitlines():
        if not line.startswith(FILELOG_ACCEPTED_METRIC + "{"):
            continue
        if 'receiver="filelog"' not in line:
            continue
        total = (total or 0.0) + float(line.rsplit(maxsplit=1)[-1])
    return total


def _yaml_mapping(text: str) -> dict:
    """`text` parsed as YAML, or {} when it is not a mapping."""
    try:
        parsed = yaml.safe_load(text)
    except yaml.YAMLError:
        return {}
    return parsed if isinstance(parsed, dict) else {}


def filelog_skip_reason(main_config: str, extra_configs: dict[str, str]) -> str | None:
    """Why the collector is not meant to read container logs, or None if it is.

    Two configurations leave the filelog receiver out on purpose: an
    overlay that turns the logsCollection preset off, so the chart config
    defines no `receivers.filelog`; and an extra config the DaemonSet
    mounts (a software pack's overrides, merged after the chart config)
    that sets `service.pipelines.logs.receivers` without `filelog`, as a
    pack that still ships its own log shipper does. An extra config with
    no logs pipeline leaves the chart's pipeline in place. `extra_configs`
    maps "<ConfigMap>/<key>" to its text.
    """
    receivers = _yaml_mapping(main_config).get("receivers") or {}
    if "filelog" not in receivers:
        return (
            "the collector config defines no filelog receiver (logsCollection "
            "preset off), so it is not meant to read container logs"
        )
    for source, text in sorted(extra_configs.items()):
        service = _yaml_mapping(text).get("service") or {}
        pipelines = service.get("pipelines") if isinstance(service, dict) else None
        logs = pipelines.get("logs") if isinstance(pipelines, dict) else None
        if not isinstance(logs, dict) or "receivers" not in logs:
            continue
        if "filelog" not in (logs.get("receivers") or []):
            return (
                f"{source} sets service.pipelines.logs.receivers to "
                f"{logs.get('receivers')!r} without filelog, so the collector "
                f"is not meant to read container logs"
            )
    return None


def scrape_failures(log_text: str) -> list[str]:
    """The log lines reporting a failed scrape of a kubelet job."""
    return [
        line
        for line in log_text.splitlines()
        if SCRAPE_FAILURE_TEXT in line and any(job in line for job in KUBELET_JOBS)
    ]


def permission_denied(log_text: str) -> list[str]:
    """The log lines reporting a permission error, case ignored."""
    return [
        line for line in log_text.splitlines() if PERMISSION_DENIED_TEXT in line.lower()
    ]


def service_account_review(
    service_account: str,
    namespace: str,
    verb: str,
    resource: str,
    subresource: str = "",
    resource_namespace: str | None = None,
) -> dict:
    """A SubjectAccessReview asking whether a ServiceAccount may do something.

    The groups are the ones the API server gives every ServiceAccount token,
    so a binding to any of them counts, as it would for the real pod.
    `resource_namespace=None` asks about cluster scope.
    """
    attributes = {"verb": verb, "resource": resource}
    if subresource:
        attributes["subresource"] = subresource
    if resource_namespace is not None:
        attributes["namespace"] = resource_namespace
    return {
        "apiVersion": "authorization.k8s.io/v1",
        "kind": "SubjectAccessReview",
        "spec": {
            "user": f"system:serviceaccount:{namespace}:{service_account}",
            "groups": [
                "system:serviceaccounts",
                f"system:serviceaccounts:{namespace}",
                "system:authenticated",
            ],
            "resourceAttributes": attributes,
        },
    }


def probe_pod_manifest(
    name: str, service_account: str | None = None, node_name: str | None = None
) -> dict:
    """An idle curl pod that prints a line every two seconds.

    The lines are container log lines for the filelog receiver to read on
    the probe's node. K8S_NODE_IP and K8S_NODE_NAME are set the way the
    collector sets them. With a ServiceAccount its token and CA are mounted
    at SERVICE_ACCOUNT_DIR; without one no token is mounted. `node_name`
    pins the pod to a node. The security context asks for nothing, so a
    restricted Pod Security level admits it. The pod stops after
    PROBE_DEADLINE_SECONDS even if nothing deletes it.
    """
    container = {
        "name": "probe",
        "image": constants.TLS_CLIENT_IMAGE,
        "command": [
            "sh",
            "-c",
            'while true; do echo "nebari journey probe $(date +%s)"; sleep 2; done',
        ],
        "env": [
            {
                "name": "K8S_NODE_IP",
                "valueFrom": {"fieldRef": {"fieldPath": "status.hostIP"}},
            },
            {
                "name": "K8S_NODE_NAME",
                "valueFrom": {"fieldRef": {"fieldPath": "spec.nodeName"}},
            },
        ],
        "securityContext": {
            "allowPrivilegeEscalation": False,
            "runAsNonRoot": True,
            "runAsUser": PROBE_UID,
            "capabilities": {"drop": ["ALL"]},
            "seccompProfile": {"type": "RuntimeDefault"},
        },
    }
    spec: dict = {
        "restartPolicy": "Never",
        "terminationGracePeriodSeconds": 0,
        "activeDeadlineSeconds": PROBE_DEADLINE_SECONDS,
        "containers": [container],
        "automountServiceAccountToken": service_account is not None,
    }
    if service_account is not None:
        spec["serviceAccountName"] = service_account
    if node_name is not None:
        spec["nodeName"] = node_name
    return {
        "metadata": {"name": name, "labels": dict(JOURNEY_LABELS)},
        "spec": spec,
    }


class CollectorNamespace(ScratchNamespace):
    """The collector's namespace, for the pod actions ScratchNamespace offers.

    It is NOT scratch: the namespace-level actions are refused, so no
    journey can delete or rewrite monitoring through it.
    """

    def __init__(self, cluster):
        super().__init__(cluster, COLLECTOR_NAMESPACE)

    def create(self) -> None:
        raise RuntimeError(f"{self.name} is not a scratch namespace")

    def delete(self) -> list[str]:
        raise RuntimeError(f"{self.name} is not a scratch namespace")

    def reclaim_volumes_on_delete(self) -> list[str]:
        raise RuntimeError(f"{self.name} is not a scratch namespace")


def _is_ready(pod) -> bool:
    conditions = pod.status.conditions or []
    return any(c.type == "Ready" and c.status == "True" for c in conditions)


@dataclass
class Collector:
    """The live collector: its DaemonSet, and the config and pods behind it."""

    cluster: object
    daemonset: object

    @classmethod
    def read(cls, cluster) -> "Collector":
        daemonset = cluster.apps.read_namespaced_daemon_set(
            name=COLLECTOR_DAEMONSET, namespace=COLLECTOR_NAMESPACE
        )
        return cls(cluster=cluster, daemonset=daemonset)

    @property
    def service_account(self) -> str:
        return self.daemonset.spec.template.spec.service_account_name or "default"

    @property
    def container(self) -> str:
        return self.daemonset.spec.template.spec.containers[0].name

    def config_text(self) -> str:
        """The collector config the chart rendered, from its ConfigMap.

        The ConfigMap is found through the DaemonSet's volumes, as the one
        that names a kubelet scrape job, rather than by a chart-derived
        name. Optional overrides ConfigMaps that do not exist are skipped.
        """
        main = self._main_config_map()
        if main is not None:
            return "\n".join(main[1].values())
        raise LookupError(
            f"no ConfigMap mounted by {COLLECTOR_NAMESPACE}/{COLLECTOR_DAEMONSET} "
            f"names a kubelet scrape job ({', '.join(KUBELET_JOBS)})"
        )

    def _mounted_config_maps(self) -> list[tuple[str, dict]]:
        """(name, data) of every ConfigMap the DaemonSet mounts that exists."""
        found = []
        for volume in self.daemonset.spec.template.spec.volumes or []:
            if volume.config_map is None:
                continue
            try:
                config_map = self.cluster.core.read_namespaced_config_map(
                    name=volume.config_map.name, namespace=COLLECTOR_NAMESPACE
                )
            except ApiException as exc:
                if exc.status == 404:
                    continue
                raise
            found.append((volume.config_map.name, dict(config_map.data or {})))
        return found

    def _main_config_map(self) -> tuple[str, dict] | None:
        for name, data in self._mounted_config_maps():
            text = "\n".join(data.values())
            if any(job in text for job in KUBELET_JOBS):
                return name, data
        return None

    def extra_configs(self) -> dict[str, str]:
        """Every other mounted ConfigMap's keys, as "<ConfigMap>/<key>" -> text.

        These are found the same way as the main config, through the
        DaemonSet's volumes, so a software pack's overrides ConfigMap is
        included whatever it is called.
        """
        main = self._main_config_map()
        main_name = main[0] if main is not None else None
        return {
            f"{name}/{key}": text
            for name, data in self._mounted_config_maps()
            if name != main_name
            for key, text in data.items()
        }

    def ready_pods(self) -> list:
        """Collector pods that are Ready and have an IP.

        Ready, not merely Running: a crash-looping pod keeps phase Running
        between restarts, and its telemetry port refuses connections.
        """
        labels = self.daemonset.spec.selector.match_labels or {}
        selector = ",".join(f"{k}={v}" for k, v in sorted(labels.items()))
        pods = self.cluster.core.list_namespaced_pod(
            namespace=COLLECTOR_NAMESPACE, label_selector=selector
        ).items
        return [p for p in pods if _is_ready(p) and p.status.pod_ip]

    def logs(self, pod: str, since_seconds: int | None = None) -> str:
        """What the collector container in `pod` has logged.

        Since it started, or over the last `since_seconds` when given.
        The raw body is decoded here: the client's own decoding returns a
        log as str(bytes), one line with escaped newlines.
        """
        window = {} if since_seconds is None else {"since_seconds": since_seconds}
        response = self.cluster.core.read_namespaced_pod_log(
            name=pod,
            namespace=COLLECTOR_NAMESPACE,
            container=self.container,
            _preload_content=False,
            **window,
        )
        return response.data.decode("utf-8", errors="replace")

    def may(
        self,
        verb: str,
        resource: str,
        subresource: str = "",
        resource_namespace: str | None = None,
    ) -> bool:
        """Whether the collector's ServiceAccount is allowed `verb` on `resource`.

        Raises when the review carries an evaluation error. An authorizer
        that failed answers "not allowed" too, and that must never pass a
        journey that expects a denial.
        """
        review = self.cluster.authorization.create_subject_access_review(
            body=service_account_review(
                self.service_account,
                COLLECTOR_NAMESPACE,
                verb,
                resource,
                subresource,
                resource_namespace,
            )
        )
        if review.status.evaluation_error:
            raise RuntimeError(
                f"SubjectAccessReview for {verb} {resource}"
                f"{'/' + subresource if subresource else ''} as "
                f"{COLLECTOR_NAMESPACE}/{self.service_account} could not be "
                f"evaluated: {review.status.evaluation_error}"
            )
        return bool(review.status.allowed)


@contextlib.contextmanager
def probe_pod(
    cluster, service_account: str | None = None, node_name: str | None = None
) -> Iterator[tuple[CollectorNamespace, str]]:
    """Run a probe pod in the collector's namespace; delete it on exit.

    Yields the namespace (for exec and pod actions) and the pod's name. The
    pod is deleted even when the body raises, and even when it never
    became ready.
    """
    ns = CollectorNamespace(cluster)
    name = f"{PROBE_POD_PREFIX}{uuid.uuid4().hex[:8]}"
    cluster.core.create_namespaced_pod(
        namespace=ns.name,
        body=probe_pod_manifest(name, service_account, node_name),
    )
    try:
        ns.wait_pod_ready(name)
        yield ns, name
    finally:
        # A failed delete is reported, not raised: it must not replace the
        # journey's own result.
        try:
            ns.delete_pod(name)
        except ApiException as exc:
            if exc.status != 404:
                warnings.warn(
                    f"could not delete probe pod {ns.name}/{name}: "
                    f"{exc.status} {exc.reason}",
                    UserWarning,
                    stacklevel=2,
                )
        except TimeoutError as exc:
            warnings.warn(
                f"probe pod {ns.name}/{name} was not gone in time: {exc}",
                UserWarning,
                stacklevel=2,
            )
