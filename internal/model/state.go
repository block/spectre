package model

import (
	"bytes"
	"encoding/json"
	"github.com/alecthomas/errors"
	"maps"
	"time"
)

// State is what the mirror of a service environment runs and holds, as its
// latest update reported it.
type State struct {
	Service     string `json:"service"`
	Environment string `json:"environment"`
	// Revision is the commit of the candidate the mirror runs.
	Revision       string `json:"revision"`
	SpectreVersion string `json:"spectre_version"`
	// Uptime is how long the mirror has run. Without quarantines, the candidate
	// has been healthy that long, because quarantine lasts for the process.
	Uptime time.Duration `json:"uptime"`
	// Quarantines holds the quarantine of each direction whose proxy has one.
	Quarantines map[Direction]Quarantine `json:"quarantines,omitempty"`
	Calls       Calls                    `json:"calls,omitzero"`
	Requests    Requests                 `json:"requests,omitzero"`
	// Run identifies a process across reporting-stream reconnects.
	Run string `json:"run,omitzero"`
}

func (State) update() {}

// Quarantined returns the state with the quarantine of the proxy in direction.
func (s State) Quarantined(direction Direction, quarantine Quarantine) State {
	quarantines := make(map[Direction]Quarantine, len(s.Quarantines)+1)
	maps.Copy(quarantines, s.Quarantines)
	quarantines[direction] = quarantine
	s.Quarantines = quarantines
	return s
}

// Divergences returns each quarantine as a recorded divergence, ingress first.
func (s State) Divergences() []Divergence {
	divergences := make([]Divergence, 0, len(s.Quarantines))
	for _, direction := range []Direction{Ingress, Egress} {
		if quarantine, ok := s.Quarantines[direction]; ok {
			divergences = append(divergences, Divergence{
				Service: s.Service, Environment: s.Environment, Revision: s.Revision,
				Direction: direction, Quarantine: quarantine,
			})
		}
	}
	return divergences
}

// UnmarshalJSON retains strict decoding when a state is held in an Option.
func (s *State) UnmarshalJSON(data []byte) error {
	type plain State
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return errors.Wrap(decoder.Decode((*plain)(s)), "decode state")
}
