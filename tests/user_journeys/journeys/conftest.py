"""Fixtures shared by every journey.

Journeys need a cluster. The library's own tests live in tests_lib/,
outside this directory, so nothing here runs for them: an autouse
fixture only applies beneath the conftest that defines it.
"""

import warnings

import pytest

from nebari_journeys import trust
from nebari_journeys.cluster import Cluster
from nebari_journeys.k8s import (
    ScratchNamespace,
    scratch_namespace_name,
    sweep_stale_namespaces,
    sweep_stale_webhook_configurations,
)


@pytest.fixture(scope="session")
def cluster() -> Cluster:
    return Cluster.connect()


@pytest.fixture(scope="session", autouse=True)
def sweep_leftovers(cluster):
    """Remove journey namespaces left behind by earlier crashed runs."""
    result = sweep_stale_namespaces(cluster)
    if result.deleted:
        print(f"swept stale journey namespaces: {', '.join(result.deleted)}")
    if result.failed:
        print(
            "!!! ANOMALY: stale journey namespaces could NOT be deleted and are "
            f"still on the cluster: {', '.join(result.failed)}"
        )
    if result.skipped:
        # A labeled namespace whose name does not match the scratch prefix
        # is an anomaly, not a routine outcome: it was left undeleted on
        # purpose, and someone needs to see it.
        print(
            "!!! ANOMALY: namespaces carry the journey label but do not "
            f"match the scratch prefix, and were NOT deleted: {', '.join(result.skipped)}"
        )
    _report_webhook_sweep(sweep_stale_webhook_configurations(cluster))
    return result


def _report_webhook_sweep(result) -> None:
    """Cluster-scoped webhook configurations outlive their namespace, so a
    crashed run's are swept separately and reported the same way."""
    if result.deleted:
        print(
            "swept stale journey ValidatingWebhookConfigurations: "
            f"{', '.join(result.deleted)}"
        )
    if result.failed:
        print(
            "!!! ANOMALY: stale journey ValidatingWebhookConfigurations could NOT "
            f"be deleted and are still on the cluster: {', '.join(result.failed)}"
        )
    if result.skipped:
        print(
            "!!! ANOMALY: ValidatingWebhookConfigurations carry the journey label "
            "but do not match the scratch prefix, and were NOT deleted: "
            f"{', '.join(result.skipped)}"
        )


@pytest.fixture(scope="session")
def gateway_address(cluster) -> str:
    return cluster.gateway_address()


@pytest.fixture(scope="session")
def platform_domain(cluster) -> str:
    return cluster.domain()


@pytest.fixture(scope="session")
def gateway_reachable(platform_domain, gateway_address) -> bool:
    """Probe the gateway ONCE per session and fail every journey that
    needs it with a single precise diagnosis, instead of letting each one
    independently burn a 30 second connect timeout discovering the same
    unreachable address.

    Deliberately NOT autouse: test_smoke.py and the storage journeys talk
    to the Kubernetes API only and must keep running when the gateway is
    unroutable. Only fixtures that actually need gateway HTTP access
    (keycloak, and anything downstream of it) depend on this.

    Fails rather than skips: an unreachable gateway means a real user
    cannot reach Keycloak either, so this is a platform failure, not an
    environment quirk to shrug off.
    """
    port = 443
    if not trust.gateway_reachable(gateway_address, port=port):
        pytest.fail(
            f"gateway for platform domain {platform_domain!r} is not reachable: "
            f"TCP connect to {gateway_address}:{port} failed. Every journey that "
            "needs Keycloak, ArgoCD, or the Longhorn UI cannot proceed, since a "
            "real user could not reach them either. Common causes: a cloud "
            "load balancer that is not routable from this host, or a local "
            "kind cluster created with a custom https_port (the suite probes "
            f"{port}, and kind host port mappings are fixed at cluster "
            "creation). Confirm the gateway address is actually reachable "
            "from this host before re-running."
        )
    return True


@pytest.fixture(scope="session")
def trust_anchor_pem(cluster) -> str | None:
    """The raw anchor PEM, or None when the system trust store suffices.

    Fetched once per session and shared by `trust_anchor` (the file path
    `requests` and Playwright's context options read) and `anchor_trust`.
    Chromium's SPKI pin uses `gateway_certificate_pem` instead.
    """
    return trust.trust_anchor_pem(cluster)


@pytest.fixture(scope="session")
def gateway_certificate_pem(cluster) -> str | None:
    """The gateway's own certificate, which Chromium's SPKI pin needs.

    Not the anchor: Chromium matches the pin against the chain the gateway
    sends, which doesn't include a root CA. See
    `trust.gateway_certificate_pem`.
    """
    return trust.gateway_certificate_pem(cluster)


@pytest.fixture(scope="session")
def anchor_trust(trust_anchor_pem, platform_domain) -> str:
    """How the gateway chain stands relative to public trust.

    Three outcomes, not two -- see `trust.classify_anchor`. The suite
    previously asked only "is this a self-signed leaf?" and treated "no"
    as "publicly trusted", which mis-handled Let's Encrypt STAGING in one
    direction and production ACME in the other.
    """
    return trust.classify_anchor(trust_anchor_pem, platform_domain)


@pytest.fixture(scope="session")
def trust_anchor(trust_anchor_pem, anchor_trust, tmp_path_factory) -> str | None:
    """Path to a CA file, or None when the system trust store suffices.

    None for a publicly trusted chain, so `requests` runs with plain
    `verify=True` exactly as a real client would, rather than being handed
    the cluster's own certificate to trust. The file is only written when
    the chain genuinely needs it.
    """
    if anchor_trust == trust.PUBLICLY_TRUSTED:
        return None
    return trust.write_trust_anchor(trust_anchor_pem, tmp_path_factory.mktemp("trust"))


SELF_SIGNED_WARNING = (
    "self signed cert detected, skipping tls tests "
    "(see nebari_journeys.trust.is_self_signed_leaf; NIC signs its own gateway "
    "certificates with the cluster root CA since #447, so this shape comes from "
    "an operator-supplied certificate.existing_secret)"
)

PRIVATELY_ISSUED_WARNING = (
    "the gateway certificate is a real chain from a CA the public trust store "
    "does not carry -- Let's Encrypt STAGING is exactly this shape, and every "
    "cloud fixture in .github/fixtures/deploy/ uses the staging endpoint on "
    "purpose so CI never consumes production ACME rate limits. A journey whose "
    "SUBJECT is public trust cannot pass here, and its failure would report a "
    "deliberate CI choice as a platform defect, so it is skipped. A self-signed "
    "cluster has the same shape: its gateway chains to the cluster's own root "
    "CA (nebari-ca-issuer). Point the "
    "suite at a cluster issued by a publicly trusted CA to run it."
)

PRIVATELY_ISSUED_TRUSTED_CA_WARNING = (
    "the gateway certificate chains to a CA nothing outside this cluster "
    "trusts (Let's Encrypt STAGING, or a private CA), so a THIRD PARTY -- "
    "ArgoCD's server performing OIDC discovery against the external Keycloak "
    "URL -- cannot validate it. The SPKI pin only relaxes Chromium in this "
    "process and does nothing for a separate server, so this journey is "
    "skipped rather than failed."
)

SELF_SIGNED_TRUSTED_CA_WARNING = (
    "self signed cert detected: ArgoCD cannot trust the gateway certificate for "
    "server-side OIDC discovery, so ArgoCD SSO is UNVERIFIED and known broken on "
    "this cluster (#490; #447 gave NIC's own clusters a root CA, so this leaf "
    "comes from an operator-supplied certificate; #607 blocks in-cluster "
    "resolution of the issuer URL outside local clusters). A cluster with a "
    "publicly trusted certificate runs this journey normally."
)


@pytest.fixture(scope="session")
def self_signed_anchor(anchor_trust) -> bool:
    """True when the derived anchor is a self-signed leaf, not a real CA.

    NIC no longer produces this shape for its own gateway (#447 signs it
    with the cluster root CA); it comes from an operator-supplied
    `certificate.existing_secret` (see the nebari_journeys.trust module
    docstring): a `CA:FALSE`
    end-entity certificate that Chromium cannot accept as a trust anchor
    by any NSS trick. Browser journeys still run, pinned to that
    certificate's public key via chromium_args' SPKI flag; only journeys
    whose SUBJECT is certificate validity or chain trust itself (marked
    `tls`) are skipped, since those cannot pass against a leaf that was
    never meant to be an anchor.
    """
    return anchor_trust == trust.SELF_SIGNED_LEAF


@pytest.fixture(scope="session", autouse=True)
def warn_once_if_not_publicly_trusted(anchor_trust):
    """Surface the relaxation once per session, even if no `tls`-marked
    journey exists yet to be skipped by it, so an operator running
    locally can see that certificate validation has been narrowed for
    the browser rather than discovering it later. A UserWarning, the same
    mechanism test_smoke.py uses for drift reporting, surfaces in
    pytest's warnings summary without needing -s, and does not fail
    the run.
    """
    if anchor_trust == trust.SELF_SIGNED_LEAF:
        warnings.warn(SELF_SIGNED_WARNING, UserWarning, stacklevel=2)
    elif anchor_trust == trust.PRIVATELY_ISSUED:
        warnings.warn(PRIVATELY_ISSUED_WARNING, UserWarning, stacklevel=2)


@pytest.fixture(autouse=True)
def skip_tls_marked_tests_without_public_trust(request, anchor_trust):
    """Skip `tls`-marked journeys when the anchor is a self-signed leaf.

    Scoped narrowly to tests whose SUBJECT is certificate validity or
    chain trust itself: everything else (including every browser journey
    that merely travels over TLS) keeps running, pinned by the SPKI flag
    in chromium_args.
    """
    if anchor_trust == trust.PUBLICLY_TRUSTED:
        return
    if request.node.get_closest_marker("tls"):
        pytest.skip(
            SELF_SIGNED_WARNING
            if anchor_trust == trust.SELF_SIGNED_LEAF
            else PRIVATELY_ISSUED_WARNING
        )


@pytest.fixture(autouse=True)
def skip_trusted_ca_marked_tests_without_public_trust(request, anchor_trust):
    """Skip `requires_trusted_ca`-marked journeys when the anchor is a
    self-signed leaf.

    This is a different failure shape from `tls`-marked journeys: those
    fail because the TEST RUNNER cannot validate the chain. Here, the
    runner's own trust is irrelevant -- it is a THIRD PARTY (ArgoCD's
    server, performing OIDC discovery against the external Keycloak URL)
    that cannot trust the gateway's self-signed leaf. No SPKI pin fixes
    that: the pin only relaxes Chromium's trust in this process, and
    ArgoCD's server is a separate process with no such pin. See issues
    #490 (ArgoCD's OIDC discovery fails TLS verification: ArgoCD does
    not mount `nebari-trust-bundle`, so the cluster root CA from #447 is
    not available to it) and #607 (a second, separate blocker outside
    local clusters: the external hostname may not resolve in-cluster).
    """
    if anchor_trust == trust.PUBLICLY_TRUSTED:
        return
    if request.node.get_closest_marker("requires_trusted_ca"):
        pytest.skip(
            SELF_SIGNED_TRUSTED_CA_WARNING
            if anchor_trust == trust.SELF_SIGNED_LEAF
            else PRIVATELY_ISSUED_TRUSTED_CA_WARNING
        )


@pytest.fixture(scope="session")
def dns_mapping(cluster, platform_domain, gateway_address):
    """Map the platform domain to the gateway only when DNS does not already.

    Deliberately NOT autouse, for the same reason `gateway_reachable` is
    not. Requesting it pulls in `gateway_address`, which polls the gateway
    Service until a load-balancer address appears; as an autouse fixture
    that made every journey -- including `test_smoke.py` and the storage
    journeys, which speak only to the Kubernetes API -- error out on a
    cluster whose gateway Service never gets an EXTERNAL-IP at all. Only
    the fixtures that actually need to reach a name under the platform
    domain depend on this: `keycloak`, `browser_type_launch_args`, and
    `test_tls.py`, which asks for it by name.

    The mapping rebinds `socket.getaddrinfo` process-wide, so the
    kubeconfig's API host is exempted: without that, a cluster whose API
    server lives under the platform domain would have every subsequent
    Kubernetes API call routed to the gateway. See
    `trust.install_dns_mapping` and `Cluster.api_host`.
    """
    if not trust.needs_dns_mapping(platform_domain, gateway_address):
        yield False
        return
    undo = trust.install_dns_mapping(
        platform_domain,
        gateway_address,
        exempt_hosts=[cluster.api_host()],
    )
    try:
        yield True
    finally:
        undo()


@pytest.fixture
def scratch_namespace(cluster, request):
    ns = ScratchNamespace(cluster, scratch_namespace_name())
    ns.create()
    try:
        yield ns
    finally:
        if request.config.getoption("--keep-namespace"):
            print(f"--keep-namespace set; leaving {ns.name} in place")
        else:
            unreclaimed = ns.delete()
            if unreclaimed:
                print(
                    f"could not set these volumes to be deleted with {ns.name}, "
                    f"so they may be left behind: {', '.join(unreclaimed)}"
                )


@pytest.fixture(scope="session")
def keycloak(cluster, platform_domain, trust_anchor, dns_mapping, gateway_reachable):
    """The admin client, with leftover scratch users swept first.

    The sweep lives here rather than in an autouse fixture on purpose: it
    needs Keycloak, and Keycloak needs a reachable gateway. As an autouse
    fixture it would force gateway reachability on `test_smoke.py` and the
    storage journeys, which is exactly what `gateway_reachable`'s comment
    exists to prevent. Any journey that touches the realm triggers the
    sweep; journeys that do not are unaffected.
    """
    from nebari_journeys.keycloak import Keycloak, sweep_scratch_users

    client = Keycloak.for_cluster(cluster, platform_domain, trust_anchor)

    result = sweep_scratch_users(client)  # never raises; see its docstring
    if result.deleted:
        print(f"swept leftover scratch realm users: {', '.join(result.deleted)}")
    if result.failed:
        # An undeleted scratch user is an ENABLED account in a live realm,
        # and the admits journey puts one in longhorn-admins, so this can
        # be a privileged leftover. Nobody gets to miss it.
        print(
            "!!! ANOMALY: leftover scratch realm users could NOT be deleted "
            "and are still enabled in the realm: " + ", ".join(result.failed)
        )
    if result.skipped:
        print(
            "!!! ANOMALY: users matched the scratch search but not both "
            "scratch guards (username prefix plus scratch email domain), "
            f"and were NOT deleted: {', '.join(result.skipped)}"
        )
    return client


@pytest.fixture
def scratch_user(keycloak):
    """A throwaway realm user, deleted afterwards even when the test fails.

    Built from SCRATCH_USER_PREFIX, the same constant `sweep_scratch_users`
    re-checks before deleting anything, so a user created here is always a
    user the next run's sweep will look at.

    A failed delete is still swallowed rather than failing the journey --
    the journey's own result is the more useful signal -- but it is
    reported as an anomaly, not a print in passing, because what is left
    behind is an ENABLED account in a live realm. `test_longhorn_ui_admits_
    a_user_in_the_admins_group` adds this user to longhorn-admins before
    logging in, so the leak can be a privileged one.
    """
    import requests

    from nebari_journeys.keycloak import generated_password, scratch_username

    username = scratch_username()
    password = generated_password()
    user_id = keycloak.create_user(username, password)
    try:
        yield {"id": user_id, "username": username, "password": password}
    finally:
        try:
            keycloak.delete_user(user_id)
        except (requests.exceptions.RequestException, KeyError, ValueError) as exc:
            print(
                f"!!! ANOMALY: scratch realm user {username} (id {user_id}) could "
                f"NOT be deleted and is still ENABLED in the realm: {exc}. The "
                "next run's sweep will clear it; delete it now if this realm is "
                "not disposable."
            )


@pytest.fixture(scope="session")
def browser_type_launch_args(
    browser_type_launch_args,
    platform_domain,
    gateway_address,
    dns_mapping,
    gateway_certificate_pem,
    anchor_trust,
):
    """Map the platform domain for Chromium, and when the chain isn't
    publicly trusted, pin Chromium's trust to the gateway certificate's
    exact public key via --ignore-certificate-errors-spki-list (see the
    nebari_journeys.trust module docstring). When the chain is publicly
    trusted, nothing extra is added: Chromium runs exactly as a real
    user's browser would.
    """
    args = list(browser_type_launch_args.get("args", []))
    args.extend(
        trust.chromium_args(
            platform_domain,
            gateway_address,
            dns_mapping,
            gateway_certificate_pem,
            anchor_trust,
        )
    )
    return {**browser_type_launch_args, "args": args}


@pytest.fixture(scope="session")
def browser_context_args(browser_context_args, trust_anchor):
    """Left unchanged: `ignore_https_errors` is forbidden in this suite, and
    `client_certificates` is for TLS *client* authentication (mTLS), not for
    trusting a server's CA, so it does nothing for a self-signed gateway.

    Trust for a self-signed gateway certificate is established at Chromium
    launch, via --ignore-certificate-errors-spki-list in
    `browser_type_launch_args` (see that fixture and the nebari_journeys.trust
    module docstring for the trade this makes), not through any
    BrowserContext option. Do not reach for `ignore_https_errors` to work
    around a rejected self-signed chain: the SPKI pin is the fix.
    """
    return dict(browser_context_args)
