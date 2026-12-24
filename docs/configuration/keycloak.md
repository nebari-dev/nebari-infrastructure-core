# Keycloak Configuration

Settings for the Keycloak that NIC installs.

> This documentation is auto-generated from source code using `go generate`.

## Table of Contents

- [KeycloakConfig](#keycloakconfig)

---

## KeycloakConfig

KeycloakConfig is the top-level `keycloak:` block. It configures the Keycloak
that NIC installs.

With `log_successful_events` on, successful events (sign-ins, token
refreshes, admin changes) go to the cluster's ordinary logs, which anyone who
can read those logs sees. The lines include usernames (e-mail addresses with
Google sign-in) and IP addresses. Failed events are logged at `warn` without
it. An existing cluster picks up a change only with `nic deploy --regen-apps`.

| Field | YAML Key | Type | Required | Description |
|-------|----------|------|----------|-------------|
| LogSuccessfulEvents | `log_successful_events` | `*bool` | No | LogSuccessfulEvents logs successful Keycloak events at `info`. Default: false. |

