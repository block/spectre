package authz

import (
	"strings"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
)

// certificate is one element of an X-Forwarded-Client-Cert header: the client
// certificate that one proxy saw. Empty values count as absent.
type certificate struct {
	By      Option[string]
	Hash    Option[string]
	Subject Option[string]
	URI     Option[string]
	DNS     []string
}

// set records one pair. DNS may repeat, because a certificate can name several hosts.
func (c *certificate) set(key, value string) {
	present := Some(value)
	if value == "" {
		present = None[string]()
	}
	switch key {
	case "by":
		c.By = present
	case "hash":
		c.Hash = present
	case "subject":
		c.Subject = present
	case "uri":
		c.URI = present
	case "dns":
		if value != "" {
			c.DNS = append(c.DNS, value)
		}
	}
}

// parseXFCC parses X-Forwarded-Client-Cert values, joined as one list, into one
// certificate per element, oldest first. See xfccParser for what it rejects.
func parseXFCC(values []string) ([]certificate, error) {
	if len(values) == 0 {
		return []certificate{}, nil
	}
	return newXFCCParser(strings.Join(values, ",")).certificates()
}

// xfccParser reads the format Envoy documents. It rejects anything malformed,
// so that a forged prefix cannot change how the elements after it are read.
type xfccParser struct {
	header string
	next   int
}

func newXFCCParser(header string) *xfccParser {
	return &xfccParser{header: header}
}

// certificates reads every element of a non-empty header.
func (p *xfccParser) certificates() ([]certificate, error) {
	certificates := []certificate{}
	for {
		parsed, err := p.element()
		if err != nil {
			return nil, errors.Wrapf(err, "X-Forwarded-Client-Cert element %d", len(certificates)+1)
		}
		certificates = append(certificates, parsed)
		if p.done() {
			return certificates, nil
		}
		p.next++ // Skip the comma.
	}
}

func (p *xfccParser) done() bool {
	return p.next >= len(p.header)
}

// element reads pairs up to the next comma outside quotes. Keys are case-insensitive;
// unknown ones, such as Cert and Chain, are skipped, and only DNS may repeat.
func (p *xfccParser) element() (certificate, error) {
	parsed := certificate{}
	seen := map[string]bool{}
	for {
		key, value, err := p.pair()
		if err != nil {
			return certificate{}, err
		}
		key = strings.ToLower(key)
		if seen[key] && key != "dns" {
			return certificate{}, errors.Errorf("%s is repeated", key)
		}
		seen[key] = true
		parsed.set(key, value)
		if p.done() || p.header[p.next] == ',' {
			return parsed, nil
		}
		p.next++ // Skip the semicolon.
	}
}

// pair reads one key=value pair, leaving next at the separator after it.
func (p *xfccParser) pair() (key, value string, err error) {
	equals := strings.IndexAny(p.header[p.next:], "=;,")
	if equals < 0 || p.header[p.next+equals] != '=' {
		return "", "", errors.Errorf("pair at offset %d has no value", p.next)
	}
	key = strings.TrimSpace(p.header[p.next : p.next+equals])
	if key == "" {
		return "", "", errors.Errorf("pair at offset %d has no key", p.next)
	}
	p.next += equals + 1
	p.skipSpaces()
	if !p.done() && p.header[p.next] == '"' {
		value, err = p.quoted()
	} else {
		value, err = p.unquoted()
	}
	if err != nil {
		return "", "", errors.Wrapf(err, "value of %s", key)
	}
	return key, value, nil
}

// quoted reads a double-quoted value. Envoy escapes only double quotes, as \",
// so any other backslash belongs to the value, as in a subject's "\,".
func (p *xfccParser) quoted() (string, error) {
	start := p.next
	p.next++ // Skip the opening quote.
	var value strings.Builder
	for !p.done() {
		char := p.header[p.next]
		switch {
		case char == '\\' && p.next+1 < len(p.header) && p.header[p.next+1] == '"':
			value.WriteByte('"')
			p.next += 2
		case char == '"':
			p.next++
			p.skipSpaces()
			if !p.done() && p.header[p.next] != ';' && p.header[p.next] != ',' {
				return "", errors.Errorf("text follows the value quoted at offset %d", start)
			}
			return value.String(), nil
		default:
			value.WriteByte(char)
			p.next++
		}
	}
	return "", errors.Errorf("quote at offset %d is never closed", start)
}

// unquoted reads a value up to the next separator. A quote may only open a value.
func (p *xfccParser) unquoted() (string, error) {
	end := strings.IndexAny(p.header[p.next:], ";,")
	if end < 0 {
		end = len(p.header) - p.next
	}
	value := p.header[p.next : p.next+end]
	if strings.ContainsAny(value, `="`) {
		return "", errors.Errorf("unquoted value at offset %d contains = or \"", p.next)
	}
	p.next += end
	return strings.TrimSpace(value), nil
}

func (p *xfccParser) skipSpaces() {
	for !p.done() && p.header[p.next] == ' ' {
		p.next++
	}
}
