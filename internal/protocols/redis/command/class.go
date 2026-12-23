package command

import (
	"slices"
	"strings"
)

const (
	readStreamCommand      = "XREAD"
	readStreamGroupCommand = "XREADGROUP"
)

// Class is how the proxy treats a command.
type Class int

const (
	// Paired commands pair with the other side's, and the candidate's get the reference's replies.
	Paired Class = iota
	// Connection commands only change or ask about the connection. They are never paired, and the
	// proxy answers the candidate's itself.
	Connection
	// Transaction commands watch keys, or open, run or drop a MULTI block, whose commands pair as one.
	Transaction
	// Unsupported commands quarantine the candidate when it sends them.
	Unsupported
)

// isConnectionCommand reports whether a command only changes or asks about the connection.
func isConnectionCommand(name string) bool {
	switch name {
	case "AUTH", "HELLO", "SELECT", "PING", "ECHO", "READONLY", "READWRITE", "QUIT", "RESET":
		return true
	}
	return false
}

// isTransactionCommand reports whether a command watches keys or opens, runs or drops a MULTI block.
func isTransactionCommand(name string) bool {
	switch name {
	case "MULTI", "EXEC", "DISCARD", "WATCH", "UNWATCH":
		return true
	}
	return false
}

// QueuesInMulti reports whether Redis queues a command inside MULTI rather than running it immediately.
func QueuesInMulti(arguments [][]byte) bool {
	switch Name(arguments) {
	case "MULTI", "EXEC", "DISCARD", "WATCH", "QUIT", "RESET":
		return false
	}
	return true
}

// isConnectionClientCommand reports whether a CLIENT subcommand only changes or asks about the connection.
func isConnectionClientCommand(sub string) bool {
	switch sub {
	case "SETNAME", "SETINFO", "GETNAME", "ID", "NO-EVICT", "NO-TOUCH":
		return true
	}
	return false
}

// isModeCommand reports whether a command switches a connection into a mode whose replies are no
// longer one for each command.
func isModeCommand(name string) bool {
	switch name {
	case "SUBSCRIBE", "PSUBSCRIBE", "SSUBSCRIBE", "UNSUBSCRIBE", "PUNSUBSCRIBE", "SUNSUBSCRIBE", "MONITOR", "SYNC", "PSYNC":
		return true
	}
	return false
}

// isBlockingCommand reports whether a command may wait longer than a match window for its reply.
func isBlockingCommand(name string, arguments [][]byte) bool {
	switch name {
	case "BLPOP", "BRPOP", "BRPOPLPUSH", "BLMOVE", "BLMPOP", "BZPOPMIN", "BZPOPMAX", "BZMPOP", "WAIT", "WAITAOF":
		return true
	case readStreamCommand, readStreamGroupCommand:
		return blocksStream(arguments)
	}
	return false
}

// Classify says how the proxy treats a command, and why it is unsupported if it is.
func Classify(arguments [][]byte) (class Class, unsupported string) {
	name := Name(arguments)
	switch {
	case isConnectionCommand(name):
		return Connection, ""
	case isTransactionCommand(name):
		return Transaction, ""
	case name == "CLIENT":
		return classifyClient(arguments)
	case isModeCommand(name):
		return Unsupported, name + " is not supported, because its replies are not one for each command"
	case isBlockingCommand(name, arguments):
		return Unsupported, name + " is not supported, because it blocks"
	}
	return Paired, ""
}

// classifyClient classifies a CLIENT subcommand.
func classifyClient(arguments [][]byte) (Class, string) {
	sub := ""
	if len(arguments) > 1 {
		sub = strings.ToUpper(string(arguments[1]))
	}
	if isConnectionClientCommand(sub) {
		return Connection, ""
	}
	return Unsupported, strings.TrimSpace("CLIENT "+sub) + " is not supported"
}

// blocksStream reports whether a stream read waits for entries.
func blocksStream(arguments [][]byte) (blocks bool) {
	return slices.ContainsFunc(arguments[1:], func(argument []byte) bool { return strings.EqualFold(string(argument), "BLOCK") })
}

// StopsReplies reports whether a command leaves a connection's later replies no longer one
// for each command, so they cannot be followed.
func StopsReplies(arguments [][]byte) (stops bool) {
	name := Name(arguments)
	if isModeCommand(name) {
		return true
	}
	return name == "CLIENT" && len(arguments) > 2 && strings.EqualFold(string(arguments[1]), "REPLY") &&
		!strings.EqualFold(string(arguments[2]), "ON")
}
