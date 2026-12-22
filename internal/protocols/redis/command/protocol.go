package command

import (
	"slices"
	"strconv"
	"strings"

	"github.com/alecthomas/errors"

	"github.com/block/spectre/internal/protocols/redis/resp"
)

// nativeReply describes command-specific structures that RESP's value kinds alone cannot translate.
func nativeReply(arguments [][]byte) Reply {
	name := Name(arguments)
	switch name {
	case "ZRANGE", "ZREVRANGE", "ZRANGEBYSCORE", "ZREVRANGEBYSCORE":
		return optionReply(arguments, 4, "WITHSCORES", ScoredPairs)
	case "ZRANDMEMBER":
		return optionReply(arguments, 3, "WITHSCORES", ScoredPairs)
	case "ZUNION", "ZINTER", "ZDIFF":
		return setOperationReply(arguments)
	case "ZPOPMIN", "ZPOPMAX":
		if len(arguments) == 2 {
			return FlatScores
		}
		return ScoredPairs
	case "ZRANK", "ZREVRANK":
		return optionReply(arguments, 3, "WITHSCORE", FlatScores)
	case "HRANDFIELD":
		return optionReply(arguments, 3, "WITHVALUES", FieldPairs)
	case "HGETALL":
		return HashReply
	case "SMEMBERS", "SINTER", "SUNION", "SDIFF":
		return MembersReply
	case readStreamCommand, readStreamGroupCommand:
		return StreamReply
	case "ZSCORE", "ZINCRBY":
		return ScoreReply
	case "ZMSCORE":
		return ScoresReply
	case "EVAL", "EVALSHA", "EVAL_RO", "EVALSHA_RO", "FCALL", "FCALL_RO", "FUNCTION", "XINFO", "ZMPOP":
		return OpaqueReply
	}
	if strings.Contains(name, ".") {
		return OpaqueReply
	}
	return Native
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

// ProtocolReply adapts the result's command-specific structure before encoding it in the client's protocol.
func ProtocolReply(reply resp.Value, shape Reply, from, to int) (resp.Value, error) {
	if from == to {
		return reply, nil
	}
	if reply.IsError() {
		return protocolValue(reply, to), nil
	}
	if shape == OpaqueReply {
		return resp.Value{}, errors.New("the command's reply cannot safely change RESP protocol")
	}
	if reply.IsNull() {
		return protocolNull(shape, to), nil
	}
	adapted, err := protocolStructure(reply, shape, to)
	return protocolValue(adapted, to), err
}

func protocolStructure(reply resp.Value, shape Reply, protocol int) (resp.Value, error) {
	switch shape {
	case ScoredPairs, FieldPairs:
		return protocolPairs(reply.Elements, shape == ScoredPairs, protocol)
	case StreamReply:
		return protocolStreams(reply.Kind, reply.Elements, protocol)
	case HashReply:
		return protocolAggregate(reply, resp.Map, protocol)
	case MembersReply:
		return protocolAggregate(reply, resp.Set, protocol)
	case ScoreReply:
		return protocolScore(reply, protocol)
	case ScoresReply:
		return protocolScores(reply, protocol)
	case FlatScores:
		return protocolFlatScores(reply, protocol)
	case Native, Flag, Applied, Status, Count, BlockReply, OpaqueReply:
	}
	return reply, nil
}

func protocolAggregate(reply resp.Value, kind resp.Kind, protocol int) (resp.Value, error) {
	if protocol == 2 {
		return reply, nil
	}
	if reply.Kind != resp.Array {
		return resp.Value{}, errors.New("Redis aggregate reply is not an array")
	}
	if kind == resp.Map && len(reply.Elements)%2 != 0 {
		return resp.Value{}, errors.New("Redis map reply does not contain whole pairs")
	}
	reply.Kind = kind
	return reply, nil
}

func protocolScore(reply resp.Value, protocol int) (resp.Value, error) {
	if protocol == 2 {
		return reply, nil
	}
	if reply.IsNull() {
		return resp.Value{Kind: resp.Null}, nil
	}
	if reply.Kind != resp.BulkString {
		return resp.Value{}, errors.New("Redis score reply is not a bulk string")
	}
	if _, err := strconv.ParseFloat(string(reply.Text), 64); err != nil {
		return resp.Value{}, errors.Wrap(err, "Redis score is not a number")
	}
	return resp.Value{Kind: resp.Double, Text: reply.Text}, nil
}

func protocolScores(reply resp.Value, protocol int) (resp.Value, error) {
	elements := make([]resp.Value, len(reply.Elements))
	for index, element := range reply.Elements {
		score, err := protocolScore(element, protocol)
		if err != nil {
			return resp.Value{}, err
		}
		elements[index] = score
	}
	reply.Elements = elements
	return reply, nil
}

func protocolFlatScores(reply resp.Value, protocol int) (resp.Value, error) {
	elements := slices.Clone(reply.Elements)
	for index := 1; index < len(elements); index += 2 {
		score, err := protocolScore(elements[index], protocol)
		if err != nil {
			return resp.Value{}, err
		}
		elements[index] = score
	}
	reply.Elements = elements
	return reply, nil
}

// protocolPairs groups RESP2's flat pairs for RESP3, or flattens RESP3's pairs for RESP2.
func protocolPairs(elements []resp.Value, scores bool, protocol int) (resp.Value, error) {
	if protocol == 2 {
		return flattenPairs(elements)
	}
	return groupPairs(elements, scores)
}

func flattenPairs(pairs []resp.Value) (resp.Value, error) {
	elements := make([]resp.Value, 0, len(pairs)*2)
	for _, pair := range pairs {
		if pair.Kind != resp.Array || len(pair.Elements) != 2 {
			return resp.Value{}, errors.New("Redis reply does not contain pairs")
		}
		elements = append(elements, pair.Elements...)
	}
	return resp.List(elements...), nil
}

func groupPairs(flat []resp.Value, scores bool) (resp.Value, error) {
	if len(flat)%2 != 0 {
		return resp.Value{}, errors.New("Redis reply does not contain whole pairs")
	}
	elements := make([]resp.Value, 0, len(flat)/2)
	for index := 0; index < len(flat); index += 2 {
		value := flat[index+1]
		if scores {
			score, err := protocolScore(value, 3)
			if err != nil {
				return resp.Value{}, err
			}
			value = score
		}
		elements = append(elements, resp.List(flat[index], value))
	}
	return resp.List(elements...), nil
}

func protocolStreams(kind resp.Kind, elements []resp.Value, protocol int) (resp.Value, error) {
	if protocol == 2 {
		if kind != resp.Map {
			return resp.Value{}, errors.New("Redis stream reply is not a map")
		}
		return groupPairs(elements, false)
	}
	flat, err := flattenPairs(elements)
	flat.Kind = resp.Map
	return flat, err
}

func protocolNull(shape Reply, protocol int) resp.Value {
	if protocol == 3 {
		return resp.Value{Kind: resp.Null}
	}
	if shape == StreamReply || shape == BlockReply {
		return resp.Value{Kind: resp.Array, Nil: true}
	}
	return resp.NilBulk()
}

func protocolValue(reply resp.Value, protocol int) resp.Value {
	if protocol == 2 {
		return reply.RESP2()
	}
	if reply.IsNull() {
		return resp.Value{Kind: resp.Null}
	}
	return reply
}
