package session

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/alecthomas/errors"
)

// SettingValue is a compared setting's value. Its JSON is the setting's member of spectre.mysql.Settings.
//
//sumtype:decl
type SettingValue interface {
	json.Marshaler
	// Read returns the value that @@ reads.
	Read() Value
	settingValue()
}

// Flag is a boolean setting's value, which @@ reads as 1 or 0.
type Flag bool

// Integer is an integer setting's value. MySQL's integer settings are unsigned.
type Integer uint64

// Text is the value of a setting of names or free text, such as an enum, character set or locale, as @@ reads it.
type Text string

// Modes are the SQL modes that sql_mode turns on, in the order @@sql_mode lists them.
type Modes []SQLMode

// SQLMode is one SQL mode, in upper case.
type SQLMode string

// SystemTimeZone is the time zone of the server's host.
type SystemTimeZone struct{}

// TimeZoneOffset is a time zone a fixed number of minutes from UTC.
type TimeZoneOffset struct{ Minutes int }

// NamedTimeZone is a time zone from the server's time zone tables, kept as it was given. The server finds
// zones without regard to case, so two that differ only in case are the same zone.
type NamedTimeZone string

// NullSetting is NULL, which only nullable settings hold.
type NullSetting struct{}

func (Flag) settingValue()           {}
func (Integer) settingValue()        {}
func (Text) settingValue()           {}
func (Modes) settingValue()          {}
func (SystemTimeZone) settingValue() {}
func (TimeZoneOffset) settingValue() {}
func (NamedTimeZone) settingValue()  {}
func (NullSetting) settingValue()    {}

// Read returns 1 or 0.
func (v Flag) Read() Value {
	if v {
		return SignedValue(1)
	}
	return SignedValue(0)
}

// Read returns the integer.
func (v Integer) Read() Value { return UnsignedValue(v) }

// Read returns the text.
func (v Text) Read() Value { return settingText(string(v)) }

// Read returns the modes separated by commas.
func (v Modes) Read() Value {
	names := make([]string, len(v))
	for index, mode := range v {
		names[index] = string(mode)
	}
	return settingText(strings.Join(names, ","))
}

// Read returns SYSTEM.
func (SystemTimeZone) Read() Value { return settingText("SYSTEM") }

// Read returns the offset with a sign and two-digit hours, such as +05:30.
func (v TimeZoneOffset) Read() Value {
	sign, minutes := '+', v.Minutes
	if minutes < 0 {
		sign, minutes = '-', -minutes
	}
	return settingText(fmt.Sprintf("%c%02d:%02d", sign, minutes/60, minutes%60))
}

// Read returns the name.
func (v NamedTimeZone) Read() Value { return settingText(string(v)) }

// settingText is text as @@ reads it, in the collation that settings hold their text in.
func settingText(text string) StringValue {
	return StringValue{Value: text, Collation: settingsCollation}
}

// Read returns NULL.
func (NullSetting) Read() Value { return NullValue{} }

// MarshalJSON encodes a boolean.
func (v Flag) MarshalJSON() ([]byte, error) { return errors.WithStack2(json.Marshal(bool(v))) }

// MarshalJSON encodes the integer's digits, which a bigint member reads exactly.
func (v Integer) MarshalJSON() ([]byte, error) { return []byte(strconv.FormatUint(uint64(v), 10)), nil }

// MarshalJSON encodes a string.
func (v Text) MarshalJSON() ([]byte, error) { return errors.WithStack2(json.Marshal(string(v))) }

// MarshalJSON encodes an array of the modes, which is empty rather than null when none is on.
func (v Modes) MarshalJSON() ([]byte, error) {
	if len(v) == 0 {
		return []byte("[]"), nil
	}
	return errors.WithStack2(json.Marshal([]SQLMode(v)))
}

// MarshalJSON encodes a SystemTimeZone.
func (SystemTimeZone) MarshalJSON() ([]byte, error) { return []byte(`{"kind":"system"}`), nil }

// MarshalJSON encodes a TimeZoneOffset.
func (v TimeZoneOffset) MarshalJSON() ([]byte, error) {
	return errors.WithStack2(json.Marshal(struct {
		Kind    string `json:"kind"`
		Minutes int    `json:"minutes"`
	}{Kind: "offset", Minutes: v.Minutes}))
}

// MarshalJSON encodes a NamedTimeZone.
func (v NamedTimeZone) MarshalJSON() ([]byte, error) {
	return errors.WithStack2(json.Marshal(struct {
		Kind string `json:"kind"`
		Name string `json:"name"`
	}{Kind: "named", Name: strings.ToLower(string(v))}))
}

// MarshalJSON encodes null.
func (NullSetting) MarshalJSON() ([]byte, error) { return []byte("null"), nil }
