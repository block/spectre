import { create } from "@bufbuild/protobuf";
import { ConnectError, createClient } from "@connectrpc/connect";
import { createConnectTransport } from "@connectrpc/connect-web";

import {
  type ListDivergencesResponse,
  ListDivergencesResponseSchema,
  SpectreService,
} from "./gen/spectre/v1/spectre_pb";

export type Connection = { state: "connecting" } | { state: "live" } | { state: "reconnecting"; reason: string };

const firstRetry = 1000;
const lastRetry = 30_000;

// Streams snapshots until signal aborts, retrying after any failure.
export async function watch(
  signal: AbortSignal,
  onSnapshot: (snapshot: ListDivergencesResponse) => void,
  onConnection: (connection: Connection) => void,
): Promise<void> {
  // The API shares the page's path, so a proxy may serve both under a prefix.
  const baseUrl = new URL(".", document.baseURI).href.replace(/\/$/, "");
  const client = createClient(SpectreService, createConnectTransport({ baseUrl, useBinaryFormat: true }));
  let retry = firstRetry;
  while (!signal.aborted) {
    let reason = "the server ended the stream";
    try {
      for await (const response of client.watchDivergences({}, { signal })) {
        retry = firstRetry;
        onConnection({ state: "live" });
        onSnapshot(response.snapshot ?? create(ListDivergencesResponseSchema));
      }
    } catch (error) {
      reason = ConnectError.from(error).rawMessage;
    }
    if (signal.aborted) {
      return;
    }
    onConnection({ state: "reconnecting", reason });
    await sleep(retry, signal);
    retry = Math.min(retry * 2, lastRetry);
  }
}

function sleep(milliseconds: number, signal: AbortSignal): Promise<void> {
  return new Promise((resolve) => {
    const timer = setTimeout(resolve, milliseconds);
    signal.addEventListener("abort", () => {
      clearTimeout(timer);
      resolve();
    });
  });
}
