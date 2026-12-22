package redis

import (
	"bytes"
	"context"
	"io"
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

func relayTestServer(t *testing.T) *Server {
	t.Helper()
	candidates := proxy.NewCandidates(proxy.NewCandidatesConfig(), model.Egress, proxy.NewSharedQuarantine())
	t.Cleanup(candidates.Close)
	return &Server{candidates: candidates, budget: proxy.NewBudget(1024)}
}
