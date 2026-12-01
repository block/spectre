// The event part of the spectre script API. It augments the shared Ingress and Egress interfaces.
declare module "spectre" {
  /** Says how the runs of a job that the reference handles reach the candidate and compare. */
  export interface IngressEventRule {
    /** Sends the candidate runs as its event type, instead of the reference's own type. */
    pairs(type: string): IngressEventRule;
    /** Gives both sides the same payload type, T, which the candidate receives unchanged. */
    match<T extends object>(): IngressEventResult;
    /** Maps the reference's payload, of type From, to the candidate's, of type To, which the candidate receives. */
    payload<From extends object, To extends object>(map: (payload: From) => To): IngressEventResult;
  }
  /** Says how the results of a run compare. Without it, they compare unchanged as JSON of any shape. */
  export interface IngressEventResult {
    /** Gives both sides' results the same type, T, compared unchanged. */
    result<T extends object>(): void;
    /** Maps the reference's result, of type From, to the candidate's, of type To, which both sides compare as. */
    result<From extends object, To extends object>(map: (result: From) => To): void;
  }
  export interface Ingress {
    /** Starts a rule for the runs of jobs of a reference event type that the reference handles. */
    event(type: string): IngressEventRule;
  }
  /** Says how the candidate's triggers pair with the reference's triggers of a type. */
  export interface EgressEventRule {
    /** Pairs them with the candidate's triggers of type, instead of the reference's own type. */
    pairs(type: string): EgressEventRule;
    /** Lets reference triggers that no candidate trigger claims in the match window expire unquarantined. */
    optional(): EgressEventRule;
    /** Gives both sides the same payload type, T, compared unchanged. */
    match<T extends object>(): void;
    /** Maps the reference's payload, of type From, to the candidate's, of type To, which both sides compare as. */
    payload<From extends object, To extends object>(map: (payload: From) => To): void;
  }
  export interface Egress {
    /** Starts a rule for the jobs of a reference event type that a service triggers. */
    event(type: string): EgressEventRule;
  }
}
