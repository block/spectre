package http

import (
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"

	"github.com/block/spectre/internal/protocols"
)

func TestConfigValidate(t *testing.T) {
	for name, test := range map[string]struct {
		change func(config *Config)
		err    string
	}{
		"Default":          {change: func(*Config) {}},
		"NoStartupTimeout": {change: func(config *Config) { config.CandidateStartupTimeout = 0 }, err: "candidate startup timeout must be positive"},
	} {
		t.Run(name, func(t *testing.T) {
			config := NewConfig()
			test.change(&config)
			err := config.Validate()
			if test.err == "" {
				assert.NoError(t, err)
				return
			}
			assert.EqualError(t, err, test.err)
		})
	}
}

func TestEgressConfig(t *testing.T) {
	for name, test := range map[string]struct {
		target       protocols.Target
		destinations map[string]string
	}{
		"Address": {
			target:       protocols.Target{Address: "http+unix:@egress.sock"},
			destinations: map[string]string{"*": "http+unix:@egress.sock"},
		},
		"Hosts": {
			target:       protocols.Target{Hosts: map[string]string{"b.example": "http://b", "a.example": "http://a"}},
			destinations: map[string]string{"b.example": "http://b", "a.example": "http://a"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			config := NewConfig()
			config.Descriptors.DescriptorsDir = "descriptors"
			socket := protocols.Socket{
				Policy:    protocols.Pair,
				Protocol:  "http",
				Reference: "unix:/sockets/egress-reference.sock",
				Candidate: "unix:/sockets/egress-candidate.sock",
				Target:    test.target,
			}
			expected := NewEgressConfig()
			expected.ReferenceListen = "unix:/sockets/egress-reference.sock"
			expected.CandidateListen = "unix:/sockets/egress-candidate.sock"
			expected.Destinations = test.destinations
			expected.Descriptors = config.Descriptors
			assert.Equal(t, expected, config.egressConfig(socket))
		})
	}
}

func TestIngressConfig(t *testing.T) {
	config := NewConfig()
	config.Reflection = false
	config.CandidateStartupTimeout = time.Minute
	config.Descriptors.DescriptorsDir = "descriptors"
	expected := NewIngressConfig()
	expected.Listen = "127.0.0.1:50050"
	expected.Reference = "h2c+unix:/sockets/reference.sock"
	expected.Candidate = "http+unix:/sockets/candidate.sock"
	expected.Reflection = false
	expected.CandidateStartupTimeout = time.Minute
	expected.Descriptors = config.Descriptors
	ingress := protocols.Ingress{
		Protocol:  "http",
		Listen:    "127.0.0.1:50050",
		Reference: "h2c+unix:/sockets/reference.sock",
		Candidate: "http+unix:/sockets/candidate.sock",
	}
	assert.Equal(t, expected, config.ingressConfig(ingress))
}
