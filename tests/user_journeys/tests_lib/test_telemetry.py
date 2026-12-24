from unittest.mock import MagicMock

import pytest
from kubernetes.client.rest import ApiException

from nebari_journeys import constants
from nebari_journeys.telemetry import (
    COLLECTOR_NAMESPACE,
    PROBE_DEADLINE_SECONDS,
    PROBE_POD_PREFIX,
    ROUTE_DIRECT,
    ROUTE_PROXY,
    SCRAPE_LOG_WINDOW_SECONDS,
    Collector,
    CollectorNamespace,
    cadvisor_url,
    filelog_accepted,
    filelog_skip_reason,
    kubelet_route,
    permission_denied,
    probe_pod,
    probe_pod_manifest,
    scrape_failures,
    service_account_review,
)

PROXY_CONFIG = """
- job_name: 'kubernetes-cadvisor'
  relabel_configs:
    - replacement: /api/v1/nodes/$${1}/proxy/metrics/cadvisor
- job_name: 'kubernetes-kubelet'
  relabel_configs:
    - replacement: /api/v1/nodes/$${1}/proxy/metrics
"""

DIRECT_CONFIG = """
- job_name: 'kubernetes-cadvisor'
  relabel_configs:
    - replacement: ${env:K8S_NODE_IP}:10250
      target_label: __address__
    - replacement: /metrics/cadvisor
- job_name: 'kubernetes-kubelet'
"""


@pytest.mark.parametrize(
    ("config", "want"),
    [
        (PROXY_CONFIG, ROUTE_PROXY),
        (DIRECT_CONFIG, ROUTE_DIRECT),
    ],
    ids=["proxy", "direct"],
)
def test_kubelet_route(config, want):
    assert kubelet_route(config) == want


def test_kubelet_route_without_kubelet_jobs_raises():
    with pytest.raises(ValueError, match="kubernetes-cadvisor"):
        kubelet_route("receivers:\n  otlp: {}\n")


@pytest.mark.parametrize(
    ("route", "want"),
    [
        (ROUTE_DIRECT, "https://${K8S_NODE_IP}:10250/metrics/cadvisor"),
        (
            ROUTE_PROXY,
            (
                "https://kubernetes.default.svc:443/api/v1/nodes/${K8S_NODE_NAME}"
                "/proxy/metrics/cadvisor"
            ),
        ),
    ],
)
def test_cadvisor_url(route, want):
    assert cadvisor_url(route) == want


def test_cadvisor_url_unknown_route_raises():
    with pytest.raises(ValueError, match="sideways"):
        cadvisor_url("sideways")


@pytest.mark.parametrize(
    ("text", "want"),
    [
        (
            (
                "# HELP x\n"
                'otelcol_receiver_accepted_log_records_total{receiver="filelog",transport=""} 12\n'
            ),
            12.0,
        ),
        (
            (
                'otelcol_receiver_accepted_log_records_total{receiver="filelog",a="1"} 2\n'
                'otelcol_receiver_accepted_log_records_total{receiver="filelog",a="2"} 3\n'
            ),
            5.0,
        ),
        (
            'otelcol_receiver_accepted_log_records_total{receiver="filelog"} 0\n',
            0.0,
        ),
        (
            (
                'otelcol_receiver_accepted_log_records_total{receiver="otlp"} 7\n'
                'otelcol_receiver_refused_log_records_total{receiver="filelog"} 7\n'
            ),
            None,
        ),
        ("", None),
    ],
    ids=["one series", "summed", "zero", "other receiver or metric", "empty"],
)
def test_filelog_accepted(text, want):
    assert filelog_accepted(text) == want


def test_scrape_failures_keeps_only_kubelet_jobs():
    log = (
        'warn Failed to scrape Prometheus endpoint {"job": "kubernetes-cadvisor"}\n'
        'warn Failed to scrape Prometheus endpoint {"job": "kubernetes-pods"}\n'
        "info kubernetes-kubelet started\n"
        'warn Failed to scrape Prometheus endpoint {"job": "kubernetes-kubelet"}\n'
    )
    got = scrape_failures(log)
    assert len(got) == 2
    assert "kubernetes-cadvisor" in got[0]
    assert "kubernetes-kubelet" in got[1]


def test_permission_denied_ignores_case():
    log = "ok\nopen /var/log/pods/x: Permission Denied\nfine\n"
    assert permission_denied(log) == ["open /var/log/pods/x: Permission Denied"]


@pytest.mark.parametrize(
    ("kwargs", "want_attributes"),
    [
        (
            {"verb": "get", "resource": "secrets"},
            {"verb": "get", "resource": "secrets"},
        ),
        (
            {"verb": "get", "resource": "nodes", "subresource": "proxy"},
            {"verb": "get", "resource": "nodes", "subresource": "proxy"},
        ),
        (
            {"verb": "list", "resource": "secrets", "resource_namespace": "monitoring"},
            {"verb": "list", "resource": "secrets", "namespace": "monitoring"},
        ),
    ],
    ids=["cluster scope", "subresource", "namespaced"],
)
def test_service_account_review(kwargs, want_attributes):
    review = service_account_review("sa", "ns", **kwargs)
    spec = review["spec"]
    assert spec["user"] == "system:serviceaccount:ns:sa"
    assert spec["groups"] == [
        "system:serviceaccounts",
        "system:serviceaccounts:ns",
        "system:authenticated",
    ]
    assert spec["resourceAttributes"] == want_attributes


@pytest.mark.parametrize(
    ("service_account", "node_name"),
    [(None, None), ("collector", None), (None, "node-a")],
    ids=["plain", "service account", "pinned"],
)
def test_probe_pod_manifest(service_account, node_name):
    manifest = probe_pod_manifest("p", service_account, node_name)
    spec = manifest["spec"]
    assert manifest["metadata"]["labels"] == {
        constants.JOURNEY_LABEL_KEY: constants.JOURNEY_LABEL_VALUE
    }
    assert spec["automountServiceAccountToken"] is (service_account is not None)
    assert spec.get("serviceAccountName") == service_account
    assert spec.get("nodeName") == node_name
    assert spec["activeDeadlineSeconds"] == PROBE_DEADLINE_SECONDS
    container = spec["containers"][0]
    assert {e["name"] for e in container["env"]} == {"K8S_NODE_IP", "K8S_NODE_NAME"}
    assert container["securityContext"]["runAsNonRoot"] is True
    assert container["securityContext"]["allowPrivilegeEscalation"] is False


@pytest.mark.parametrize("action", ["create", "delete", "reclaim_volumes_on_delete"])
def test_collector_namespace_refuses_namespace_actions(action):
    cluster = MagicMock()
    ns = CollectorNamespace(cluster)
    with pytest.raises(RuntimeError, match="not a scratch namespace"):
        getattr(ns, action)()
    cluster.core.delete_namespace.assert_not_called()
    cluster.core.create_namespace.assert_not_called()


def _volume(config_map_name=None):
    volume = MagicMock()
    if config_map_name is None:
        volume.config_map = None
    else:
        volume.config_map.name = config_map_name
    return volume


def _collector(volumes, config_maps, service_account="otel"):
    cluster = MagicMock()

    def read(name, namespace):
        assert namespace == COLLECTOR_NAMESPACE
        if name not in config_maps:
            raise ApiException(status=404)
        cm = MagicMock()
        cm.data = config_maps[name]
        return cm

    cluster.core.read_namespaced_config_map.side_effect = read
    daemonset = MagicMock()
    daemonset.spec.template.spec.volumes = volumes
    daemonset.spec.template.spec.service_account_name = service_account
    return Collector(cluster=cluster, daemonset=daemonset)


def test_config_text_finds_the_configmap_with_kubelet_jobs():
    collector = _collector(
        [_volume(), _volume("overrides-missing"), _volume("other"), _volume("relay")],
        {"other": {"x": "nothing here"}, "relay": {"relay": PROXY_CONFIG}},
    )
    assert collector.config_text() == PROXY_CONFIG


def test_config_text_without_kubelet_jobs_raises():
    collector = _collector([_volume("other")], {"other": {"x": "nothing"}})
    with pytest.raises(LookupError, match="names a kubelet scrape job"):
        collector.config_text()


@pytest.mark.parametrize(
    ("allowed", "evaluation_error", "want"),
    [
        (True, None, True),
        (False, None, False),
        (None, None, False),
        (False, "webhook authorizer unreachable", RuntimeError),
        (True, "partial rule evaluation failed", RuntimeError),
    ],
    ids=["allowed", "denied", "unset", "denied with error", "allowed with error"],
)
def test_may_reads_the_review_status(allowed, evaluation_error, want):
    collector = _collector([], {})
    status = (
        collector.cluster.authorization.create_subject_access_review.return_value.status
    )
    status.allowed = allowed
    status.evaluation_error = evaluation_error
    if want is RuntimeError:
        with pytest.raises(RuntimeError, match=evaluation_error):
            collector.may("get", "secrets")
    else:
        assert collector.may("get", "secrets") is want
    body = (
        collector.cluster.authorization.create_subject_access_review.call_args.kwargs[
            "body"
        ]
    )
    assert body["spec"]["user"] == f"system:serviceaccount:{COLLECTOR_NAMESPACE}:otel"


def test_service_account_defaults_to_default():
    collector = _collector([], {}, service_account=None)
    assert collector.service_account == "default"


def _ready_pod():
    pod = MagicMock()
    pod.status.phase = "Running"
    condition = MagicMock()
    condition.type = "Ready"
    condition.status = "True"
    pod.status.conditions = [condition]
    pod.status.container_statuses = []
    return pod


def test_probe_pod_is_deleted_when_the_body_raises():
    cluster = MagicMock()
    deleted = []
    reads = iter([_ready_pod()])

    def read(name, namespace):
        try:
            return next(reads)
        except StopIteration:
            raise ApiException(status=404) from None

    cluster.core.read_namespaced_pod.side_effect = read
    cluster.core.delete_namespaced_pod.side_effect = lambda name, namespace: (
        deleted.append((namespace, name))
    )

    with (
        pytest.raises(AssertionError, match="journey failed"),
        probe_pod(cluster) as (_, name),
    ):
        assert name.startswith(PROBE_POD_PREFIX)
        raise AssertionError("journey failed")

    assert deleted == [(COLLECTOR_NAMESPACE, name)]


def test_probe_pod_delete_failure_warns_instead_of_raising():
    cluster = MagicMock()
    cluster.core.read_namespaced_pod.return_value = _ready_pod()
    cluster.core.delete_namespaced_pod.side_effect = ApiException(
        status=403, reason="Forbidden"
    )

    with pytest.warns(UserWarning, match="403 Forbidden"), probe_pod(cluster):
        pass


def _pod(name, ready, ip="10.0.0.1"):
    pod = MagicMock()
    pod.metadata.name = name
    pod.status.pod_ip = ip
    condition = MagicMock()
    condition.type = "Ready"
    condition.status = "True" if ready else "False"
    pod.status.conditions = [condition]
    return pod


def test_ready_pods_skips_unready_and_unaddressed_pods():
    collector = _collector([], {})
    collector.daemonset.spec.selector.match_labels = {"b": "2", "a": "1"}
    collector.cluster.core.list_namespaced_pod.return_value.items = [
        _pod("ready", True),
        _pod("crash-looping", False),
        _pod("no-ip", True, ip=None),
    ]
    assert [p.metadata.name for p in collector.ready_pods()] == ["ready"]
    collector.cluster.core.list_namespaced_pod.assert_called_once_with(
        namespace=COLLECTOR_NAMESPACE, label_selector="a=1,b=2"
    )


def test_probe_pod_is_deleted_when_it_never_becomes_ready():
    cluster = MagicMock()
    deleted = []
    stuck = MagicMock()
    stuck.status.phase = "Failed"
    stuck.status.reason = None
    stuck.status.container_statuses = []
    reads = iter([stuck])

    def read(name, namespace):
        try:
            return next(reads)
        except StopIteration:
            raise ApiException(status=404) from None

    cluster.core.read_namespaced_pod.side_effect = read
    cluster.core.delete_namespaced_pod.side_effect = lambda name, namespace: (
        deleted.append((namespace, name))
    )
    body_ran = []

    with (
        pytest.raises(RuntimeError, match="will never become ready"),
        probe_pod(cluster),
    ):
        body_ran.append(True)

    assert body_ran == []
    assert len(deleted) == 1
    assert deleted[0][0] == COLLECTOR_NAMESPACE
    assert deleted[0][1].startswith(PROBE_POD_PREFIX)


MAIN_WITH_FILELOG = """
receivers:
  filelog:
    include: [/var/log/pods/*/*/*.log]
  otlp: {}
  prometheus:
    config:
      scrape_configs:
        - job_name: kubernetes-cadvisor
service:
  pipelines:
    logs:
      receivers: [otlp, filelog]
"""

MAIN_WITHOUT_FILELOG = """
receivers:
  otlp: {}
  prometheus:
    config:
      scrape_configs:
        - job_name: kubernetes-cadvisor
service:
  pipelines:
    logs:
      receivers: [otlp]
"""


@pytest.mark.parametrize(
    ("main", "extras", "want"),
    [
        (MAIN_WITH_FILELOG, {}, None),
        (MAIN_WITHOUT_FILELOG, {}, "defines no filelog receiver"),
        (
            MAIN_WITH_FILELOG,
            {
                "opentelemetry-collector-overrides/relay.yaml": (
                    "service:\n  pipelines:\n    logs:\n      receivers: [otlp]\n"
                )
            },
            "opentelemetry-collector-overrides/relay.yaml",
        ),
        (
            MAIN_WITH_FILELOG,
            {
                "overrides/relay.yaml": (
                    "service:\n  pipelines:\n    logs:\n"
                    "      receivers: [otlp, filelog]\n"
                )
            },
            None,
        ),
        (
            MAIN_WITH_FILELOG,
            {
                "overrides/relay.yaml": (
                    "exporters:\n  otlphttp:\n    endpoint: http://x\n"
                    "service:\n  pipelines:\n    metrics:\n"
                    "      exporters: [otlphttp]\n"
                )
            },
            None,
        ),
        (MAIN_WITH_FILELOG, {"overrides/relay.yaml": "{}"}, None),
    ],
    ids=[
        "run: preset on, no overrides",
        "skip: no filelog receiver",
        "skip: override logs pipeline drops filelog",
        "run: override keeps filelog",
        "run: override has no logs pipeline",
        "run: empty fallback override",
    ],
)
def test_filelog_skip_reason(main, extras, want):
    got = filelog_skip_reason(main, extras)
    if want is None:
        assert got is None
    else:
        assert want in got


def test_extra_configs_are_every_other_mounted_configmap():
    collector = _collector(
        [_volume(), _volume("relay"), _volume("overrides"), _volume("missing")],
        {
            "relay": {"relay": PROXY_CONFIG},
            "overrides": {"relay.yaml": "{}", "notes": "x"},
        },
    )
    assert collector.extra_configs() == {
        "overrides/relay.yaml": "{}",
        "overrides/notes": "x",
    }


@pytest.mark.parametrize(
    ("since_seconds", "want_kwargs"),
    [
        (None, {}),
        (SCRAPE_LOG_WINDOW_SECONDS, {"since_seconds": SCRAPE_LOG_WINDOW_SECONDS}),
    ],
    ids=["whole log", "window"],
)
def test_logs_passes_the_window(since_seconds, want_kwargs):
    collector = _collector([], {})
    collector.daemonset.spec.template.spec.containers[0].name = "otel"
    collector.logs("pod-a", since_seconds=since_seconds)
    collector.cluster.core.read_namespaced_pod_log.assert_called_once_with(
        name="pod-a",
        namespace=COLLECTOR_NAMESPACE,
        container="otel",
        _preload_content=False,
        **want_kwargs,
    )


def test_logs_returns_the_log_text_line_by_line():
    # The client's own decoding turns a log body into str(bytes): one
    # "b'...\\n...'" line with escaped newlines. logs() decodes the raw
    # body itself, so lines stay lines and a bad byte cannot break it.
    collector = _collector([], {})
    collector.daemonset.spec.template.spec.containers[0].name = "otel"
    collector.cluster.core.read_namespaced_pod_log.return_value.data = (
        b"first line\nsecond \xff line\n"
    )
    assert collector.logs("pod-a").splitlines() == ["first line", "second \ufffd line"]


def test_scrape_failures_ignore_other_jobs_in_a_decoded_log():
    collector = _collector([], {})
    collector.daemonset.spec.template.spec.containers[0].name = "otel"
    collector.cluster.core.read_namespaced_pod_log.return_value.data = (
        b"info\tscrape_configs: kubernetes-cadvisor kubernetes-kubelet\n"
        b'warn\tFailed to scrape Prometheus endpoint\t{job=\\"kubernetes-pods\\"}\n'
    )
    assert scrape_failures(collector.logs("pod-a")) == []


def test_scrape_log_window_is_five_minutes():
    assert SCRAPE_LOG_WINDOW_SECONDS == 300
