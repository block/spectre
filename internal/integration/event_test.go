//go:build integration

package integration_test

import (
	"testing"

	"github.com/alecthomas/assert/v2"

	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/integration/it"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/event/script"
)

const eventSchema = `
	declare module "jobs" {
		export interface Args { invoice_id: number }
		export interface Job { invoiceId: number }
		export interface Sent { ok: boolean }
		export interface Delivered { delivered: boolean }
	}
`

const eventScript = `
	import { egress, ingress } from "spectre";
	import type { Args, Delivered, Job, Sent } from "jobs";

	ingress.event("SendInvoice").pairs("jobs/send-invoice")
		.payload<Args, Job>((args) => ({ invoiceId: args.invoice_id }))
		.map<Sent, Delivered>((result, side) => side === "reference" ? { delivered: result.ok } : result);
	ingress.event("SendInvoice").match<Delivered>();
	ingress.event("Cleanup").ignore();

	egress.event("SendInvoice").pairs("jobs/send-invoice")
		.map<Args, Job>((args, side) => side === "reference" ? { invoiceId: args.invoice_id } : args);
	egress.event("SendInvoice").match<Job>();
	egress.event("Audit").optional().ignore();
	egress.event("Receipt").compare<Job>((reference, candidate) => reference.invoiceId === candidate.invoiceId);
`

func eventMirror(t *testing.T) *it.Mirror {
	t.Helper()
	return it.Start(t, it.Schema(eventSchema), it.Scripts(eventScript), it.Events(), it.Reference(idleService), it.Candidate(idleService))
}

func TestEventRunResultsCompareAfterMapping(t *testing.T) {
	m := eventMirror(t)
	runs := m.Events().Receive()
	id := m.Events().Start("SendInvoice", `{"invoice_id":7}`)
	run := it.NextRun(t, runs)
	m.Events().Result(model.Reference, id, `{"ok":true}`)
	m.Events().Result(model.Candidate, id, `{"delivered":false}`)

	assert.Equal(t, "jobs/send-invoice", run.Type)
	m.ExpectQuarantine(model.QuarantineReason{
		Kind:        model.QuarantineDivergent,
		Traffic:     Some(model.Traffic{Direction: model.Ingress, Protocol: script.Protocol, Route: "SendInvoice"}),
		Differences: []model.Difference{{Path: "$.delivered", Change: model.ChangeChanged, Count: 1}},
	})
}

func TestEventTriggersPairByTheirRules(t *testing.T) {
	m := eventMirror(t)
	runs := m.Events().Receive()
	id := m.Events().Start("Cleanup", `{}`)
	it.NextRun(t, runs)
	m.Events().Trigger(model.Reference, "SendInvoice", `{"invoice_id":7}`, id)
	m.Events().Trigger(model.Candidate, "jobs/send-invoice", `{"invoiceId":7}`, id)
	m.Events().Trigger(model.Reference, "Audit", `{"invoice_id":7}`, id)
	m.Events().Trigger(model.Reference, "Receipt", `{"invoiceId":7}`, id)
	m.Events().Trigger(model.Candidate, "Receipt", `{"invoiceId":8}`, id)

	m.ExpectQuarantine(model.QuarantineReason{
		Kind:    model.QuarantineDivergent,
		Traffic: Some(model.Traffic{Direction: model.Egress, Protocol: script.Protocol, Route: "Receipt"}),
		Detail:  "the candidate's trigger differs from the reference's",
	})
}
