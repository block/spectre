package model

import (
	"bytes"
	"encoding/json"
	"time"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
)

// State is what the mirror of a service environment runs and holds, as its
// latest update reported it.
type State struct {
	Service     string `json:"service"`
	Environment string `json:"environment"`
	// Revision is the commit of the candidate the mirror runs.
	Revision       string `json:"revision"`
	SpectreVersion string `json:"spectre_version"`
	// Uptime is how long the mirror has run. Without a quarantine, the candidate
	// has been healthy that long, because quarantine lasts for the process.
	Uptime     time.Duration      `json:"uptime"`
	Quarantine Option[Quarantine] `json:"quarantine,omitzero"`
	Calls      Calls              `json:"calls,omitzero"`
	Requests   Requests           `json:"requests,omitzero"`
	// Run identifies a process across reporting-stream reconnects.
	Run string `json:"run,omitzero"`
}

func (State) update() {}

// Quarantined returns the state with the mirror's quarantine.
func (s State) Quarantined(quarantine Quarantine) State {
	s.Quarantine = Some(quarantine)
	return s
}

// Divergence returns the quarantine as a recorded divergence, if the state has one.
func (s State) Divergence() Option[Divergence] {
	quarantine, ok := s.Quarantine.Get()
	if !ok {
		return None[Divergence]()
	}
	return Some(Divergence{Service: s.Service, Environment: s.Environment, Revision: s.Revision, Quarantine: quarantine})
}

// UnmarshalJSON retains strict decoding when a state is held in an Option.
func (s *State) UnmarshalJSON(data []byte) error {
	type plain State
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return errors.Wrap(decoder.Decode((*plain)(s)), "decode state")
}
