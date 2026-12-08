//go:build linux

package contain

import (
	"github.com/alecthomas/errors"
	"github.com/google/nftables"
	"github.com/google/nftables/binaryutil"
	"github.com/google/nftables/expr"
	"golang.org/x/sys/unix"
)

// destinationNAT is the connection tracking status bit of connections whose
// destination was rewritten, such as by a redirect.
const destinationNAT uint32 = 1 << 5

// install replaces the table with one whose rules redirect the configured
// connections and DNS queries and reject the user's other IPv4 and IPv6 traffic, in one atomic batch.
func install(config Config) error {
	conn, err := nftables.New()
	if err != nil {
		return errors.Wrap(err, "open packet filter connection")
	}
	table := &nftables.Table{Family: nftables.TableFamilyINet, Name: tableName}
	// Adding before deleting removes a previous run's table, and succeeds when there is none.
	conn.AddTable(table)
	conn.DelTable(table)
	conn.AddTable(table)
	accept := nftables.ChainPolicyAccept
	if len(config.Redirects) > 0 || len(config.DNSRedirects) > 0 {
		// Running before the other destination NAT chains, such as a service mesh's,
		// means a redirected connection is rewritten by no other rule.
		redirect := conn.AddChain(&nftables.Chain{
			Name:     "redirect",
			Table:    table,
			Type:     nftables.ChainTypeNAT,
			Hooknum:  nftables.ChainHookOutput,
			Priority: nftables.ChainPriorityRef(*nftables.ChainPriorityNATDest - 1),
			Policy:   &accept,
		})
		for _, exprs := range redirectRules(config) {
			conn.AddRule(&nftables.Rule{Table: table, Chain: redirect, Exprs: exprs})
		}
	}
	output := conn.AddChain(&nftables.Chain{
		Name:     "output",
		Table:    table,
		Type:     nftables.ChainTypeFilter,
		Hooknum:  nftables.ChainHookOutput,
		Priority: nftables.ChainPriorityFilter,
		Policy:   &accept,
	})
	for _, exprs := range rules(config) {
		conn.AddRule(&nftables.Rule{Table: table, Chain: output, Exprs: exprs})
	}
	return errors.Wrap(conn.Flush(), "install packet filter rules")
}

// redirectRules send each redirect's TCP connections, and each DNS redirect's UDP and TCP
// DNS queries, to their loopback ports.
func redirectRules(config Config) [][]expr.Any {
	rules := [][]expr.Any{}
	for _, redirect := range config.Redirects {
		rules = append(rules, redirectTo(toPort(redirect.UID, unix.IPPROTO_TCP, redirect.Port), redirect.LocalPort))
	}
	for _, redirect := range config.DNSRedirects {
		for _, protocol := range dnsProtocols() {
			rules = append(rules, redirectTo(toPort(redirect.UID, protocol, dnsPort), redirect.LocalPort))
		}
	}
	return rules
}

// dnsProtocols are the transport protocols that DNS queries use.
func dnsProtocols() []byte {
	return []byte{unix.IPPROTO_UDP, unix.IPPROTO_TCP}
}

// redirectTo rewrites the destination of the packets that match to port on loopback.
func redirectTo(match []expr.Any, port uint16) []expr.Any {
	return append(match,
		&expr.Immediate{Register: 1, Data: binaryutil.BigEndian.PutUint16(port)},
		&expr.Redir{RegisterProtoMin: 1, RegisterProtoMax: 1, Flags: unix.NF_NAT_RANGE_PROTO_SPECIFIED},
	)
}

// rules accept the user's packets on established and redirected connections, and
// reject the rest as if nothing were listening.
func rules(config Config) [][]expr.Any {
	established := binaryutil.NativeEndian.PutUint32(expr.CtStateBitESTABLISHED | expr.CtStateBitRELATED)
	none := binaryutil.NativeEndian.PutUint32(0)
	accepted := [][]expr.Any{
		append(owner(config.CandidateUID),
			&expr.Ct{Register: 1, Key: expr.CtKeySTATE},
			&expr.Bitwise{SourceRegister: 1, DestRegister: 1, Len: 4, Mask: established, Xor: none},
			&expr.Cmp{Op: expr.CmpOpNeq, Register: 1, Data: none},
			&expr.Verdict{Kind: expr.VerdictAccept},
		),
	}
	// Only traffic that a redirect rewrote passes, so the user reaches no other local port.
	rewritten := func(protocol byte, port uint16) []expr.Any {
		return append(toPort(config.CandidateUID, protocol, port),
			&expr.Ct{Register: 1, Key: expr.CtKeySTATUS},
			&expr.Bitwise{SourceRegister: 1, DestRegister: 1, Len: 4, Mask: binaryutil.NativeEndian.PutUint32(destinationNAT), Xor: none},
			&expr.Cmp{Op: expr.CmpOpNeq, Register: 1, Data: none},
			&expr.Verdict{Kind: expr.VerdictAccept},
		)
	}
	for _, redirect := range config.Redirects {
		if redirect.UID == config.CandidateUID {
			accepted = append(accepted, rewritten(unix.IPPROTO_TCP, redirect.LocalPort))
		}
	}
	for _, redirect := range config.DNSRedirects {
		if redirect.UID != config.CandidateUID {
			continue
		}
		for _, protocol := range dnsProtocols() {
			accepted = append(accepted, rewritten(protocol, redirect.LocalPort))
		}
	}
	return append(accepted,
		append(owner(config.CandidateUID), &expr.Reject{Type: unix.NFT_REJECT_ICMPX_UNREACH, Code: unix.NFT_REJECT_ICMPX_PORT_UNREACH}))
}

// owner matches the packets of uid's sockets.
func owner(uid uint32) []expr.Any {
	return []expr.Any{
		&expr.Meta{Key: expr.MetaKeySKUID, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: binaryutil.NativeEndian.PutUint32(uid)},
	}
}

// toPort matches uid's packets of protocol, TCP or UDP, to port.
func toPort(uid uint32, protocol byte, port uint16) []expr.Any {
	return append(owner(uid),
		&expr.Meta{Key: expr.MetaKeyL4PROTO, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{protocol}},
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseTransportHeader, Offset: 2, Len: 2},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: binaryutil.BigEndian.PutUint16(port)},
	)
}
