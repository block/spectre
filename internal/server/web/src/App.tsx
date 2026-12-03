import { useEffect, useState } from "react";

import {
  Direction,
  type Divergence,
  type ListDivergencesResponse,
  type Quarantine,
  type State,
} from "./gen/spectre/v1/spectre_pb";
import {
  currentQuarantines,
  differenceLine,
  directionName,
  type EnvironmentView,
  earlierDivergences,
  environments,
  type Health,
  health,
  kindName,
  largest,
  mirrorRequests,
  type RequestGroup,
  summary,
  uptime,
  utc,
} from "./status";
import { type Connection, watch } from "./watch";

export function App() {
  const [snapshot, setSnapshot] = useState<ListDivergencesResponse>();
  const [connection, setConnection] = useState<Connection>({ state: "connecting" });
  useEffect(() => {
    const abort = new AbortController();
    void watch(abort.signal, setSnapshot, setConnection);
    return () => abort.abort();
  }, []);
  const views = snapshot === undefined ? [] : environments(snapshot);
  return (
    <>
      <header>
        <h1>SPECTRE</h1>
        <ConnectionBadge connection={connection} />
      </header>
      <main>
        {snapshot === undefined ? (
          <p className="empty">Waiting for the server…</p>
        ) : views.length === 0 ? (
          <p className="empty">No mirrors or divergences.</p>
        ) : (
          <>
            <Totals views={views} />
            <div className="environments">
              {views.map((view) => (
                <EnvironmentCard key={`${view.service}\u0000${view.environment}`} view={view} />
              ))}
            </div>
          </>
        )}
      </main>
    </>
  );
}

function ConnectionBadge({ connection }: { connection: Connection }) {
  switch (connection.state) {
    case "connecting":
      return <span className="connection">Connecting…</span>;
    case "live":
      return <span className="connection live">Live</span>;
    case "reconnecting":
      return (
        <span className="connection reconnecting" title={connection.reason}>
          Reconnecting…
        </span>
      );
  }
}

const healthLabels: Record<Health, string> = {
  healthy: "healthy",
  quarantined: "quarantined",
  "not-reporting": "not reporting",
};

function Totals({ views }: { views: EnvironmentView[] }) {
  const counts = new Map<Health, number>();
  for (const view of views) {
    counts.set(health(view), (counts.get(health(view)) ?? 0) + 1);
  }
  return (
    <ul className="totals">
      {(Object.keys(healthLabels) as Health[]).map((key) => (
        <li key={key} className={key}>
          <strong>{counts.get(key) ?? 0}</strong> {healthLabels[key]}
        </li>
      ))}
    </ul>
  );
}

function EnvironmentCard({ view }: { view: EnvironmentView }) {
  const state = view.state;
  const status = health(view);
  return (
    <section className={`environment ${status}`}>
      <h2>
        <span className="service">{view.service}</span>
        <span className="name">{view.environment}</span>
        <span className={`badge ${status}`}>{healthLabels[status]}</span>
      </h2>
      {state !== undefined && <About state={state} />}
      {state !== undefined && <Requests state={state} />}
      {state !== undefined &&
        currentQuarantines(state).map((quarantine) => (
          <QuarantineBlock key={quarantine.direction} quarantine={quarantine} tone="current" />
        ))}
      {earlierDivergences(view).map((divergence) => (
        <EarlierDivergence key={divergenceKey(divergence)} divergence={divergence} reporting={state !== undefined} />
      ))}
    </section>
  );
}

function About({ state }: { state: State }) {
  return (
    <dl className="about">
      <dt>Revision</dt>
      <dd className="mono">{state.revision}</dd>
      <dt>SPECTRE</dt>
      <dd className="mono">{state.spectreVersion}</dd>
      <dt>Up</dt>
      <dd>{uptime(state.uptime)}</dd>
    </dl>
  );
}

// Charts each proxy's mirrored requests this run, so a candidate that sent
// different requests stands out against its reference.
function Requests({ state }: { state: State }) {
  const { ingress, egress } = mirrorRequests(state);
  const stopped = state.quarantines.length > 0;
  const quarantine = (direction: Direction) => state.quarantines.find((q) => q.direction === direction);
  return (
    <div className="requests">
      <div className="legend">
        <span className="title">Mirrored requests this run</span>
        <span className="swatch reference" /> Reference
        <span className="swatch candidate" /> Candidate
      </div>
      <FlowDiagram
        ingress={ingress}
        egress={egress}
        ingressQuarantine={quarantine(Direction.INGRESS)}
        egressQuarantine={quarantine(Direction.EGRESS)}
        stopped={stopped}
      />
      <GroupChart group={ingress} heading="Ingress" stopped={stopped} />
      {egress.length === 0 ? (
        <GroupChart
          group={{
            title: "egress",
            rows: [],
            quarantine: quarantine(Direction.EGRESS),
            most: 0n,
            reference: 0n,
            candidate: 0n,
          }}
          heading="Egress"
          stopped={stopped}
        />
      ) : (
        egress.map((target) => (
          <GroupChart key={target.title} group={target} heading={`Egress · ${target.title}`} stopped={stopped} />
        ))
      )}
    </div>
  );
}

const node = { width: 100, height: 44 };
const target = { width: 140, gap: 56 };
const column = [0, 160, 320, 480, 640];

interface FlowProps {
  ingress: RequestGroup;
  egress: RequestGroup[];
  ingressQuarantine?: Quarantine;
  egressQuarantine?: Quarantine;
  stopped: boolean;
}

// Draws traffic flowing through the mirror. Only the reference's egress reaches
// a target, because the proxy answers the candidate's itself.
function FlowDiagram({ ingress, egress, ingressQuarantine, egressQuarantine, stopped }: FlowProps) {
  const height = Math.max(230, egress.length * target.gap + 20);
  const middle = height / 2;
  const [upper, lower] = [middle - 65, middle + 65];
  const egressReference = egress.reduce((sum, group) => sum + group.reference, 0n);
  const egressCandidate = egress.reduce((sum, group) => sum + group.candidate, 0n);
  const most = largest([ingress.reference, ingress.candidate, egressReference, egressCandidate]);
  const [inX, outX] = [column[1] + node.width, column[3]];
  const [serviceLeft, serviceRight] = [column[2], column[2] + node.width];
  const targetY = (index: number) => middle + (index - (egress.length - 1) / 2) * target.gap;
  return (
    <svg
      className="flow"
      viewBox={`0 0 ${column[4] + target.width} ${height}`}
      role="img"
      aria-label={flowLabel(ingress, egress)}
    >
      <Edge path={`M${node.width},${middle} H${column[1]}`} />
      <Edge
        path={curve(inX, middle - 8, serviceLeft, upper)}
        side="reference"
        what="ingress"
        count={ingress.reference}
        most={most}
      />
      <Edge
        path={curve(inX, middle + 8, serviceLeft, lower)}
        side="candidate"
        what="ingress"
        count={ingress.candidate}
        most={most}
        stopped={stopped}
      />
      <Edge
        path={curve(serviceRight, upper, outX, middle - 8)}
        side="reference"
        what="egress"
        count={egressReference}
        most={most}
      />
      <Edge
        path={curve(serviceRight, lower, outX, middle + 8)}
        side="candidate"
        what="egress"
        count={egressCandidate}
        most={most}
        stopped={stopped}
      />
      {egress.length === 0 && <Edge path={`M${column[3] + node.width},${middle} H${column[4]}`} />}
      {egress.map((group, index) => (
        <Edge
          key={group.title}
          path={curve(column[3] + node.width, middle, column[4], targetY(index))}
          side="reference"
          what={group.title}
          count={group.reference}
          most={most}
        />
      ))}
      <Node x={column[0]} y={middle} label="Clients" />
      <Node x={column[1]} y={middle} label="Ingress proxy" quarantine={ingressQuarantine} />
      <Node x={column[2]} y={upper} label="Reference" side="reference" />
      <Node x={column[2]} y={lower} label="Candidate" side="candidate" />
      <Node x={column[3]} y={middle} label="Egress proxy" quarantine={egressQuarantine} />
      {egress.length === 0 && <Node x={column[4]} y={middle} label="Dependencies" width={target.width} />}
      {egress.map((group, index) => (
        <TargetNode key={group.title} x={column[4]} y={targetY(index)} group={group} />
      ))}
    </svg>
  );
}

function curve(x1: number, y1: number, x2: number, y2: number): string {
  const bend = (x2 - x1) / 2;
  return `M${x1},${y1} C${x1 + bend},${y1} ${x2 - bend},${y2} ${x2},${y2}`;
}

function flowLabel(ingress: RequestGroup, egress: RequestGroup[]): string {
  const targets = egress.map((group) => `${group.title}: reference ${group.reference}, candidate ${group.candidate}`);
  return [`Ingress: reference ${ingress.reference}, candidate ${ingress.candidate} requests.`, ...targets].join(" ");
}

interface EdgeProps {
  path: string;
  side?: "reference" | "candidate";
  what?: string;
  count?: bigint;
  most?: bigint;
  stopped?: boolean;
}

// Each change of count sends a dot along the edge, so live traffic shows as
// movement; remounting the dot by its count restarts the animation.
function Edge({ path, side, what, count = 0n, most = 0n, stopped = false }: EdgeProps) {
  if (side === undefined) {
    return <path className="edge" d={path} />;
  }
  const width = most === 0n ? 2 : 2 + (Number(count) / Number(most)) * 10;
  const title = `${side === "reference" ? "Reference" : "Candidate"} sent ${count.toLocaleString()} ${what} requests${stopped ? "; mirroring stopped by a quarantine" : ""}`;
  const label = labelPoint(path);
  return (
    <g className={`edge-group ${side}${stopped ? " stopped" : ""}`}>
      <title>{title}</title>
      <path className="edge-hit" d={path} />
      <path className={`edge ${side}`} d={path} style={{ strokeWidth: width }} />
      {count > 0n && (
        <circle key={count.toString()} className="pulse" r={4} style={{ offsetPath: `path("${path}")` }} />
      )}
      <text className="edge-label" x={label.x} y={label.y} textAnchor="middle">
        {stopped ? `${count.toLocaleString()} · stopped` : count.toLocaleString()}
      </text>
    </g>
  );
}

// Places an edge's label at the middle of its curve, which is the mean of its
// start and end because each curve bends symmetrically.
function labelPoint(path: string): { x: number; y: number } {
  const numbers = path.match(/-?\d+(\.\d+)?/g)?.map(Number) ?? [];
  const [x1, y1] = numbers;
  const [x2, y2] = numbers.slice(-2);
  return { x: (x1 + x2) / 2, y: (y1 + y2) / 2 - 8 };
}

interface NodeProps {
  x: number;
  y: number;
  label: string;
  width?: number;
  side?: "reference" | "candidate";
  quarantine?: Quarantine;
}

function Node({ x, y, label, width = node.width, side, quarantine }: NodeProps) {
  const classes = ["node", side, quarantine !== undefined && "quarantined"].filter(Boolean).join(" ");
  return (
    <g className={classes}>
      <rect x={x} y={y - node.height / 2} width={width} height={node.height} rx={8} />
      <text x={x + width / 2} y={y + 5} textAnchor="middle">
        {label}
      </text>
      {quarantine !== undefined && (
        <text className="node-note" x={x + width / 2} y={y + node.height / 2 + 16} textAnchor="middle">
          ⚠ {kindName(quarantine.kind)}
        </text>
      )}
    </g>
  );
}

const longestHost = 18;

// Names a target by its protocol over its host, shortening a long host; the
// tooltip holds it whole along with both sides' counts.
function TargetNode({ x, y, group }: { x: number; y: number; group: RequestGroup }) {
  const [protocol, host = ""] = group.title.split(" ");
  const shown = host.length > longestHost ? `${host.slice(0, longestHost - 1)}…` : host;
  const classes = group.quarantine === undefined ? "node target" : "node target quarantined";
  return (
    <g className={classes}>
      <title>
        {`${group.title}: reference ${group.reference.toLocaleString()}, candidate ${group.candidate.toLocaleString()} answered by the proxy`}
      </title>
      <rect x={x} y={y - node.height / 2} width={target.width} height={node.height} rx={8} />
      <text className="protocol" x={x + 10} y={host === "" ? y + 5 : y - 3}>
        {group.quarantine !== undefined && "⚠ "}
        {protocol.toUpperCase()}
      </text>
      {host !== "" && (
        <text className="host mono" x={x + 10} y={y + 13}>
          {shown}
        </text>
      )}
    </g>
  );
}

function GroupChart({ group, heading, stopped }: { group: RequestGroup; heading: string; stopped: boolean }) {
  const quarantine = group.quarantine;
  return (
    <div className="direction-chart">
      <h3>
        {heading}
        {quarantine !== undefined ? (
          <span className="badge quarantined">⚠ quarantined: {kindName(quarantine.kind)}</span>
        ) : stopped ? (
          <span className="badge not-reporting">stopped</span>
        ) : (
          <span className="badge healthy">comparing</span>
        )}
      </h3>
      {group.rows.length === 0 ? (
        <p className="empty">No requests yet.</p>
      ) : (
        group.rows.map((row) => (
          <div key={row.route} className={row.quarantine === undefined ? "route" : "route diverged"}>
            <div className="route-name mono">
              {row.route}
              {row.quarantine !== undefined && <span className="mark">⚠ {kindName(row.quarantine.kind)}</span>}
            </div>
            <Bar side="reference" count={row.reference} most={group.most} />
            <Bar side="candidate" count={row.candidate} most={group.most} />
          </div>
        ))
      )}
    </div>
  );
}

function Bar({ side, count, most }: { side: "reference" | "candidate"; count: bigint; most: bigint }) {
  const width = most === 0n ? 0 : (Number(count) / Number(most)) * 100;
  return (
    <div className="bar-row" title={`${side}: ${count.toLocaleString()}`}>
      <div className="track">
        <div className={`bar ${side}`} style={{ width: `${width}%` }} />
      </div>
      <span className="count">{count.toLocaleString()}</span>
    </div>
  );
}

function divergenceKey(divergence: Divergence): string {
  const since = divergence.quarantine?.since;
  return `${divergence.quarantine?.direction}\u0000${divergence.revision}\u0000${since?.seconds}.${since?.nanos}`;
}

function EarlierDivergence({ divergence, reporting }: { divergence: Divergence; reporting: boolean }) {
  if (divergence.quarantine === undefined) {
    return null;
  }
  const note = `on ${divergence.revision}${reporting ? ", in an earlier run" : ""}`;
  return <QuarantineBlock quarantine={divergence.quarantine} tone="earlier" note={note} />;
}

function QuarantineBlock({
  quarantine,
  tone,
  note,
}: {
  quarantine: Quarantine;
  tone: "current" | "earlier";
  note?: string;
}) {
  const traffic = quarantine.traffic;
  return (
    <div className={`quarantine ${tone}`}>
      <div className="headline">
        <span className="direction">{directionName(quarantine.direction)}</span>
        <span className="kind">{kindName(quarantine.kind)}</span>
        {traffic !== undefined && (
          <span className="mono">
            {traffic.protocol} {traffic.route}
          </span>
        )}
        {quarantine.node !== undefined && <span className="node">node {quarantine.node}</span>}
      </div>
      <p>{summary(quarantine)}</p>
      {quarantine.differences.length > 0 && (
        <ul className="differences mono">
          {quarantine.differences.map((difference) => (
            <li key={`${difference.path}\u0000${difference.change}`}>{differenceLine(difference)}</li>
          ))}
          {quarantine.truncated && <li>… more</li>}
        </ul>
      )}
      <p className="since">
        quarantined {utc(quarantine.since)}
        {note !== undefined && ` ${note}`}
      </p>
    </div>
  );
}
