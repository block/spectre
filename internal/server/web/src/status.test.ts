import { create } from "@bufbuild/protobuf";
import { DurationSchema, TimestampSchema } from "@bufbuild/protobuf/wkt";
import { describe, expect, test } from "vitest";

import {
  CallTotalSchema,
  Difference_Change,
  DifferenceSchema,
  Direction,
  DivergenceSchema,
  JSONType,
  ListDivergencesResponseSchema,
  Quarantine_Kind,
  QuarantineSchema,
  StateSchema,
} from "./gen/spectre/v1/spectre_pb";
import {
  differenceLine,
  earlierDivergences,
  environments,
  health,
  mirrorRequests,
  summary,
  uptime,
  utc,
} from "./status";

const since = { seconds: 1_790_000_000n, nanos: 0 };
const ingress = create(QuarantineSchema, {
  direction: Direction.INGRESS,
  kind: Quarantine_Kind.DIVERGENT,
  since,
  traffic: { direction: Direction.INGRESS, protocol: "http", route: "GET /v1/users" },
});

describe("environments", () => {
  test("groups states, divergences and totals by service environment, in order", () => {
    const production = create(StateSchema, { service: "users", environment: "production", quarantines: [ingress] });
    const divergence = create(DivergenceSchema, { service: "users", environment: "production", quarantine: ingress });
    const staging = create(CallTotalSchema, { service: "users", environment: "staging" });
    const orders = create(StateSchema, { service: "orders", environment: "production" });
    const snapshot = create(ListDivergencesResponseSchema, {
      states: [production, orders],
      divergences: [divergence],
      callTotals: [staging],
    });
    expect(environments(snapshot)).toEqual([
      { service: "orders", environment: "production", state: orders, divergences: [] },
      { service: "users", environment: "production", state: production, divergences: [divergence] },
      { service: "users", environment: "staging", divergences: [], total: staging },
    ]);
  });
});

describe("health", () => {
  test.each([
    { name: "healthy", state: create(StateSchema), expected: "healthy" },
    { name: "quarantined", state: create(StateSchema, { quarantines: [ingress] }), expected: "quarantined" },
    { name: "not reporting", state: undefined, expected: "not-reporting" },
  ])("$name", ({ state, expected }) => {
    expect(health({ service: "users", environment: "production", state, divergences: [] })).toBe(expected);
  });
});

test("earlierDivergences leaves out the reporting mirror's own quarantines", () => {
  const current = create(DivergenceSchema, { revision: "abc123", quarantine: ingress });
  const earlier = create(DivergenceSchema, {
    revision: "def456",
    quarantine: { ...ingress, since: create(TimestampSchema, { seconds: since.seconds - 60n }) },
  });
  const state = create(StateSchema, { quarantines: [ingress] });
  expect(
    earlierDivergences({ service: "users", environment: "production", state, divergences: [current, earlier] }),
  ).toEqual([earlier]);
});

test.each([
  {
    name: "Changed",
    difference: { path: "$.name", change: Difference_Change.CHANGED, count: 1 },
    expected: "~ $.name",
  },
  {
    name: "Missing",
    difference: { path: "$.emails[*]", change: Difference_Change.MISSING, count: 2 },
    expected: "- $.emails[*] ×2",
  },
  {
    name: "Retyped",
    difference: {
      path: "$.owner",
      change: Difference_Change.RETYPED,
      referenceType: JSONType.JSON_TYPE_OBJECT,
      candidateType: JSONType.JSON_TYPE_NULL,
      count: 1,
    },
    expected: "! $.owner object → null",
  },
  {
    name: "Status",
    difference: {
      path: "$status",
      change: Difference_Change.CHANGED,
      statuses: { reference: "200", candidate: "500" },
      count: 1,
    },
    expected: "~ $status 200 → 500",
  },
])("differenceLine $name", ({ difference, expected }) => {
  expect(differenceLine(create(DifferenceSchema, difference))).toBe(expected);
});

test.each([
  { name: "IngressDivergence", quarantine: ingress, expected: "response differences" },
  {
    name: "EgressDivergence",
    quarantine: create(QuarantineSchema, {
      kind: Quarantine_Kind.DIVERGENT,
      traffic: { direction: Direction.EGRESS, protocol: "http", route: "GET /v1/rates" },
    }),
    expected: "request differences",
  },
  {
    name: "Detail",
    quarantine: create(QuarantineSchema, { kind: Quarantine_Kind.UNABLE, detail: "could not replay" }),
    expected: "could not replay",
  },
])("summary $name", ({ quarantine, expected }) => {
  expect(summary(quarantine)).toBe(expected);
});

describe("mirrorRequests", () => {
  const egress = create(QuarantineSchema, {
    direction: Direction.EGRESS,
    kind: Quarantine_Kind.DIVERGENT,
    since,
    traffic: { direction: Direction.EGRESS, protocol: "http", route: "GET forecasts.example/v1/forecasts/{location}" },
  });

  test("groups egress by target, marking the quarantined routes", () => {
    const state = create(StateSchema, {
      quarantines: [ingress, egress],
      requests: {
        ingress: {
          http: {
            routes: {
              "GET /v1/users": { reference: 5n, candidate: 3n },
              "DELETE /v1/users": { reference: 1n, candidate: 1n },
            },
            other: { reference: 2n },
          },
        },
        egress: {
          mysql: { routes: { SELECT: { reference: 9n, candidate: 7n } } },
          http: {
            routes: {
              "GET forecasts.example/v1/forecasts/{location}": { reference: 4n, candidate: 4n },
              "GET alerts.example/v1/alerts": { reference: 1n },
              "GET /health": { reference: 1n, candidate: 1n },
            },
          },
        },
      },
    });
    expect(mirrorRequests(state)).toEqual({
      ingress: {
        title: "ingress",
        quarantine: ingress,
        most: 5n,
        reference: 8n,
        candidate: 4n,
        rows: [
          { route: "DELETE /v1/users", reference: 1n, candidate: 1n },
          { route: "GET /v1/users", reference: 5n, candidate: 3n, quarantine: ingress },
          { route: "other routes", reference: 2n, candidate: 0n },
        ],
      },
      egress: [
        {
          title: "http",
          quarantine: undefined,
          most: 1n,
          reference: 1n,
          candidate: 1n,
          rows: [{ route: "GET /health", reference: 1n, candidate: 1n }],
        },
        {
          title: "http alerts.example",
          quarantine: undefined,
          most: 1n,
          reference: 1n,
          candidate: 0n,
          rows: [{ route: "GET alerts.example/v1/alerts", reference: 1n, candidate: 0n }],
        },
        {
          title: "http forecasts.example",
          quarantine: egress,
          most: 4n,
          reference: 4n,
          candidate: 4n,
          rows: [
            {
              route: "GET forecasts.example/v1/forecasts/{location}",
              reference: 4n,
              candidate: 4n,
              quarantine: egress,
            },
          ],
        },
        {
          title: "mysql",
          quarantine: undefined,
          most: 9n,
          reference: 9n,
          candidate: 7n,
          rows: [{ route: "SELECT", reference: 9n, candidate: 7n }],
        },
      ],
    });
  });

  test("lists no routes before any requests", () => {
    expect(mirrorRequests(create(StateSchema))).toEqual({
      ingress: { title: "ingress", quarantine: undefined, most: 0n, reference: 0n, candidate: 0n, rows: [] },
      egress: [],
    });
  });
});

test.each([
  { seconds: 0n, expected: "0s" },
  { seconds: 59n, expected: "59s" },
  { seconds: 3601n, expected: "1h 0m 1s" },
  { seconds: 90061n, expected: "1d 1h 1m 1s" },
])("uptime $seconds", ({ seconds, expected }) => {
  expect(uptime(create(DurationSchema, { seconds }))).toBe(expected);
});

test("utc writes whole seconds", () => {
  expect(utc(create(TimestampSchema, { seconds: 1_790_000_000n, nanos: 5_000_000 }))).toBe("2026-09-21T14:13:20Z");
});
