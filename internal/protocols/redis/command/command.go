// Package command reads Redis commands into the form that both sides pair by.
//
// Spellings of one operation, such as SETEX and SET with EX, read as the same command, so a
// candidate that writes them differently still pairs. Reply translates a reply between spellings.
package command

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
)

// Command is a paired command in the form both sides pair by.
//
//sumtype:decl
type Command interface {
	// CommandName is the command's name in upper case, the same for each of its spellings.
	CommandName() string
	// FirstKey is the first key the command names, which rules' key patterns match.
	FirstKey() Option[string]
	command()
}

// Expiry is when a key expires: after a time, or at one.
type Expiry struct {
	AfterMs Option[int64] `json:"afterMs,omitzero"`
	AtMs    Option[int64] `json:"atMs,omitzero"`
}

// Set is SET, SETEX, PSETEX or SETNX.
type Set struct {
	Key       string         `json:"key"`
	Value     string         `json:"value"`
	Expiry    Option[Expiry] `json:"expire,omitzero"`
	KeepTTL   bool           `json:"keepTTL,omitzero"`
	Condition Option[string] `json:"condition,omitzero"`
	Get       bool           `json:"get,omitzero"`
}

// HSet is HSET or HMSET.
type HSet struct {
	Key    string            `json:"key"`
	Fields map[string]string `json:"fields"`
}

// Del is DEL, with its keys sorted, as their order does not change what it does.
type Del struct {
	Keys []string `json:"keys"`
}

// expireCommand is the name an Expire reads under.
const expireCommand = "EXPIRE"

// Expire is EXPIRE, PEXPIRE, EXPIREAT or PEXPIREAT.
type Expire struct {
	Key       string         `json:"key"`
	Expiry    Expiry         `json:"expiry"`
	Condition Option[string] `json:"condition,omitzero"`
}

// Generic is any other command, with its arguments as sent.
type Generic struct {
	Name      string   `json:"name"`
	Arguments []string `json:"arguments"`
}

// CommandName is SET.
func (Set) CommandName() string { return "SET" }

// CommandName is HSET.
func (HSet) CommandName() string { return "HSET" }

// CommandName is DEL.
func (Del) CommandName() string { return "DEL" }

// CommandName is EXPIRE.
func (Expire) CommandName() string { return expireCommand }

// CommandName is the name the command was sent with.
func (g Generic) CommandName() string { return g.Name }

// FirstKey is the key set.
func (s Set) FirstKey() Option[string] { return Some(s.Key) }

// FirstKey is the hash's key.
func (h HSet) FirstKey() Option[string] { return Some(h.Key) }

// FirstKey is the key whose expiry is set.
func (e Expire) FirstKey() Option[string] { return Some(e.Key) }

// FirstKey is the first of the sorted keys.
func (d Del) FirstKey() Option[string] {
	if len(d.Keys) == 0 {
		return None[string]()
	}
	return Some(d.Keys[0])
}

// FirstKey is the first argument, which names the key of most commands.
func (g Generic) FirstKey() Option[string] {
	if len(g.Arguments) == 0 {
		return None[string]()
	}
	return Some(g.Arguments[0])
}

func (Set) command()     {}
func (HSet) command()    {}
func (Del) command()     {}
func (Expire) command()  {}
func (Generic) command() {}

// MarshalJSON writes the command with its kind, which tells the members of the payload type apart.
func (s Set) MarshalJSON() ([]byte, error) {
	type plain Set
	return withKind("set", plain(s))
}

// MarshalJSON writes the command with its kind.
func (h HSet) MarshalJSON() ([]byte, error) {
	type plain HSet
	return withKind("hset", plain(h))
}

// MarshalJSON writes the command with its kind.
func (d Del) MarshalJSON() ([]byte, error) {
	type plain Del
	return withKind("del", plain(d))
}

// MarshalJSON writes the command with its kind.
func (e Expire) MarshalJSON() ([]byte, error) {
	type plain Expire
	return withKind("expire", plain(e))
}

// MarshalJSON writes the command with its kind.
func (g Generic) MarshalJSON() ([]byte, error) {
	type plain Generic
	return withKind("generic", plain(g))
}

// withKind writes a command's fields and its kind as one object. Every command has a field.
func withKind[T any](kind string, fields T) ([]byte, error) {
	data, err := json.Marshal(fields)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	return append([]byte(`{"kind":"`+kind+`",`), data[1:]...), nil
}

// Read returns the paired form of a command, and the shape of the reply its spelling gets.
// A spelling the proxy cannot read is a generic command, which pairs only with the same text.
func Read(arguments [][]byte) (Command, Reply) {
	name := Name(arguments)
	args := arguments[1:]
	var (
		read  Option[Command]
		reply = Native
	)
	switch name {
	case "SET":
		read, reply = readSet(args)
	case "SETEX", "PSETEX":
		read = readSetEx(args, unitOf(name, "PSETEX"))
	case "SETNX":
		read, reply = readSetNX(args), Flag
	case "HSET", "HMSET":
		read, reply = readHSet(args), replyOfHSet(name)
	case "DEL":
		read = readDel(args)
	case expireCommand, "PEXPIRE", "EXPIREAT", "PEXPIREAT":
		read = readExpire(name, args)
	}
	if command, ok := read.Get(); ok {
		return command, reply
	}
	return Generic{Name: name, Arguments: texts(args)}, Native
}

// readSet reads SET key value [NX|XX] [GET] [EX s|PX ms|EXAT s|PXAT ms|KEEPTTL].
func readSet(args [][]byte) (Option[Command], Reply) {
	if len(args) < 2 {
		return None[Command](), Native
	}
	set, ok := readSetOptions(Set{Key: text(args[0]), Value: text(args[1])}, args[2:])
	if !ok {
		return None[Command](), Native
	}
	if set.Condition.Ok() && !set.Get {
		return Some[Command](set), Applied
	}
	return Some[Command](set), Native
}

// readSetOptions reads SET's options into set.
func readSetOptions(set Set, options [][]byte) (Set, bool) {
	for index := 0; index < len(options); index++ {
		option := strings.ToUpper(string(options[index]))
		switch option {
		case "NX", "XX":
			set.Condition = Some(option)
		case "GET":
			set.Get = true
		case "KEEPTTL":
			set.KeepTTL = true
		case "EX", "PX", "EXAT", "PXAT":
			index++
			expiry, ok := optionExpiry(option, options, index)
			if !ok {
				return set, false
			}
			set.Expiry = Some(expiry)
		default:
			return set, false
		}
	}
	return set, true
}

// optionExpiry reads the time at index that follows an expiry option.
func optionExpiry(option string, options [][]byte, index int) (Expiry, bool) {
	if index >= len(options) {
		return Expiry{}, false
	}
	return readExpiry(option, options[index])
}

// readSetEx reads SETEX key seconds value, or PSETEX key milliseconds value.
func readSetEx(args [][]byte, unit int64) Option[Command] {
	if len(args) != 3 {
		return None[Command]()
	}
	after, ok := milliseconds(args[1], unit)
	if !ok {
		return None[Command]()
	}
	return Some[Command](Set{Key: text(args[0]), Value: text(args[2]), Expiry: Some(Expiry{AfterMs: Some(after)})})
}

// readSetNX reads SETNX key value.
func readSetNX(args [][]byte) Option[Command] {
	if len(args) != 2 {
		return None[Command]()
	}
	return Some[Command](Set{Key: text(args[0]), Value: text(args[1]), Condition: Some("NX")})
}

// readHSet reads HSET or HMSET key field value [field value ...].
func readHSet(args [][]byte) Option[Command] {
	if len(args) < 3 || len(args)%2 != 1 {
		return None[Command]()
	}
	fields := map[string]string{}
	for index := 1; index < len(args); index += 2 {
		fields[text(args[index])] = text(args[index+1])
	}
	return Some[Command](HSet{Key: text(args[0]), Fields: fields})
}

// readDel reads DEL key [key ...].
func readDel(args [][]byte) Option[Command] {
	if len(args) == 0 {
		return None[Command]()
	}
	keys := texts(args)
	slices.Sort(keys)
	return Some[Command](Del{Keys: keys})
}

// readExpire reads EXPIRE, PEXPIRE, EXPIREAT or PEXPIREAT key time [NX|XX|GT|LT].
func readExpire(name string, args [][]byte) Option[Command] {
	if len(args) != 2 && len(args) != 3 {
		return None[Command]()
	}
	option := map[string]string{expireCommand: "EX", "PEXPIRE": "PX", "EXPIREAT": "EXAT", "PEXPIREAT": "PXAT"}[name]
	expiry, ok := readExpiry(option, args[1])
	if !ok {
		return None[Command]()
	}
	expire := Expire{Key: text(args[0]), Expiry: expiry}
	if len(args) == 3 {
		condition := strings.ToUpper(string(args[2]))
		if !slices.Contains([]string{"NX", "XX", "GT", "LT"}, condition) {
			return None[Command]()
		}
		expire.Condition = Some(condition)
	}
	return Some[Command](expire)
}

// readExpiry reads the time of an expiry option: EX, PX, EXAT or PXAT.
func readExpiry(option string, value []byte) (Expiry, bool) {
	unit := unitOf(option, "PX", "PXAT")
	ms, ok := milliseconds(value, unit)
	if !ok {
		return Expiry{}, false
	}
	if strings.HasSuffix(option, "AT") {
		return Expiry{AtMs: Some(ms)}, true
	}
	return Expiry{AfterMs: Some(ms)}, true
}

// unitOf is the milliseconds in a unit of name's time: 1 if it is one of the millisecond spellings, else 1000.
func unitOf(name string, millisecondSpellings ...string) int64 {
	if slices.Contains(millisecondSpellings, name) {
		return 1
	}
	return 1000
}

// milliseconds reads an integer time in units of unit milliseconds.
func milliseconds(value []byte, unit int64) (int64, bool) {
	number, err := strconv.ParseInt(string(value), 10, 64)
	if err != nil {
		return 0, false
	}
	if number > math.MaxInt64/unit || number < math.MinInt64/unit {
		return 0, false
	}
	return number * unit, true
}

// replyOfHSet is the reply shape of HSET or HMSET.
func replyOfHSet(name string) Reply {
	if name == "HMSET" {
		return Status
	}
	return Count
}

func texts(args [][]byte) []string {
	read := make([]string, len(args))
	for index, arg := range args {
		read[index] = text(arg)
	}
	return read
}

// text is an argument as scripts see it: its text, or a NUL then its base64 when it is not
// UTF-8 or itself starts with a NUL, so no two arguments read alike.
func text(arg []byte) string {
	if !utf8.Valid(arg) || bytes.HasPrefix(arg, []byte{0}) {
		return "\x00" + base64.StdEncoding.EncodeToString(arg)
	}
	return string(arg)
}
