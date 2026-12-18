//go:build integration

package it

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/alecthomas/kong"

	"github.com/block/spectre/internal/protocols"
	"github.com/block/spectre/internal/protocols/protocolstest"
)

// proxyFlags are a protocol's flags, and the ingresses and sockets it serves.
type proxyFlags struct {
	args      []string
	ingresses map[string]protocols.Ingress
	sockets   map[string]protocols.Socket
}

// configure parses the flags of each protocol into plugins, with their ingresses and sockets in
// a config file.
func configure(t *testing.T, plugins kong.Plugins, flags ...proxyFlags) {
	t.Helper()
	var file strings.Builder
	args := []string{}
	for _, protocol := range flags {
		args = append(args, protocol.args...)
		for _, name := range slices.Sorted(maps.Keys(protocol.ingresses)) {
			ingress := protocol.ingresses[name]
			fmt.Fprintf(&file, "[ingress.%s]\nprotocol = %q\nlisten = %q\nreference = %q\ncandidate = %q\n",
				name, ingress.Protocol, ingress.Listen, ingress.Reference, ingress.Candidate)
		}
		for _, name := range slices.Sorted(maps.Keys(protocol.sockets)) {
			writeSocket(&file, name, protocol.sockets[name])
		}
	}
	protocolstest.ConfigureFile(t, plugins, file.String(), args...)
}

// writeSocket writes the [socket.<name>] table of socket to file.
func writeSocket(file *strings.Builder, name string, socket protocols.Socket) {
	fmt.Fprintf(file, "[socket.%s]\npolicy = %q\ncandidate = %q\n", name, socket.Policy, socket.Candidate)
	for key, value := range map[string]string{"protocol": string(socket.Protocol), "reference": socket.Reference, "target": socket.Target.Address} {
		if value != "" {
			fmt.Fprintf(file, "%s = %q\n", key, value)
		}
	}
	if len(socket.Target.Hosts) > 0 {
		fmt.Fprintf(file, "[socket.%s.target]\n", name)
	}
	for host, url := range socket.Target.Hosts {
		fmt.Fprintf(file, "%q = %q\n", host, url)
	}
}
