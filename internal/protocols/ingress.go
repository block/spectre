package protocols

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/model"
)

// Ingress is where clients reach a mirrored service, from an [ingress.<name>] table of the
// config file. The proxy listens for them and sends their traffic on to both services.
type Ingress struct {
	// Protocol is the protocol of the clients' traffic.
	Protocol model.Protocol `json:"protocol"`
	// Listen is the address clients connect to: host:port or unix:<path|@abstract>.
	Listen string `json:"listen"`
	// Reference and Candidate are the URLs of the two services.
	Reference string `json:"reference"`
	Candidate string `json:"candidate"`
}

// UnmarshalJSON decodes an ingress's table, rejecting keys it does not know.
func (i *Ingress) UnmarshalJSON(data []byte) error {
	type fields Ingress
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var decoded fields
	if err := decoder.Decode(&decoded); err != nil {
		return errors.Wrap(err, "decode ingress")
	}
	*i = Ingress(decoded)
	return nil
}

// check checks that the ingress has every key.
func (i Ingress) check() error {
	for _, key := range []struct{ name, value string }{
		{"protocol", string(i.Protocol)}, {"listen", i.Listen}, {"reference", i.Reference}, {"candidate", i.Candidate},
	} {
		if key.value == "" {
			return errors.Errorf("needs a %s", key.name)
		}
	}
	return nil
}

// IngressListener names the listener of the ingress called name.
func IngressListener(name string) string {
	return "ingress/" + name
}

// NamedIngress is an ingress with the name its listener is named after.
type NamedIngress struct {
	Name    string
	Ingress Ingress
}

// OnlyIngress returns a provider's ingress, for a provider that serves at most one.
// More than one is an error.
func OnlyIngress(ingresses map[string]Ingress) (Option[NamedIngress], error) {
	name, ingress, found, err := only("ingress", ingresses)
	if err != nil || !found {
		return None[NamedIngress](), err
	}
	return Some(NamedIngress{Name: name, Ingress: ingress}), nil
}

// ingresses is a Kong plugin that parses the [ingress.<name>] tables of the config file.
type ingresses struct {
	Ingresses map[string]Ingress `name:"ingress" placeholder:"NAME" help:"Where clients reach the mirrored service, by name. Set each as an [ingress.<name>] table in the --config file, with its protocol, listen address, and reference and candidate URLs."`
}

// validate checks that each ingress has every key, and a protocol that serves ingress.
func (i ingresses) validate(servesIngress func(protocol model.Protocol) bool) error {
	for _, name := range slices.Sorted(maps.Keys(i.Ingresses)) {
		ingress := i.Ingresses[name]
		if err := ingress.check(); err != nil {
			return errors.Wrapf(err, "ingress %s", name)
		}
		if !servesIngress(ingress.Protocol) {
			return errors.Errorf("ingress %s has protocol %s, which serves no ingress", name, ingress.Protocol)
		}
	}
	return nil
}

// served returns the ingresses of protocol by name.
func (i ingresses) served(protocol model.Protocol) map[string]Ingress {
	served := map[string]Ingress{}
	for name, ingress := range i.Ingresses {
		if ingress.Protocol == protocol {
			served[name] = ingress
		}
	}
	return served
}

// listens names the listeners of protocol's ingresses, in name order.
func (i ingresses) listens(protocol model.Protocol) []Listen {
	listens := []Listen{}
	served := i.served(protocol)
	for _, name := range slices.Sorted(maps.Keys(served)) {
		listens = append(listens, Listen{Name: IngressListener(name), Address: served[name].Listen, Transport: Stream})
	}
	return listens
}
