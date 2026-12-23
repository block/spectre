package command_test

import (
	"encoding/json"
	"testing"

	"github.com/alecthomas/assert/v2"
	. "github.com/alecthomas/types/optional"
	"go.jetify.com/typeid"

	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/protocols/redis/command"
	"github.com/block/spectre/internal/protocols/redis/resp"
)

func TestSpellingsReadAsOneCommand(t *testing.T) {
	inAnHour := command.Expiry{AfterMs: Some[int64](3_600_000)}
	for name, test := range map[string]struct {
		arguments []string
		command   command.Command
		reply     command.Reply
	}{
		"Set":             {arguments: []string{"set", "k", "v"}, command: command.Set{Key: "k", Value: "v"}},
		"SetEx":           {arguments: []string{"SET", "k", "v", "EX", "3600"}, command: command.Set{Key: "k", Value: "v", Expiry: Some(inAnHour)}},
		"SetPx":           {arguments: []string{"SET", "k", "v", "px", "3600000"}, command: command.Set{Key: "k", Value: "v", Expiry: Some(inAnHour)}},
		"SetexCommand":    {arguments: []string{"SETEX", "k", "3600", "v"}, command: command.Set{Key: "k", Value: "v", Expiry: Some(inAnHour)}},
		"PsetexCommand":   {arguments: []string{"PSETEX", "k", "3600000", "v"}, command: command.Set{Key: "k", Value: "v", Expiry: Some(inAnHour)}},
		"SetAt":           {arguments: []string{"SET", "k", "v", "EXAT", "2"}, command: command.Set{Key: "k", Value: "v", Expiry: Some(command.Expiry{AtMs: Some[int64](2000)})}},
		"SetNX":           {arguments: []string{"SET", "k", "v", "NX"}, command: command.Set{Key: "k", Value: "v", Condition: Some("NX")}, reply: command.Applied},
		"SetNXGet":        {arguments: []string{"SET", "k", "v", "NX", "GET"}, command: command.Set{Key: "k", Value: "v", Condition: Some("NX"), Get: true}},
		"SetnxCommand":    {arguments: []string{"SETNX", "k", "v"}, command: command.Set{Key: "k", Value: "v", Condition: Some("NX")}, reply: command.Flag},
		"SetKeepTTL":      {arguments: []string{"SET", "k", "v", "KEEPTTL"}, command: command.Set{Key: "k", Value: "v", KeepTTL: true}},
		"SetRepeatedNX":   {arguments: []string{"SET", "k", "v", "NX", "nx"}, command: command.Set{Key: "k", Value: "v", Condition: Some("NX")}, reply: command.Applied},
		"SetRepeatedXX":   {arguments: []string{"SET", "k", "v", "XX", "xx"}, command: command.Set{Key: "k", Value: "v", Condition: Some("XX")}, reply: command.Applied},
		"SetRepeatedGet":  {arguments: []string{"SET", "k", "v", "GET", "get"}, command: command.Set{Key: "k", Value: "v", Get: true}},
		"SetRepeatedTTL":  {arguments: []string{"SET", "k", "v", "KEEPTTL", "keepttl"}, command: command.Set{Key: "k", Value: "v", KeepTTL: true}},
		"SetRepeatedEx":   {arguments: []string{"SET", "k", "v", "EX", "1", "ex", "3600"}, command: command.Set{Key: "k", Value: "v", Expiry: Some(inAnHour)}},
		"SetRepeatedPx":   {arguments: []string{"SET", "k", "v", "PX", "1", "px", "3600000"}, command: command.Set{Key: "k", Value: "v", Expiry: Some(inAnHour)}},
		"SetRepeatedExAt": {arguments: []string{"SET", "k", "v", "EXAT", "1", "exat", "2"}, command: command.Set{Key: "k", Value: "v", Expiry: Some(command.Expiry{AtMs: Some[int64](2000)})}},
		"SetRepeatedPxAt": {arguments: []string{"SET", "k", "v", "PXAT", "1", "pxat", "2"}, command: command.Set{Key: "k", Value: "v", Expiry: Some(command.Expiry{AtMs: Some[int64](2)})}},
		"SetUnknown":      {arguments: []string{"SET", "k", "v", "SOON"}, command: command.Generic{Name: "SET", Arguments: []string{"k", "v", "SOON"}}},
		"SetBadTime":      {arguments: []string{"SET", "k", "v", "EX", "soon"}, command: command.Generic{Name: "SET", Arguments: []string{"k", "v", "EX", "soon"}}},
		"HSet":            {arguments: []string{"HSET", "h", "b", "2", "a", "1"}, command: command.HSet{Key: "h", Fields: map[string]string{"a": "1", "b": "2"}}, reply: command.Count},
		"HMSet":           {arguments: []string{"HMSET", "h", "a", "1", "b", "2"}, command: command.HSet{Key: "h", Fields: map[string]string{"a": "1", "b": "2"}}, reply: command.Status},
		"Del":             {arguments: []string{"DEL", "b", "a"}, command: command.Del{Keys: []string{"a", "b"}}},
		"Expire":          {arguments: []string{"EXPIRE", "k", "3600", "nx"}, command: command.Expire{Key: "k", Expiry: inAnHour, Condition: Some("NX")}},
		"PExpire":         {arguments: []string{"PEXPIRE", "k", "3600000"}, command: command.Expire{Key: "k", Expiry: inAnHour}},
		"PExpireAt":       {arguments: []string{"PEXPIREAT", "k", "5"}, command: command.Expire{Key: "k", Expiry: command.Expiry{AtMs: Some[int64](5)}}},
		"Generic":         {arguments: []string{"incrby", "counter", "2"}, command: command.Generic{Name: "INCRBY", Arguments: []string{"counter", "2"}}},
		"BinaryArgument":  {arguments: []string{"GET", "\xff\x00"}, command: command.Generic{Name: "GET", Arguments: []string{"\x00/wA="}}},
		"LeadingNul":      {arguments: []string{"GET", "\x00a"}, command: command.Generic{Name: "GET", Arguments: []string{"\x00AGE="}}},
		"OverflowingTime": {arguments: []string{"SETEX", "k", "9223372036854775807", "v"}, command: command.Generic{Name: "SETEX", Arguments: []string{"k", "9223372036854775807", "v"}}},
	} {
		t.Run(name, func(t *testing.T) {
			read, reply := command.Read(arguments(test.arguments...))
			assert.Equal(t, test.command, read)
			assert.Equal(t, test.reply, reply)
		})
	}
}

func TestConflictingSetOptionsRemainGeneric(t *testing.T) {
	for name, options := range map[string][]string{
		"NXThenXX":     {"NX", "XX"},
		"XXThenNX":     {"xx", "nx"},
		"ExThenPx":     {"EX", "1", "PX", "1000"},
		"ExThenExAt":   {"EX", "1", "EXAT", "1"},
		"ExThenPxAt":   {"EX", "1", "PXAT", "1000"},
		"PxThenEx":     {"PX", "1000", "EX", "1"},
		"PxThenExAt":   {"PX", "1000", "EXAT", "1"},
		"PxThenPxAt":   {"PX", "1000", "PXAT", "1000"},
		"ExAtThenEx":   {"EXAT", "1", "EX", "1"},
		"ExAtThenPx":   {"EXAT", "1", "PX", "1000"},
		"ExAtThenPxAt": {"EXAT", "1", "PXAT", "1000"},
		"PxAtThenEx":   {"PXAT", "1000", "EX", "1"},
		"PxAtThenPx":   {"PXAT", "1000", "PX", "1000"},
		"PxAtThenExAt": {"PXAT", "1000", "EXAT", "1"},
		"KeepThenEx":   {"KEEPTTL", "EX", "1"},
		"KeepThenPx":   {"KEEPTTL", "PX", "1000"},
		"KeepThenExAt": {"KEEPTTL", "EXAT", "1"},
		"KeepThenPxAt": {"KEEPTTL", "PXAT", "1000"},
		"ExThenKeep":   {"EX", "1", "KEEPTTL"},
		"PxThenKeep":   {"PX", "1000", "KEEPTTL"},
		"ExAtThenKeep": {"EXAT", "1", "KEEPTTL"},
		"PxAtThenKeep": {"PXAT", "1000", "KEEPTTL"},
	} {
		t.Run(name, func(t *testing.T) {
			words := append([]string{"SET", "k", "v"}, options...)
			read, reply := command.Read(arguments(words...))
			assert.Equal(t, command.Command(command.Generic{Name: "SET", Arguments: words[1:]}), read)
			assert.Equal(t, command.Native, reply)
		})
	}
}

func TestPairingsWriteEachCommandWithItsKind(t *testing.T) {
	set, _ := command.Read(arguments("SETEX", "k", "1", "v"))
	del, _ := command.Read(arguments("DEL", "k"))
	data, err := json.Marshal(command.Pairing{Scope: command.Scope{Socket: "cache", DB: 2}, Transaction: []command.Command{set, del}})
	assert.NoError(t, err)
	assert.Equal(t, `{"socket":"cache","db":2,"transaction":[{"kind":"set","key":"k","value":"v","expire":{"afterMs":1000}},{"kind":"del","keys":["k"]}]}`, string(data))
}

func TestRepliesTranslateBetweenSpellings(t *testing.T) {
	for name, test := range map[string]struct {
		reply    resp.Value
		from, to command.Reply
		expected resp.Value
	}{
		"Same":           {reply: resp.Int(3), from: command.Count, to: command.Count, expected: resp.Int(3)},
		"FlagSet":        {reply: resp.Int(1), from: command.Flag, to: command.Applied, expected: resp.OK()},
		"FlagUnset":      {reply: resp.Int(0), from: command.Flag, to: command.Applied, expected: resp.NilBulk()},
		"AppliedSet":     {reply: resp.OK(), from: command.Applied, to: command.Flag, expected: resp.Int(1)},
		"AppliedUnset":   {reply: resp.NilBulk(), from: command.Applied, to: command.Flag, expected: resp.Int(0)},
		"CountToStatus":  {reply: resp.Int(2), from: command.Count, to: command.Status, expected: resp.OK()},
		"ErrorsUnchange": {reply: resp.Failure("WRONGTYPE"), from: command.Status, to: command.Count, expected: resp.Failure("WRONGTYPE")},
	} {
		t.Run(name, func(t *testing.T) {
			translated, err := command.Translate(test.reply, test.from, test.to)
			assert.NoError(t, err)
			assert.Equal(t, test.expected, translated)
		})
	}
}

func TestStatusCannotAnswerACount(t *testing.T) {
	_, err := command.Translate(resp.OK(), command.Status, command.Count)
	assert.EqualError(t, err, "the reference's reply does not say what the candidate's spelling of the command replies")
}

func TestUnwrapRemovesTheEnvelope(t *testing.T) {
	id := typeid.Must(typeid.New[engine.RequestID]())
	for name, test := range map[string]struct {
		arguments []string
		expected  command.Sent
	}{
		"Plain":     {arguments: []string{"GET", "k"}, expected: command.Sent{Arguments: arguments("GET", "k")}},
		"Wrapped":   {arguments: []string{"spectre.exec", id.String(), "GET", "k"}, expected: command.Sent{Arguments: arguments("GET", "k"), RequestID: Some(id), Wrapped: true}},
		"Malformed": {arguments: []string{"SPECTRE.EXEC", "srid_nonsense", "GET", "k"}, expected: command.Sent{Arguments: arguments("GET", "k"), Wrapped: true}},
		"Empty":     {arguments: []string{"SPECTRE.EXEC", id.String()}, expected: command.Sent{Arguments: arguments("SPECTRE.EXEC", id.String())}},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, test.expected, command.Unwrap(arguments(test.arguments...)), assert.Exclude[Option[error]]())
		})
	}
}

func TestMalformedEnvelopesNeverQuoteTheID(t *testing.T) {
	sent := command.Unwrap(arguments("SPECTRE.EXEC", "srid_secret", "GET", "k"))
	malformed, ok := sent.Malformed.Get()
	assert.True(t, ok)
	assert.EqualError(t, malformed, "command carries a malformed SPECTRE request ID")
}

func TestClassifySaysHowTheProxyTreatsCommands(t *testing.T) {
	for name, test := range map[string]struct {
		arguments   []string
		class       command.Class
		unsupported string
	}{
		"Get":         {arguments: []string{"GET", "k"}, class: command.Paired},
		"Hello":       {arguments: []string{"hello", "3"}, class: command.Connection},
		"ClientName":  {arguments: []string{"CLIENT", "setname", "app"}, class: command.Connection},
		"Tracking":    {arguments: []string{"CLIENT", "TRACKING", "ON"}, class: command.Unsupported, unsupported: "CLIENT TRACKING is not supported"},
		"Multi":       {arguments: []string{"MULTI"}, class: command.Transaction},
		"Watch":       {arguments: []string{"watch", "k"}, class: command.Transaction},
		"Unwatch":     {arguments: []string{"UNWATCH"}, class: command.Transaction},
		"Subscribe":   {arguments: []string{"SUBSCRIBE", "c"}, class: command.Unsupported, unsupported: "SUBSCRIBE is not supported, because its replies are not one for each command"},
		"Blocking":    {arguments: []string{"BLPOP", "q", "0"}, class: command.Unsupported, unsupported: "BLPOP is not supported, because it blocks"},
		"StreamBlock": {arguments: []string{"XREAD", "block", "0", "STREAMS", "s", "$"}, class: command.Unsupported, unsupported: "XREAD is not supported, because it blocks"},
		"StreamRead":  {arguments: []string{"XREAD", "STREAMS", "s", "0"}, class: command.Paired},
	} {
		t.Run(name, func(t *testing.T) {
			class, unsupported := command.Classify(arguments(test.arguments...))
			assert.Equal(t, test.class, class)
			assert.Equal(t, test.unsupported, unsupported)
		})
	}
}

func TestFirstKeysFollowEachCommandsArguments(t *testing.T) {
	for name, test := range map[string]struct {
		arguments []string
		key       Option[string]
	}{
		"Get":           {arguments: []string{"GET", "k"}, key: Some("k")},
		"Set":           {arguments: []string{"SET", "k", "v"}, key: Some("k")},
		"Eval":          {arguments: []string{"EVAL", "return 1", "2", "a", "b"}, key: Some("a")},
		"EvalNoKeys":    {arguments: []string{"EVALSHA", "abc", "0", "x"}},
		"NumKeysFirst":  {arguments: []string{"ZUNION", "2", "a", "b"}, key: Some("a")},
		"Streams":       {arguments: []string{"XREADGROUP", "GROUP", "g", "c", "COUNT", "1", "streams", "s", ">"}, key: Some("s")},
		"Subcommand":    {arguments: []string{"OBJECT", "ENCODING", "k"}, key: Some("k")},
		"Keyless":       {arguments: []string{"SCAN", "0"}},
		"NoArguments":   {arguments: []string{"INCR"}},
		"MissingStream": {arguments: []string{"XREAD", "COUNT", "1"}},
	} {
		t.Run(name, func(t *testing.T) {
			read, _ := command.Read(arguments(test.arguments...))
			assert.Equal(t, test.key, read.FirstKey())
		})
	}
}

func arguments(words ...string) [][]byte {
	read := make([][]byte, len(words))
	for index, word := range words {
		read[index] = []byte(word)
	}
	return read
}
