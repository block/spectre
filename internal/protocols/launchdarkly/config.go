// Package launchdarkly relays the candidate's LaunchDarkly traffic, so it reads the same feature
// flags as the reference without acting as the service. Flag reads go on to the socket's target,
// and analytics events are answered as sent and dropped, so the candidate's evaluations are
// never reported as the service's.
package launchdarkly

// Config is empty: the socket is a [socket.<name>] table of the config file, which the
// registry parses for every provider.
type Config struct{}

// Validate accepts the empty config. The registry checks the socket.
func (c Config) Validate() error {
	return nil
}
