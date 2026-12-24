package config

// KeycloakConfig is the top-level `keycloak:` block. It configures the Keycloak
// that NIC installs.
//
// With `log_successful_events` on, successful events (sign-ins, token
// refreshes, admin changes) go to the cluster's ordinary logs, which anyone who
// can read those logs sees. The lines include usernames (e-mail addresses with
// Google sign-in) and IP addresses. Failed events are logged at `warn` without
// it. An existing cluster picks up a change only with `nic deploy --regen-apps`.
type KeycloakConfig struct {
	// LogSuccessfulEvents logs successful Keycloak events at `info`. Default: false.
	LogSuccessfulEvents *bool `yaml:"log_successful_events,omitempty"`
}

// LogSuccessfulEventsEnabled reports whether Keycloak logs successful events.
// nil-safe; an omitted block or field means false.
func (k *KeycloakConfig) LogSuccessfulEventsEnabled() bool {
	if k == nil || k.LogSuccessfulEvents == nil {
		return false
	}
	return *k.LogSuccessfulEvents
}
