// Package rules is the script rules that every protocol declares its traffic with. A rule selects
// traffic and ends with one action: map, match, compare, ignore, or a replacement. Rules apply in
// declaration order: a map rule passes its result on, and the first other rule that selects the
// traffic decides. Traffic that no rule decides behaves as a match rule.
//
// A protocol says what its selectors and payloads are, and how compare tolerates differences;
// this package defines the rule objects that scripts call, runs the rules' functions, and resolves
// traffic by the rules.
package rules

import (
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/schema"
)

// Rule says what happens to the traffic that its selector selects.
type Rule[S any] struct {
	Selector S
	// Optional lets the candidate leave out the reference's traffic that the rule selects.
	Optional bool
	Action   Action
}

// Declared are a protocol's rules in declaration order, with the replacements' sources and targets
// after them as match rules, and the tolerances that compare rules index.
type Declared[S, T any] struct {
	Rules      []Rule[S]
	Tolerances []T
}

// Action is what a rule does with the traffic it selects. Types are the type names that a typed
// protocol's method was called with, in order.
//
//sumtype:decl
type Action interface {
	action()
}

// ActionMap maps each side's payload with the map function at Callback, then applies the later
// rules to the result.
type ActionMap struct {
	Types    []schema.TypeRef
	Callback int
}

// ActionMatch pairs and compares traffic by its payload, or by what the normalise function at
// Normalise returns for it.
type ActionMatch struct {
	Types     []schema.TypeRef
	Normalise Option[int]
}

// ActionCompare pairs traffic by its selector, then checks the paired payloads with the compare
// function at Callback, or by the tolerance at Tolerance. Neither checks the payloads are equal.
type ActionCompare struct {
	Types     []schema.TypeRef
	Callback  Option[int]
	Tolerance Option[int]
}

// ActionIgnore never pairs or compares the traffic.
type ActionIgnore struct{}

// ActionCombine answers the candidate's traffic from the reference's traffic of Sources, which the
// using function at Callback claims. Types and UsingTypes are the type names of replaces and using.
type ActionCombine struct {
	Types      []schema.TypeRef
	UsingTypes []schema.TypeRef
	Callback   int
	Sources    []string
}

// ActionSplit splits the reference's reply into replies to the candidate's traffic of Targets, which
// the using function at Callback offers. Types and UsingTypes are the type names of replacedBy and using.
type ActionSplit struct {
	Types      []schema.TypeRef
	UsingTypes []schema.TypeRef
	Callback   int
	Targets    []string
}

func (ActionMap) action()     {}
func (ActionMatch) action()   {}
func (ActionCompare) action() {}
func (ActionIgnore) action()  {}
func (ActionCombine) action() {}
func (ActionSplit) action()   {}
