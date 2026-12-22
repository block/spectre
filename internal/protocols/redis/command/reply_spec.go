package command

import (
	"slices"
	"strconv"
	"strings"

	. "github.com/alecthomas/types/optional"
)

// replySpec describes the commands sharing a reply shape and any option that enables it.
type replySpec struct {
	names  []string
	shape  Reply
	option Option[replyOption]
}

// replyOption starts after the command's positional arguments, so keys never count as options.
type replyOption struct {
	start int
	name  string
}

// nativeReply reads a command's reply specification before wire-version conversion.
func nativeReply(arguments [][]byte) Reply {
	name := Name(arguments)
	switch name {
	case "ZUNION", "ZINTER", "ZDIFF":
		return setOperationReply(arguments)
	case "ZPOPMIN", "ZPOPMAX":
		return sortedPopReply(len(arguments))
	}
	specifications := []replySpec{
		{names: []string{"ZRANGE", "ZREVRANGE", "ZRANGEBYSCORE", "ZREVRANGEBYSCORE"}, shape: ScoredPairs, option: Some(replyOption{start: 4, name: "WITHSCORES"})},
		{names: []string{"ZRANDMEMBER"}, shape: ScoredPairs, option: Some(replyOption{start: 3, name: "WITHSCORES"})},
		{names: []string{"ZRANK", "ZREVRANK"}, shape: FlatScores, option: Some(replyOption{start: 3, name: "WITHSCORE"})},
		{names: []string{"HRANDFIELD"}, shape: FieldPairs, option: Some(replyOption{start: 3, name: "WITHVALUES"})},
		{names: []string{"HGETALL"}, shape: HashReply},
		{names: []string{"SMEMBERS", "SINTER", "SUNION", "SDIFF"}, shape: MembersReply},
		{names: []string{readStreamCommand, readStreamGroupCommand}, shape: StreamReply},
		{names: []string{"ZSCORE", "ZINCRBY"}, shape: ScoreReply},
		{names: []string{"ZMSCORE"}, shape: ScoresReply},
		{names: []string{"EVAL", "EVALSHA", "EVAL_RO", "EVALSHA_RO", "FCALL", "FCALL_RO", "FUNCTION", "XINFO", "ZMPOP"}, shape: OpaqueReply},
	}
	for _, specification := range specifications {
		if !slices.Contains(specification.names, name) {
			continue
		}
		if option, conditional := specification.option.Get(); conditional {
			return optionReply(arguments, option.start, option.name, specification.shape)
		}
		return specification.shape
	}
	if strings.Contains(name, ".") {
		return OpaqueReply
	}
	return Native
}

// sortedPopReply distinguishes a single pop from an explicit COUNT, which changes RESP3's nesting.
func sortedPopReply(argumentCount int) Reply {
	if argumentCount == 2 {
		return FlatScores
	}
	return ScoredPairs
}

func optionReply(arguments [][]byte, start int, option string, shape Reply) Reply {
	if start >= len(arguments) {
		return Native
	}
	if slices.ContainsFunc(arguments[start:], func(argument []byte) bool { return strings.EqualFold(string(argument), option) }) {
		return shape
	}
	return Native
}

func setOperationReply(arguments [][]byte) Reply {
	if len(arguments) < 2 {
		return Native
	}
	keys, err := strconv.Atoi(string(arguments[1]))
	if err != nil {
		return Native
	}
	if keys < 1 || keys > len(arguments)-2 {
		return Native
	}
	return optionReply(arguments, keys+2, "WITHSCORES", ScoredPairs)
}
