"""Namespaced Kubernetes actions.

Everything a journey creates is namespaced and carries the journey
label, so the blast radius is bounded and leftovers are identifiable.
The one cluster-scoped exception, the webhook journey's
ValidatingWebhookConfiguration, is labelled and has its own sweep here.
No action here asserts; assertions belong in the test files.

`SweepResult` is imported from `nebari_journeys.sweep` rather than defined
here, because `keycloak` reports its own sweep of leftover scratch users
in the same shape and must not import the Kubernetes client to do it. It
stays importable from this module, which is where callers expect it.
"""

import uuid
from dataclasses import dataclass

from kubernetes.client.rest import ApiException
from kubernetes.stream import stream

from nebari_journeys import constants
from nebari_journeys.sweep import SweepResult
from nebari_journeys.waits import wait_for_condition

JOURNEY_LABELS = {constants.JOURNEY_LABEL_KEY: constants.JOURNEY_LABEL_VALUE}

# The utility image every journey pod runs. It is small and stays running, but
# it is NOT preloaded on Nebari nodes: every journey pod pulls it from Docker
# Hub on first use. That dependency is an accepted risk, recorded here so that
# whoever debugs an ImagePullBackOff (rate limiting, an air-gapped cluster, a
# blocked registry) knows the pull is real and expected rather than a symptom
# of a broken node. wait_pod_ready() fails fast on that state rather than
# burning the whole timeout.
UTILITY_IMAGE = "busybox:1.36"
MOUNT_PATH = "/data"

# Container waiting reasons that never resolve on their own. Waiting out the
# full timeout on one of these turns a five-second diagnosis (the image cannot
# be pulled) into a three-minute "pod to be ready" timeout that names nothing.
# ErrImagePull is deliberately NOT here: it is the transient state kubelet
# passes through before settling into ImagePullBackOff, and failing on it
# would make a single slow or retried pull look like an outage.
TERMINAL_WAITING_REASONS = frozenset(
    {
        "ImagePullBackOff",
        "InvalidImageName",
        "CreateContainerConfigError",
        "CreateContainerError",
        "CrashLoopBackOff",
    }
)

# Pod phases from which a pod can never become Ready.
TERMINAL_POD_PHASES = frozenset({"Failed", "Succeeded"})

# Second, independent guard for the sweep: a labeled namespace is only
# deleted if its name also matches this prefix. One label is too thin a
# basis for an irreversible, unattended delete against a cluster that may
# be production; the generator and the guard both build from this constant
# so they can never disagree.
SCRATCH_NAMESPACE_PREFIX = "nebari-journey-"


def terminal_waiting_reason(pod) -> str | None:
    """The container waiting reason a pod is permanently stuck in, if any."""
    for status in pod.status.container_statuses or []:
        waiting = getattr(status.state, "waiting", None) if status.state else None
        if waiting is not None and waiting.reason in TERMINAL_WAITING_REASONS:
            return waiting.reason
    return None


def pod_failure_detail(pod) -> str:
    """Whatever the pod says about why it is not running, for an error message."""
    parts = [f"phase={pod.status.phase!r}"]
    if pod.status.reason:
        parts.append(f"reason={pod.status.reason!r}")
    for status in pod.status.container_statuses or []:
        state = status.state
        waiting = getattr(state, "waiting", None) if state else None
        if waiting is not None and waiting.reason:
            parts.append(f"container {status.name} waiting: {waiting.reason}")
            if waiting.message:
                parts.append(str(waiting.message))
        terminated = getattr(state, "terminated", None) if state else None
        if terminated is not None and terminated.reason:
            parts.append(
                f"container {status.name} terminated: {terminated.reason} "
                f"(exit {terminated.exit_code})"
            )
    return "; ".join(parts)


def scratch_namespace_name() -> str:
    return f"{SCRATCH_NAMESPACE_PREFIX}{uuid.uuid4().hex[:8]}"


def _sweep(names: list[str], delete) -> SweepResult:
    """Delete each name that passes the scratch-prefix guard."""
    result = SweepResult()
    for name in names:
        if not name.startswith(SCRATCH_NAMESPACE_PREFIX):
            result.skipped.append(name)
            continue
        try:
            delete(name=name)
        except ApiException as exc:
            # 404 means something else already removed it, which is the
            # outcome the sweep wanted; anything else left it in place and
            # the caller has to be told. Either way the sweep continues:
            # one undeletable object must not strand the rest.
            if exc.status == 404:
                result.deleted.append(name)
            else:
                result.failed.append(name)
        else:
            result.deleted.append(name)
    return result


def _journey_selector() -> str:
    return f"{constants.JOURNEY_LABEL_KEY}={constants.JOURNEY_LABEL_VALUE}"


def sweep_stale_namespaces(cluster) -> SweepResult:
    """Delete journey namespaces left behind by crashed runs.

    Only namespaces that carry the journey label AND whose name starts
    with SCRATCH_NAMESPACE_PREFIX are deleted. A labeled namespace with a
    foreign name is an anomaly: it is skipped, not deleted and not
    silently dropped.
    """
    stale = cluster.core.list_namespace(label_selector=_journey_selector())
    return _sweep(
        [ns.metadata.name for ns in stale.items], cluster.core.delete_namespace
    )


def sweep_stale_webhook_configurations(cluster) -> SweepResult:
    """Delete journey ValidatingWebhookConfigurations left by crashed runs.

    These are cluster-scoped, so deleting the scratch namespace does not
    remove them. The guards are the namespace sweep's: the journey label
    AND a name starting with SCRATCH_NAMESPACE_PREFIX (journeys name the
    configuration after their scratch namespace).
    """
    stale = cluster.admission.list_validating_webhook_configuration(
        label_selector=_journey_selector()
    )
    return _sweep(
        [config.metadata.name for config in stale.items],
        cluster.admission.delete_validating_webhook_configuration,
    )


def has_ready_endpoint(slices) -> bool:
    """True when any EndpointSlice has an address ready to receive traffic.

    A nil `ready` condition counts as ready: that is how the API defines it
    (V1EndpointConditions.ready in kubernetes 36.0.3).
    """
    for endpoint_slice in slices:
        for endpoint in endpoint_slice.endpoints or []:
            conditions = endpoint.conditions
            ready = conditions is None or conditions.ready is not False
            if ready and endpoint.addresses:
                return True
    return False


@dataclass
class ScratchNamespace:
    """A disposable namespace and the actions available inside it."""

    cluster: object
    name: str

    def create(self) -> None:
        self.cluster.core.create_namespace(
            body={"metadata": {"name": self.name, "labels": dict(JOURNEY_LABELS)}}
        )

    def delete(self) -> list[str]:
        """Delete the namespace and the volumes its claims are bound to.

        Returns the volumes that could not be set to be deleted, so the caller
        can report what may be left behind.
        """
        unreclaimed = self.reclaim_volumes_on_delete()
        try:
            self.cluster.core.delete_namespace(name=self.name)
        except ApiException as exc:
            if exc.status != 404:
                raise
        return unreclaimed

    def reclaim_volumes_on_delete(self) -> list[str]:
        """Set every volume bound to a claim here to be deleted with its claim.

        Classes with a Retain policy (Azure Files, for one) keep the volume
        and its cloud storage after the claim is gone, and keep billing for
        it on a cluster that outlives the run. Never raises: it runs during
        teardown, and an error here must not replace the test's own result.
        Returns the volumes it could not patch, or the namespace itself when
        its claims could not be listed.
        """
        try:
            claims = self.cluster.core.list_namespaced_persistent_volume_claim(
                namespace=self.name
            ).items
        except ApiException as exc:
            if exc.status == 404:
                return []
            return [f"namespace {self.name} ({exc.status} {exc.reason})"]

        unreclaimed = []
        for claim in claims:
            volume = claim.spec.volume_name
            if not volume:
                continue
            try:
                self.cluster.core.patch_persistent_volume(
                    name=volume,
                    body={"spec": {"persistentVolumeReclaimPolicy": "Delete"}},
                )
            except ApiException as exc:
                if exc.status != 404:
                    unreclaimed.append(f"{volume} ({exc.status} {exc.reason})")
        return unreclaimed

    def request_volume(
        self,
        name: str,
        size: str,
        storage_class: str,
        access_mode: str = "ReadWriteOnce",
    ) -> str:
        self.cluster.core.create_namespaced_persistent_volume_claim(
            namespace=self.name,
            body={
                "metadata": {"name": name, "labels": dict(JOURNEY_LABELS)},
                "spec": {
                    "accessModes": [access_mode],
                    "storageClassName": storage_class,
                    "resources": {"requests": {"storage": size}},
                },
            },
        )
        return name

    def wait_volume_bound(self, name: str, timeout: float = 180) -> None:
        """Wait for a PVC to bind, naming its events if it never does.

        CI destroys the cluster right after the journeys run, so a bare
        timeout leaves nothing to inspect. The PVC's events are where
        Kubernetes says why: ProvisioningFailed with the provisioner's error,
        or only ExternalProvisioning ("waiting for a volume to be created")
        when the provisioner never picked the claim up.
        """

        def bound() -> bool:
            pvc = self.cluster.core.read_namespaced_persistent_volume_claim(
                name=name, namespace=self.name
            )
            return pvc.status.phase == "Bound"

        try:
            wait_for_condition(
                bound, timeout=timeout, description=f"PVC {self.name}/{name} to bind"
            )
        except TimeoutError as exc:
            raise TimeoutError(f"{exc}; {self.volume_events(name)}") from exc

    def volume_events(self, name: str) -> str:
        """The PVC's events as one line, for an error message.

        Never raises: it only runs on a path that is already failing, and an
        error here must not replace the timeout it is meant to explain.
        """
        try:
            events = self.cluster.core.list_namespaced_event(
                namespace=self.name,
                field_selector=(
                    f"involvedObject.kind=PersistentVolumeClaim,involvedObject.name={name}"
                ),
            ).items
        except ApiException as exc:
            return f"could not read PVC events: {exc.status} {exc.reason}"
        if not events:
            return "the PVC has no events"
        lines = [f"{e.type} {e.reason} (x{e.count or 1}): {e.message}" for e in events]
        return "PVC events: " + " | ".join(lines)

    def run_pod(
        self,
        name: str,
        pvc_name: str | None = None,
        command: list[str] | None = None,
        run_as_user: int | None = None,
        fs_group: int | None = None,
    ) -> str:
        """Start a utility pod, optionally mounting a PVC at MOUNT_PATH.

        run_as_user and fs_group set the pod securityContext, for journeys
        that must write as a non-root user the way real workloads do. Both
        are omitted when unset, so the image default (root) applies.
        """
        container = {
            "name": "main",
            "image": UTILITY_IMAGE,
            "command": command or ["sh", "-c", "sleep 3600"],
            "volumeMounts": [],
        }
        volumes: list[dict] = []
        if pvc_name is not None:
            volumes.append(
                {"name": "data", "persistentVolumeClaim": {"claimName": pvc_name}}
            )
            container["volumeMounts"].append({"name": "data", "mountPath": MOUNT_PATH})

        spec: dict = {
            "restartPolicy": "Never",
            "containers": [container],
            "volumes": volumes,
        }
        security_context = {}
        if run_as_user is not None:
            security_context["runAsUser"] = run_as_user
        if fs_group is not None:
            security_context["fsGroup"] = fs_group
        if security_context:
            spec["securityContext"] = security_context

        self.cluster.core.create_namespaced_pod(
            namespace=self.name,
            body={
                "metadata": {"name": name, "labels": dict(JOURNEY_LABELS)},
                "spec": spec,
            },
        )
        return name

    def wait_pod_ready(self, name: str, timeout: float = 180) -> None:
        """Wait for a pod to be Ready, failing fast on states that never will.

        A pod that cannot pull its image, or that has already terminated, is
        never going to become Ready. Polling it until the timeout expires
        reports only "timed out waiting for pod X to be ready", which says
        nothing about why. Raising immediately with the phase and the
        container's waiting reason turns that into a one-line diagnosis in a
        CI log.

        A 404 here means the opposite of what it means in delete_pod: right
        after create_namespaced_pod returns, the API server can briefly not
        yet serve the object back to a subsequent read (observed on EKS).
        That is "not visible yet", not "gone", so it is treated as NOT
        READY and polling continues. Every other ApiException still
        propagates, and a terminal phase or waiting reason still raises
        immediately even if a 404 was seen on an earlier poll.
        """

        def ready() -> bool:
            try:
                pod = self.cluster.core.read_namespaced_pod(
                    name=name, namespace=self.name
                )
            except ApiException as exc:
                if exc.status == 404:
                    return False
                raise
            phase = pod.status.phase

            if phase in TERMINAL_POD_PHASES:
                raise RuntimeError(
                    f"pod {self.name}/{name} reached phase {phase!r} and will never "
                    f"become ready ({pod_failure_detail(pod)})"
                )

            reason = terminal_waiting_reason(pod)
            if reason is not None:
                raise RuntimeError(
                    f"pod {self.name}/{name} is stuck in {reason!r} and will never "
                    f"become ready ({pod_failure_detail(pod)})"
                )

            if phase != "Running":
                return False
            conditions = pod.status.conditions or []
            return any(c.type == "Ready" and c.status == "True" for c in conditions)

        wait_for_condition(
            ready, timeout=timeout, description=f"pod {self.name}/{name} to be ready"
        )

    def wait_service_endpoint_ready(self, name: str, timeout: float = 120) -> None:
        """Wait until the Service has a ready address in its EndpointSlices.

        A Ready pod is not yet a reachable Service: the EndpointSlice
        controller publishes the address afterwards, and a client (or the
        API server calling a webhook) that dials in between is refused.

        Necessary but not sufficient: kube-proxy programs the ClusterIP
        shortly after this returns, so the first dial can still be refused.
        Callers that dial retry transient connect errors on top of this
        (certs.curl_command, certs.wait_webhook_consulted).
        """

        def ready() -> bool:
            slices = self.cluster.discovery.list_namespaced_endpoint_slice(
                namespace=self.name,
                label_selector=f"kubernetes.io/service-name={name}",
            )
            return has_ready_endpoint(slices.items)

        wait_for_condition(
            ready,
            timeout=timeout,
            description=f"Service {self.name}/{name} to have a ready endpoint",
        )

    def delete_pod(self, name: str, timeout: float = 180) -> None:
        self.cluster.core.delete_namespaced_pod(name=name, namespace=self.name)

        def gone() -> bool:
            # Here a 404 means the opposite of what it means in
            # wait_pod_ready: this poll starts only after a successful
            # delete, so a 404 means the object is actually gone, not that
            # it is not visible yet. Both interpretations are correct for
            # their own call site; do not "harmonise" them.
            try:
                self.cluster.core.read_namespaced_pod(name=name, namespace=self.name)
            except ApiException as exc:
                return exc.status == 404
            return False

        wait_for_condition(
            gone, timeout=timeout, description=f"pod {self.name}/{name} to be deleted"
        )

    def exec(self, pod: str, command: list[str]) -> str:
        """Run a command in a pod and return its combined output.

        HAZARD, read before adding a caller: the exit code is NOT checked and
        stderr is merged into the returned string. A command that fails
        returns its error text as if it were content, so
        `if ns.exec(...) != ""` is a false pass, and `assert expected in
        ns.exec(...)` is the only safe shape.

        Every current caller uses that safe shape: they assert on a specific
        canary string, which a shell error message cannot satisfy, and only
        quote any other exec output in a failure message. A caller
        that needs to know whether the command SUCCEEDED must not use this
        method as-is; give it a checked variant built on
        `stream(..., _preload_content=False)`, which exposes `returncode` and
        separates the channels.
        """
        return stream(
            self.cluster.core.connect_get_namespaced_pod_exec,
            pod,
            self.name,
            command=command,
            stderr=True,
            stdin=False,
            stdout=True,
            tty=False,
        )
