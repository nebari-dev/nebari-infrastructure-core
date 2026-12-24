"""Telemetry journeys.

NIC's OpenTelemetry collector runs on every node, reads every container's
log files and scrapes each node's kubelet for cAdvisor and kubelet
metrics. It does that with as little access as it can: it never reads
Secrets, and on providers whose kubelets can be scraped directly at the
node IP (aws, azure, hetzner) it does not hold `nodes/proxy`, which also
allows running commands in any container. Elsewhere it scrapes through the
API server's node proxy and keeps `nodes/proxy`.

These journeys read the route from the live collector config, so they hold
whichever route the cluster runs. They use the Kubernetes API and probe
pods in the collector's namespace only; they need no gateway access.
"""

import pytest

from nebari_journeys import certs
from nebari_journeys.telemetry import (
    CADVISOR_METRIC,
    COLLECTOR_DAEMONSET,
    COLLECTOR_NAMESPACE,
    FILELOG_ACCEPTED_METRIC,
    ROUTE_DIRECT,
    SCRAPE_LOG_WINDOW_SECONDS,
    SERVICE_ACCOUNT_DIR,
    TELEMETRY_PORT,
    Collector,
    cadvisor_url,
    filelog_accepted,
    filelog_skip_reason,
    kubelet_route,
    permission_denied,
    probe_pod,
    scrape_failures,
)
from nebari_journeys.waits import poll_until_settled

# How long the filelog receiver gets to accept its first record. The probe
# pod prints a line every two seconds on the collector's node, so a reader
# that works counts one well inside this.
LOG_COLLECTION_TIMEOUT = 120.0
LOG_COLLECTION_INTERVAL = 5.0

CADVISOR_FILE = "/tmp/cadvisor"


@pytest.fixture(scope="module")
def collector(cluster) -> Collector:
    return Collector.read(cluster)


@pytest.fixture(scope="module")
def route(collector) -> str:
    return kubelet_route(collector.config_text())


@pytest.mark.parametrize("verb", ["get", "list", "watch"])
@pytest.mark.parametrize(
    "resource_namespace", [None, COLLECTOR_NAMESPACE], ids=["cluster", "monitoring"]
)
def test_collector_cannot_read_secrets(collector, verb, resource_namespace):
    """The collector reads pods, namespaces and nodes. It has no reason to
    read Secrets, and a collector that could would hand every credential on
    the cluster to anyone who gets into it.

    The API server is asked directly, with a SubjectAccessReview for the
    collector DaemonSet's own ServiceAccount, rather than by reading the
    ClusterRole: a binding from anywhere (another chart, a group the
    ServiceAccount belongs to) counts. Cluster scope and the collector's
    own namespace are both asked, because a RoleBinding in monitoring
    shows up only in the second. `watch` is asked as well as `get` and
    `list`, because a watch streams Secret contents too.
    """
    assert not collector.may(verb, "secrets", resource_namespace=resource_namespace), (
        f"{COLLECTOR_NAMESPACE}/{collector.service_account} may {verb} secrets "
        f"({'cluster-wide' if resource_namespace is None else 'in ' + resource_namespace})"
    )


def test_collector_node_proxy_access_matches_route(collector, route):
    """`nodes/proxy` with `get` reaches the whole kubelet API, exec into any
    container on the node included; RBAC cannot narrow it by path. A
    collector that scrapes kubelets directly needs only `nodes/metrics`
    and must not hold `nodes/proxy`. A collector that scrapes through the
    API server's node proxy cannot work without it.

    The route comes from the live collector config: proxy-route jobs scrape
    paths under /api/v1/nodes/<node>/proxy/metrics. So this proves the
    access matches what the collector actually does, whichever provider
    built the cluster.
    """
    allowed = collector.may("get", "nodes", subresource="proxy")
    if route == ROUTE_DIRECT:
        assert not allowed, (
            f"the collector scrapes kubelets directly but "
            f"{COLLECTOR_NAMESPACE}/{collector.service_account} may still get "
            f"nodes/proxy"
        )
    else:
        assert allowed, (
            f"the collector scrapes kubelets through the API server's node proxy "
            f"but {COLLECTOR_NAMESPACE}/{collector.service_account} may not get "
            f"nodes/proxy, so its kubernetes-cadvisor and kubernetes-kubelet jobs "
            f"cannot scrape"
        )


def test_collector_scrapes_kubelet_metrics(cluster, collector, route):
    """The cAdvisor and kubelet series behind the Kubernetes dashboards
    only exist if the collector can scrape its node's kubelet. On the direct
    route that needs the kubelet's serving certificate to verify against
    the cluster CA at the node IP, port 10250 to be reachable from pods,
    and `nodes/metrics` to be enough; none of that is visible in a render.

    A probe pod in the collector's namespace runs as the collector's
    ServiceAccount and fetches the cAdvisor URL the route uses, for its own
    node, with that account's token and CA, TLS verification on. It must
    answer 200 with a `container_cpu_usage_seconds_total` line. Then every
    collector pod's log over the last five minutes must name no failed
    scrape of either kubelet job: the probe shows the route can work, the
    logs show the collector's own scrapes do. The window keeps one old
    transient failure on a long-lived cluster from failing a healthy run.

    The log check sees only scrapes that have happened. A collector that
    started less than a scrape interval ago has logged none yet.
    """
    url = cadvisor_url(route)
    token = f"{SERVICE_ACCOUNT_DIR}/token"
    fetch = (
        f"curl --silent --show-error --max-time 30 --cacert {SERVICE_ACCOUNT_DIR}/ca.crt "
        f'-H "Authorization: Bearer $(cat {token})" '
        f'--output {CADVISOR_FILE} --write-out "%{{http_code}}" "{url}"'
    )
    with probe_pod(cluster, service_account=collector.service_account) as (ns, pod):
        code, status = certs.exec_with_exit_code(ns, pod, ["sh", "-c", fetch])
        assert code == 0 and status.strip() == "200", (
            f"{route} route: GET {url} as {collector.service_account} "
            f"gave curl exit={code} output={status!r}"
        )
        _, sample = certs.exec_with_exit_code(
            ns, pod, ["grep", "-m", "1", f"^{CADVISOR_METRIC}", CADVISOR_FILE]
        )
        assert sample.startswith(CADVISOR_METRIC), (
            f"{route} route: {url} answered 200 without a {CADVISOR_METRIC} line"
        )

    collector_pods = collector.ready_pods()
    assert collector_pods, (
        f"no ready pod in {COLLECTOR_NAMESPACE}/{COLLECTOR_DAEMONSET} to read logs from"
    )
    failures = {}
    for collector_pod in collector_pods:
        name = collector_pod.metadata.name
        lines = scrape_failures(
            collector.logs(name, since_seconds=SCRAPE_LOG_WINDOW_SECONDS)
        )
        if lines:
            failures[name] = lines[-3:]
    assert not failures, (
        f"{route} route: collector pods logged failed kubelet scrapes "
        f"(last three each): {failures}"
    )


def test_collector_reads_container_logs(cluster, collector):
    """Container log files under /var/log/pods are readable only by root.
    The collector reads them as uid 0 with every capability dropped, which
    depends on how each provider's nodes own those files. This journey is
    the one place that shows the filelog receiver reads them on a real
    node.

    A probe pod pinned to a collector pod's node prints a line every two
    seconds, so there is always a new file on that node to read. The
    collector's own telemetry, read from inside the cluster at the pod IP
    on port 8888 (it binds the pod IP, so a port-forward does not reach
    it), must show the filelog receiver accepting at least one record
    within two minutes. Then that collector's log must have no
    `permission denied` line: a reader that can open some files but not
    others still counts records.

    Skipped when the collector is configured not to read container logs:
    the logsCollection preset turned off, or a software pack's overrides
    (lgtm-pack with Promtail still on, for one) setting the logs pipeline's
    receivers without filelog. See `telemetry.filelog_skip_reason`.
    """
    reason = filelog_skip_reason(collector.config_text(), collector.extra_configs())
    if reason is not None:
        pytest.skip(reason)

    pods = collector.ready_pods()
    assert pods, f"no ready pod in {COLLECTOR_NAMESPACE}/{COLLECTOR_DAEMONSET}"
    target = pods[0]
    metrics_url = f"http://{target.status.pod_ip}:{TELEMETRY_PORT}/metrics"
    fetch = ["curl", "--silent", "--show-error", "--max-time", "10", metrics_url]

    with probe_pod(cluster, node_name=target.spec.node_name) as (ns, pod):

        def read():
            code, output = certs.exec_with_exit_code(ns, pod, fetch)
            accepted = filelog_accepted(output) if code == 0 else None
            return accepted, code, output

        accepted, code, output = poll_until_settled(
            read,
            lambda r: r[0] is not None and r[0] > 0,
            timeout=LOG_COLLECTION_TIMEOUT,
            interval=LOG_COLLECTION_INTERVAL,
        )

    assert code == 0, f"GET {metrics_url} gave curl exit={code} output={output!r}"
    assert accepted is not None, (
        f"{target.metadata.name} reports no {FILELOG_ACCEPTED_METRIC} series "
        f'with receiver="filelog": the filelog receiver is not running'
    )
    assert accepted > 0, (
        f"{target.metadata.name} on node {target.spec.node_name} accepted no "
        f"container log records within {LOG_COLLECTION_TIMEOUT:g}s"
    )

    denied = permission_denied(collector.logs(target.metadata.name))
    assert not denied, (
        f"{target.metadata.name} logged permission errors (last three): {denied[-3:]}"
    )
