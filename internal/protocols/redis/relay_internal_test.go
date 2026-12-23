package redis

import (
	"bytes"
	"context"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"

	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/redis/command"
	"github.com/block/spectre/internal/protocols/redis/resp"
	"github.com/block/spectre/internal/proxy"
)

func TestRedisQueuedConnectionCommandsWaitForExec(t *testing.T) {
	for name, arguments := range map[string][][]byte{
		"Ping":    {[]byte("PING")},
		"Echo":    {[]byte("ECHO"), []byte("echo")},
		"Select":  {[]byte("SELECT"), []byte("1")},
		"Unwatch": {[]byte("UNWATCH")},
		"Client":  {[]byte("CLIENT"), []byte("GETNAME")},
	} {
		t.Run(name, func(t *testing.T) {
			conn := newCandidateConn(t.Context(), nil, "cache", 1)
			conn.handle(command.Unwrap([][]byte{[]byte("MULTI")}))
			reply, _ := conn.handle(command.Unwrap(arguments))
			assert.Equal(t, resp.SimpleText("QUEUED"), reply)
			assert.Equal(t, command.Scope{Socket: "cache"}, conn.scope)
		})
	}
}

func TestRedisPendingCommandsStopOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	conn := newReferenceConn(ctx, nil, "cache")
	for range pendingCommands {
		conn.pending <- pending{}
	}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		conn.relayCommands(ctx, strings.NewReader("PING\r\n"), io.Discard)
	}()
	cancel()
	select {
	case <-finished:
	case <-time.After(time.Second):
		// Unblock a broken relay before failing the test.
		<-conn.pending
		<-finished
		t.Fatal("pending command send ignored cancellation")
	}
}

func TestRedisDiscardDoesNotApplyQueuedSelect(t *testing.T) {
	conn := newCandidateConn(t.Context(), nil, "cache", 1)
	conn.handle(command.Unwrap([][]byte{[]byte("MULTI")}))
	conn.handle(command.Unwrap([][]byte{[]byte("SELECT"), []byte("1")}))
	reply, _ := conn.handle(command.Unwrap([][]byte{[]byte("DISCARD")}))
	assert.Equal(t, resp.OK(), reply)
	assert.Equal(t, command.Scope{Socket: "cache"}, conn.scope)
}

func TestRedisObservationQueueReleasesBudgetAfterQuarantine(t *testing.T) {
	server := relayTestServer(t)
	observations := newObservations(server, func(_ pending, _ resp.Value) {
		t.Fatal("quarantined observations must not run")
	})
	reply := resp.Bulk(bytes.Repeat([]byte("x"), 600))
	observations.add(t.Context(), pending{}, reply)
	observations.add(t.Context(), pending{}, reply)
	assert.True(t, server.candidates.QuarantineStatus().Ok())
	observations.close()
	observations.run()
	assert.True(t, server.reserve(server.budget.Limit()))
}

func TestRedisRepliesReachReferenceWhileObservationWaits(t *testing.T) {
	server := relayTestServer(t)
	conn := newReferenceConn(t.Context(), server, "cache")
	conn.pending <- pending{sent: command.Sent{Arguments: [][]byte{[]byte("FIRST")}}}
	conn.pending <- pending{sent: command.Sent{Arguments: [][]byte{[]byte("SECOND")}}}
	held := make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	defer release()
	seen := make(chan string, 2)
	observations := newObservations(server, func(answered pending, _ resp.Value) {
		<-held
		seen <- answered.sent.Name()
	})
	observed := make(chan struct{})
	go func() { defer close(observed); observations.run() }()
	var received bytes.Buffer
	relayed := make(chan struct{})
	go func() {
		defer close(relayed)
		conn.relayReplies(strings.NewReader("+first\r\n+second\r\n"), &received, observations)
	}()
	select {
	case <-relayed:
		assert.Equal(t, "+first\r\n+second\r\n", received.String())
	case <-time.After(time.Second):
		t.Fatal("reference replies waited for observation")
	}
	observations.close()
	release()
	<-observed
	assert.Equal(t, []string{"FIRST", "SECOND"}, []string{<-seen, <-seen})
	assert.True(t, server.budget.Reserve(server.budget.Limit()))
}

func TestRedisPassThroughDeliversEventsWhileUpstreamStaysOpen(t *testing.T) {
	for name, network := range map[string]string{"TCP": "tcp", "Unix": "unix"} {
		t.Run(name, func(t *testing.T) {
			client, reference := referenceStream(t, network)
			source, upstream := io.Pipe()
			finished := make(chan struct{})
			defer func() {
				upstream.Close()
				source.Close()
				reference.Close()
				client.Close()
				<-finished
			}()
			conn := newReferenceConn(t.Context(), nil, "cache")
			conn.pending <- pending{sent: command.Sent{Arguments: [][]byte{[]byte("MONITOR")}}, class: command.Unsupported, stops: true}
			go func() {
				defer close(finished)
				conn.relayReplies(source, reference, nil)
			}()
			assert.NoError(t, client.SetReadDeadline(time.Now().Add(5*time.Second)))
			// Redis can send an event with the initial reply, or later on the same stream.
			_, err := upstream.Write([]byte("+OK\r\n+first event\r\n"))
			assert.NoError(t, err)
			initial := make([]byte, len("+OK\r\n+first event\r\n"))
			_, err = io.ReadFull(client, initial)
			assert.NoError(t, err)
			assert.Equal(t, "+OK\r\n+first event\r\n", string(initial))
			_, err = upstream.Write([]byte("+next event\r\n"))
			assert.NoError(t, err)
			next := make([]byte, len("+next event\r\n"))
			_, err = io.ReadFull(client, next)
			assert.NoError(t, err)
			assert.Equal(t, "+next event\r\n", string(next))
		})
	}
}

func referenceStream(t *testing.T, network string) (net.Conn, net.Conn) {
	t.Helper()
	address := "127.0.0.1:0"
	if network == "unix" {
		// A relative name stays within Darwin's Unix socket path limit.
		t.Chdir(t.TempDir())
		address = "reference.sock"
	}
	listener, err := net.Listen(network, address)
	assert.NoError(t, err)
	defer listener.Close()
	client, err := net.Dial(network, listener.Addr().String())
	assert.NoError(t, err)
	reference, err := listener.Accept()
	assert.NoError(t, err)
	return client, reference
}

func relayTestServer(t *testing.T) *Server {
	t.Helper()
	candidates := proxy.NewCandidates(proxy.NewCandidatesConfig(), model.Egress, proxy.NewSharedQuarantine())
	t.Cleanup(candidates.Close)
	return &Server{candidates: candidates, budget: proxy.NewBudget(1024)}
}
