package command

import (
	"strings"

	. "github.com/alecthomas/types/optional"
)

// setOptions keeps the expiry spelling until validation, even when two spellings mean the same time.
type setOptions struct {
	command    Set
	expiryMode Option[string]
}

func newSetOptions(read Set) *setOptions {
	return &setOptions{command: read}
}

func (s *setOptions) read(options [][]byte) (Set, bool) {
	for index := 0; index < len(options); index++ {
		option := strings.ToUpper(string(options[index]))
		switch option {
		case "EX", "PX", "EXAT", "PXAT":
			index++
			if index >= len(options) {
				return s.command, false
			}
			if !s.expire(option, options[index]) {
				return s.command, false
			}
		default:
			if !s.flag(option) {
				return s.command, false
			}
		}
	}
	return s.command, true
}

func (s *setOptions) flag(option string) bool {
	switch option {
	case "NX", "XX":
		if previous, present := s.command.Condition.Get(); present && previous != option {
			return false
		}
		s.command.Condition = Some(option)
	case "GET":
		s.command.Get = true
	case "KEEPTTL":
		if s.command.Expiry.Ok() {
			return false
		}
		s.command.KeepTTL = true
	default:
		return false
	}
	return true
}

func (s *setOptions) expire(mode string, value []byte) bool {
	if s.command.KeepTTL {
		return false
	}
	if previous, present := s.expiryMode.Get(); present && previous != mode {
		return false
	}
	expiry, ok := readExpiry(mode, value)
	if !ok {
		return false
	}
	s.expiryMode, s.command.Expiry = Some(mode), Some(expiry)
	return true
}
