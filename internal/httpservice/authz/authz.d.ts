// The module a SPECTRE server authorization policy imports its types and helpers from.
declare module "spectre.authz" {
  /** One HTTP request to the SPECTRE server's API. */
  export interface Request {
    /** HTTP method, such as "POST". */
    readonly method: string;
    /** URL path, such as "/spectre.v1.SpectreService/ClearDivergences". */
    readonly path: string;
    /** Headers keyed by lowercase name, each with its values in the order sent. */
    readonly headers: { readonly [name: string]: readonly string[] | undefined };
  }

  /**
   * One element of an X-Forwarded-Client-Cert header: the client certificate one
   * proxy saw. A field the proxy left out or left empty is absent.
   */
  export interface Certificate {
    /** The URI of the certificate of the proxy that added this element. */
    readonly by?: string;
    /** The SHA-256 hash of the client certificate, in hex. */
    readonly hash?: string;
    /** The client certificate's subject, such as "CN=client,O=Example". */
    readonly subject?: string;
    /** The client certificate's URI subject alternative name, such as a SPIFFE ID. */
    readonly uri?: string;
    /** The client certificate's DNS subject alternative names. */
    readonly dns: readonly string[];
  }

  /**
   * Parses X-Forwarded-Client-Cert values, as `request.headers` holds them, into
   * one certificate per element, oldest first. A proxy appends the certificate of
   * its own client, so the last element is the server's immediate peer. Returns an
   * empty array for undefined, and throws if the header is malformed.
   */
  export function parseXFCC(header: string | readonly string[] | undefined): Certificate[];

  /** A SPIFFE ID, such as "spiffe://cluster.local/ns/spectre/sa/server". */
  export interface SPIFFEID {
    /** The trust domain, such as "cluster.local". */
    readonly trustDomain: string;
    /** The path, such as "/ns/spectre/sa/server", or "" for a trust domain's own ID. */
    readonly path: string;
    /** The namespace of an Istio ID, whose path is /ns/NAMESPACE/sa/ACCOUNT. */
    readonly namespace?: string;
    /** The service account of an Istio ID. */
    readonly serviceAccount?: string;
  }

  /** Parses a URI as a SPIFFE ID. Returns undefined if it is not a valid one. */
  export function parseSPIFFE(uri: string): SPIFFEID | undefined;

  const denied: unique symbol;

  /** A denial with a reason, which only `deny` creates. */
  export interface Denial {
    readonly [denied]: true;
  }

  /**
   * Denies the request. The server logs the reason with the denial, and sends the
   * client only a plain 403 Forbidden.
   */
  export function deny(reason: string): Denial;
}
