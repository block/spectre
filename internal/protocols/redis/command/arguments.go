package command

import (
	"bytes"
	"encoding/base64"
	"unicode/utf8"

	"github.com/alecthomas/errors"
)

// Arguments restores the wire bytes of a command's name and script-visible arguments.
func Arguments(name string, arguments []string) ([][]byte, error) {
	built := make([][]byte, 1, len(arguments)+1)
	built[0] = []byte(name)
	for _, argument := range arguments {
		decoded, err := argumentBytes(argument)
		if err != nil {
			return nil, err
		}
		built = append(built, decoded)
	}
	return built, nil
}

func argumentBytes(argument string) ([]byte, error) {
	if len(argument) == 0 || argument[0] != 0 {
		return []byte(argument), nil
	}
	decoded, err := base64.StdEncoding.DecodeString(argument[1:])
	return decoded, errors.Wrap(err, "decode binary Redis argument")
}

func texts(args [][]byte) []string {
	read := make([]string, len(args))
	for index, arg := range args {
		read[index] = text(arg)
	}
	return read
}

// text escapes binary arguments and leading NULs so no two wire arguments read alike.
func text(arg []byte) string {
	if !utf8.Valid(arg) || bytes.HasPrefix(arg, []byte{0}) {
		return "\x00" + base64.StdEncoding.EncodeToString(arg)
	}
	return string(arg)
}
