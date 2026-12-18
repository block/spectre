package contain

import (
	"bufio"
	"context"
	"net/netip"
	"os"
	"strings"

	"github.com/alecthomas/errors"

	"github.com/block/spectre/internal/logger"
)

// tableName names the packet filter table that holds every rule contain installs.
const tableName = "spectre"

// resolvConf lists the name servers that the pod's containers query.
const resolvConf = "/etc/resolv.conf"

// Apply rejects the configured user's IP traffic and redirects the configured
// connections, replacing any rules a previous run installed.
func Apply(ctx context.Context, config Config) error {
	if err := config.Validate(); err != nil {
		return err
	}
	servers := []netip.Addr{}
	if config.AllowDNS {
		var err error
		if servers, err = nameServers(resolvConf); err != nil {
			return err
		}
	}
	if err := install(config, servers); err != nil {
		return errors.WithStack(err)
	}
	redirects := make([]string, 0, len(config.Redirects))
	for _, redirect := range config.Redirects {
		redirects = append(redirects, redirect.String())
	}
	logger.FromContext(ctx).InfoContext(ctx, "Rejecting IP traffic", "candidate_uid", config.CandidateUID, "redirects", redirects,
		"name_servers", servers, "table", tableName)
	return nil
}

// nameServers reads the name server addresses of a resolv.conf file. It must list at least one.
func nameServers(path string) ([]netip.Addr, error) {
	file, err := os.Open(path) //nolint:gosec // The path is resolv.conf's, or a test's.
	if err != nil {
		return nil, errors.Wrap(err, "read the name servers")
	}
	defer file.Close()
	servers := []netip.Addr{}
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		fields := strings.Fields(lines.Text())
		if len(fields) < 2 || fields[0] != "nameserver" {
			continue
		}
		server, err := netip.ParseAddr(fields[1])
		if err != nil {
			return nil, errors.Errorf("%s has name server %q, which is not an IP address", path, fields[1])
		}
		servers = append(servers, server.Unmap().WithZone(""))
	}
	if err := lines.Err(); err != nil {
		return nil, errors.Wrap(err, "read the name servers")
	}
	if len(servers) == 0 {
		return nil, errors.Errorf("%s lists no name servers", path)
	}
	return servers, nil
}
