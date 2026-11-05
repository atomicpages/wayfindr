package daemon

// CredentialChanged calls the hook the daemon gave the broker as
// auth.BrokerOptions.OnCredentialChanged, as the broker does once it has
// stored a new token or deleted a credential. Kept as a test-only seam
// until the auth flow (wayfindr-421) and revoke (wayfindr-141) give the
// daemon routes that store and delete credentials; the broker's own tests
// cover that it calls the hook.
func (d *Daemon) CredentialChanged(connector string) { d.onCredentialChanged(connector) }
