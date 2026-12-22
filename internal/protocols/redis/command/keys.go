package command

import (
	"slices"
	"strconv"
	"strings"

	. "github.com/alecthomas/types/optional"
)

// firstKey is the first key among a command's arguments, if it names one.
func firstKey(name string, arguments []string) Option[string] {
	index, ok := keyIndex(name, arguments)
	if !ok || index >= len(arguments) {
		return None[string]()
	}
	return Some(arguments[index])
}

// keyIndex is the index of a command's first key among its arguments, if it names one.
func keyIndex(name string, arguments []string) (index int, ok bool) {
	switch name {
	case "EVAL", "EVALSHA", "EVAL_RO", "EVALSHA_RO", "FCALL", "FCALL_RO":
		// A script or function, then the count of the keys that follow.
		return 2, countsKeys(arguments, 1)
	case "ZUNION", "ZINTER", "ZDIFF", "ZINTERCARD", "SINTERCARD", "LMPOP", "ZMPOP":
		return 1, countsKeys(arguments, 0)
	case readStreamCommand, readStreamGroupCommand:
		return afterToken(arguments, "STREAMS")
	case "OBJECT", "MEMORY", "XINFO", "XGROUP", "BITOP":
		// A subcommand or operation, then the key.
		return 1, true
	case "DBSIZE", "FLUSHALL", "FLUSHDB", "INFO", "TIME", "LASTSAVE", "KEYS", "SCAN", "RANDOMKEY",
		"PUBLISH", "SPUBLISH", "PUBSUB", "SCRIPT", "FUNCTION", "CONFIG", "COMMAND", "SWAPDB":
		return 0, false
	}
	return 0, true
}

// countsKeys reports whether the key count at index counts at least one key.
func countsKeys(arguments []string, index int) bool {
	if index >= len(arguments) {
		return false
	}
	count, err := strconv.Atoi(arguments[index])
	return err == nil && count > 0
}

// afterToken is the index of the argument after token, if the command has it.
func afterToken(arguments []string, token string) (index int, ok bool) {
	found := slices.IndexFunc(arguments, func(argument string) bool { return strings.EqualFold(argument, token) })
	return found + 1, found >= 0
}
