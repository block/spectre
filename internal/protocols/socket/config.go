// Package socket serves sockets the candidate is pointed at instead of ones it must not use
// as the service, such as those of the pod's sidecars. A forwarded socket relays the
// candidate's connections to a target unchanged, and a discarded one answers its HTTP
// requests and drops them.
package socket

// Config is empty: the sockets are the [socket.<name>] tables of the config file, which
// the registry parses for every provider.
type Config struct{}

// Validate accepts the empty config. The registry checks the sockets.
func (c Config) Validate() error {
	return nil
}
