// The HTTP part of the spectre script API. It augments the shared Ingress and Egress interfaces.
declare module "spectre" {
  /** An inbound HTTP request, as a rule's request function sees it. */
  export interface HTTPRequest {
    readonly method: string;
    /** The escaped path, without the query. */
    readonly path: string;
    /** Header values by lower-case name, with repeated values joined by ", ". */
    readonly headers: Readonly<Record<string, string>>;
  }

  /** Selects by a header's value, with repeated values joined by ", ", or by a function of it. */
  type HeaderSelect = string | ((value: string | undefined) => boolean);

  /** The comparable parts of a response. Members left out are not compared. */
  export interface Response<T> {
    status?: number;
    body?: T extends Text ? string : T extends Bytes ? import("spectre.http").Digest : T;
  }

  /**
   * Selects responses. Rules apply in declaration order: a map rule passes its result on, and the first
   * other rule that selects a response decides. A response that no rule decides behaves as match().
   */
  export interface IngressHTTPRule {
    /** Narrows the rule to responses with one of these statuses, or whose status the function accepts. */
    status(...codes: number[]): IngressHTTPRule;
    status(select: (status: number) => boolean): IngressHTTPRule;
    /** Narrows the rule to requests whose header matches, ignoring name case. Both sides see the same request. */
    requestHeader(name: string, select: HeaderSelect): IngressHTTPRule;
    /** Narrows the rule to responses whose header matches, as requestHeader does. Each side selects by its own. */
    responseHeader(name: string, select: HeaderSelect): IngressHTTPRule;
    /** Decodes the reference's selected responses as R and the candidate's as C, maps each to a C response, then applies the later rules. */
    map<R, C>(mapping: Mapping<Response<R>, Response<C>>): void;
    /** Decodes the selected responses' bodies as T, Text, Bytes, or unknown, then compares them after normalising each response. */
    match<T>(normalise?: (response: Response<T>) => Response<T>): void;
    /** Decodes the selected responses as T, then reports a difference unless the check accepts the candidate's as the reference's. */
    compare<T>(check: (reference: Response<T>, candidate: Response<T>) => boolean): void;
    /** Never compares the selected responses; they are never quarantined. */
    ignore(): void;
  }

  export interface Ingress {
    /** Starts a rule for requests matching "[<METHOD> ]/<path>", or that the function accepts. */
    http(select: string | ((request: HTTPRequest) => boolean)): IngressHTTPRule;
  }
  /** A dependency request as a rule sees it: decoded as T, or its path, query, and body for Text and Bytes. */
  export type EgressRequest<T> = T extends Text
    ? import("spectre.http").TextRequest
    : T extends Bytes
      ? import("spectre.http").BytesRequest
      : T;

  /** A response body as a rule sees it: decoded as T, or its text or digest for Text and Bytes. */
  export type ResponseBody<T> = T extends Text ? string : T extends Bytes ? import("spectre.http").Digest : T;

  /**
   * Selects a dependency's requests by pattern. Rules apply in declaration order: a map rule passes its
   * result on, and the first other rule that selects a request decides. A request that no rule decides
   * is paired by its RPC method's input message, or else by its exact path, query, and body as Bytes.
   */
  export interface EgressHTTPRule {
    /** Lets reference requests here that no candidate request claims in the match window expire unquarantined. */
    optional(): EgressHTTPRule;
    /** Decodes the reference's selected requests as R and the candidate's as C, maps each to a C request, then applies the later rules. */
    map<R, C>(mapping: Mapping<EgressRequest<R>, EgressRequest<C>>): void;
    /** Decodes the selected requests as T, Text, or Bytes, then pairs them after normalising each one. */
    match<T>(normalise?: (request: EgressRequest<T>) => EgressRequest<T>): void;
    /** Decodes the selected requests as T, pairs them by route alone, then reports a difference unless the check accepts the candidate's as the reference's. */
    compare<T>(check: (reference: EgressRequest<T>, candidate: EgressRequest<T>) => boolean): void;
    /** Forwards the reference's selected requests without pairing them. The candidate may not send them. */
    ignore(): void;
    /** Answers the candidate's selected requests from the reference's requests to the sources, whose rules are declared with match<S>() and whose responses decode as U. */
    replaces<S, U>(...sources: string[]): EgressHTTPCombination<S, U>;
    /** Splits the reference's response to the selected requests into answers to the candidate's requests to the targets. */
    replacedBy<S, U>(...targets: string[]): EgressHTTPSplit<S, U>;
  }

  /** Answers requests decoded as T with an R built from claims of the sources' reference responses. */
  export interface EgressHTTPCombination<S, U> {
    /** Each claim takes a source request, waits for the reference's equivalent one, and returns its response. */
    using<T, R extends object>(combine: (request: EgressRequest<T>, claims: ((source: EgressRequest<S>) => ResponseBody<U>)[]) => R): void;
  }

  /** Splits the reference's request decoded as T and its response decoded as R into answers to the targets. */
  export interface EgressHTTPSplit<S, U> {
    /** Each offer takes a target request and the response to give the candidate's equivalent one. */
    using<T, R>(
      split: (
        request: EgressRequest<T>,
        response: ResponseBody<R>,
        offers: ((target: EgressRequest<S>, reply: ResponseBody<U>) => void)[],
      ) => void,
    ): void;
  }
  export interface Egress {
    /** Starts a rule for requests to a dependency matching "<METHOD> <host>/<path>". */
    http(pattern: string): EgressHTTPRule;
  }
}
