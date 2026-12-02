// The request that a SPECTRE server authorization policy decides on.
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
}
