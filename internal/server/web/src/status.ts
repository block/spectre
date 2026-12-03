// Turns WatchDivergences snapshots into what the page shows. It follows the
// grouping and wording of `spectre status`, so both describe mirrors alike.
import type { Duration, Timestamp } from "@bufbuild/protobuf/wkt";
import { timestampDate } from "@bufbuild/protobuf/wkt";

import {
  type CallTotal,
  type Difference,
  Difference_Change,
  Direction,
  type Divergence,
  JSONType,
  type ListDivergencesResponse,
  type Quarantine,
  Quarantine_Kind,
  type RouteRequests,
  type SideCounts,
  type State,
} from "./gen/spectre/v1/spectre_pb";

/** One service environment: its reporting mirror, if any, and its history. */
export interface EnvironmentView {
  service: string;
  environment: string;
  state?: State;
  divergences: Divergence[];
  total?: CallTotal;
}

export type Health = "healthy" | "quarantined" | "not-reporting";

/** Groups a snapshot by service and environment, ordered by both. */
export function environments(snapshot: ListDivergencesResponse): EnvironmentView[] {
  const byKey = new Map<string, EnvironmentView>();
  const get = (service: string, environment: string): EnvironmentView => {
    const key = JSON.stringify([service, environment]);
    let view = byKey.get(key);
    if (view === undefined) {
      view = { service, environment, divergences: [] };
      byKey.set(key, view);
    }
    return view;
  };
  for (const state of snapshot.states) {
    get(state.service, state.environment).state = state;
  }
  for (const divergence of snapshot.divergences) {
    get(divergence.service, divergence.environment).divergences.push(divergence);
  }
  for (const total of snapshot.callTotals) {
    get(total.service, total.environment).total = total;
  }
  return [...byKey.values()].sort((a, b) => compare(a.service, b.service) || compare(a.environment, b.environment));
}

function compare(a: string, b: string): number {
  return a < b ? -1 : a > b ? 1 : 0;
}

export function health(view: EnvironmentView): Health {
  if (view.state === undefined) {
    return "not-reporting";
  }
  return view.state.quarantines.length === 0 ? "healthy" : "quarantined";
}

/** Ingress quarantines come before egress ones, as in `spectre status`. */
export function currentQuarantines(state: State): Quarantine[] {
  return [Direction.INGRESS, Direction.EGRESS].flatMap((direction) =>
    state.quarantines.filter((quarantine) => quarantine.direction === direction),
  );
}

/** Recorded divergences other than the reporting mirror's own quarantines. */
export function earlierDivergences(view: EnvironmentView): Divergence[] {
  return view.divergences.filter((divergence) => {
    const quarantine = divergence.quarantine;
    const current = view.state?.quarantines.find((q) => q.direction === quarantine?.direction);
    return current === undefined || !sameTime(current.since, quarantine?.since);
  });
}

function sameTime(a: Timestamp | undefined, b: Timestamp | undefined): boolean {
  return a?.seconds === b?.seconds && a?.nanos === b?.nanos;
}

export function directionName(direction: Direction): string {
  switch (direction) {
    case Direction.INGRESS:
      return "ingress";
    case Direction.EGRESS:
      return "egress";
    case Direction.UNSPECIFIED:
      return "unknown direction";
  }
}

export function kindName(kind: Quarantine_Kind): string {
  switch (kind) {
    case Quarantine_Kind.DIVERGENT:
      return "divergent";
    case Quarantine_Kind.UNABLE:
      return "unable";
    case Quarantine_Kind.UNMATCHED:
      return "unmatched";
    case Quarantine_Kind.UNLISTED:
      return "unlisted";
    case Quarantine_Kind.CAPACITY:
      return "capacity";
    case Quarantine_Kind.PAIRING:
      return "pairing";
    case Quarantine_Kind.UNSPECIFIED:
      return "unknown";
  }
}

/** Says what a quarantine is about: the differences compared, or its detail. */
export function summary(quarantine: Quarantine): string {
  if (quarantine.kind !== Quarantine_Kind.DIVERGENT) {
    return quarantine.detail;
  }
  return quarantine.traffic?.direction === Direction.EGRESS ? "request differences" : "response differences";
}

/** Writes a difference as a diff line, e.g. "! $.currency string → null". */
export function differenceLine(difference: Difference): string {
  let text = `${changeMark(difference.change)} ${difference.path}`;
  if (difference.change === Difference_Change.RETYPED) {
    text += ` ${jsonTypeName(difference.referenceType)} → ${jsonTypeName(difference.candidateType)}`;
  }
  if (difference.statuses !== undefined) {
    text += ` ${difference.statuses.reference} → ${difference.statuses.candidate}`;
  }
  if (difference.count > 1) {
    text += ` ×${difference.count}`;
  }
  return text;
}

function changeMark(change: Difference_Change): string {
  switch (change) {
    case Difference_Change.MISSING:
      return "-";
    case Difference_Change.ADDED:
      return "+";
    case Difference_Change.CHANGED:
      return "~";
    case Difference_Change.RETYPED:
      return "!";
    case Difference_Change.UNSPECIFIED:
      return "?";
  }
}

function jsonTypeName(type: JSONType): string {
  switch (type) {
    case JSONType.JSON_TYPE_NULL:
      return "null";
    case JSONType.JSON_TYPE_BOOLEAN:
      return "boolean";
    case JSONType.JSON_TYPE_NUMBER:
      return "number";
    case JSONType.JSON_TYPE_STRING:
      return "string";
    case JSONType.JSON_TYPE_OBJECT:
      return "object";
    case JSONType.JSON_TYPE_LIST:
      return "list";
    case JSONType.JSON_TYPE_UNSPECIFIED:
      return "unknown";
  }
}

/** One route's requests from each side, and the quarantine that names it. */
export interface RouteRequestRow {
  route: string;
  reference: bigint;
  candidate: bigint;
  quarantine?: Quarantine;
}

// Requests through ingress, or to one egress target: a protocol and, for HTTP,
// a host. Its quarantine is the one whose route it holds.
export interface RequestGroup {
  title: string;
  rows: RouteRequestRow[];
  quarantine?: Quarantine;
  most: bigint;
  reference: bigint;
  candidate: bigint;
}

export interface MirrorRequests {
  ingress: RequestGroup;
  egress: RequestGroup[];
}

// Groups a run's requests: ingress as one, egress by target in order.
export function mirrorRequests(state: State): MirrorRequests {
  const quarantine = (direction: Direction) => state.quarantines.find((q) => q.direction === direction);
  const ingress = group("ingress", rowsOf(state.requests?.ingress ?? {}), quarantine(Direction.INGRESS));
  const targets = new Map<string, { protocol: string; host: string; rows: Array<[string, RouteRequestRow]> }>();
  for (const [key, row] of rowsOf(state.requests?.egress ?? {})) {
    const [protocol, route] = splitKey(key);
    const host = hostOf(protocol, route);
    const title = host === "" ? protocol : `${protocol} ${host}`;
    let target = targets.get(title);
    if (target === undefined) {
      target = { protocol, host, rows: [] };
      targets.set(title, target);
    }
    target.rows.push([key, row]);
  }
  const egressQuarantine = quarantine(Direction.EGRESS);
  const egress = [...targets.entries()]
    .sort(([a], [b]) => compare(a, b))
    .map(([title, target]) => {
      const traffic = egressQuarantine?.traffic;
      const holds = traffic?.protocol === target.protocol && hostOf(traffic.protocol, traffic.route) === target.host;
      return group(title, target.rows, holds ? egressQuarantine : undefined);
    });
  return { ingress, egress };
}

// Keys each row by its protocol and route, so a quarantine finds its own row.
function rowsOf(protocols: { [protocol: string]: RouteRequests }): Array<[string, RouteRequestRow]> {
  return Object.keys(protocols)
    .sort(compare)
    .flatMap((protocol) => requestRows(protocol, protocols[protocol]));
}

function group(
  title: string,
  keyed: Array<[string, RouteRequestRow]>,
  quarantine: Quarantine | undefined,
): RequestGroup {
  const traffic = quarantine?.traffic;
  const quarantined = traffic === undefined ? undefined : rowKey(traffic.protocol, traffic.route);
  let [most, reference, candidate] = [0n, 0n, 0n];
  const rows = keyed.map(([key, row]) => {
    if (key === quarantined) {
      row.quarantine = quarantine;
    }
    most = largest([most, row.reference, row.candidate]);
    reference += row.reference;
    candidate += row.candidate;
    return row;
  });
  return { title, rows, quarantine, most, reference, candidate };
}

function requestRows(protocol: string, counted: RouteRequests): Array<[string, RouteRequestRow]> {
  const row = (route: string, counts: SideCounts | undefined): RouteRequestRow => ({
    route,
    reference: counts?.reference ?? 0n,
    candidate: counts?.candidate ?? 0n,
  });
  const rows = Object.keys(counted.routes)
    .sort(compare)
    .map((route): [string, RouteRequestRow] => [rowKey(protocol, route), row(route, counted.routes[route])]);
  const other = counted.other;
  if (other !== undefined && (other.reference > 0n || other.candidate > 0n)) {
    // Routes beyond the counted ones have no host, so they join the protocol's
    // hostless target.
    rows.push([rowKey(protocol, ""), row("other routes", other)]);
  }
  return rows;
}

/** Returns the largest count, or zero for none; Math.max does not take bigints. */
export function largest(counts: bigint[]): bigint {
  let most = 0n;
  for (const count of counts) {
    if (count > most) {
      most = count;
    }
  }
  return most;
}

function rowKey(protocol: string, route: string): string {
  return `${protocol}\u0000${route}`;
}

function splitKey(key: string): [string, string] {
  const at = key.indexOf("\u0000");
  return [key.slice(0, at), key.slice(at + 1)];
}

// An HTTP route names its host before its path, as in "GET forecasts.example/v1".
// Other protocols reach one upstream, so their routes name no host.
function hostOf(protocol: string, route: string): string {
  if (protocol !== "http") {
    return "";
  }
  const target = route.slice(route.indexOf(" ") + 1);
  return target.startsWith("/") ? "" : target.slice(0, target.indexOf("/") === -1 ? undefined : target.indexOf("/"));
}

/** Writes an uptime to the second, such as "1h 2m 3s". */
export function uptime(duration: Duration | undefined): string {
  let seconds = Number(duration?.seconds ?? 0n);
  const parts: string[] = [];
  for (const [unit, size] of [
    ["d", 86400],
    ["h", 3600],
    ["m", 60],
  ] as const) {
    if (seconds >= size || parts.length > 0) {
      parts.push(`${Math.floor(seconds / size)}${unit}`);
      seconds %= size;
    }
  }
  parts.push(`${seconds}s`);
  return parts.join(" ");
}

/** Writes a time in UTC, as `spectre status` does. */
export function utc(timestamp: Timestamp | undefined): string {
  if (timestamp === undefined) {
    return "unknown time";
  }
  return timestampDate(timestamp)
    .toISOString()
    .replace(/\.\d+Z$/, "Z");
}
