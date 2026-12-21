// The event part of the spectre script API. It augments the shared Ingress and Egress interfaces.
declare module "spectre" {
  /**
   * Says how the runs of a job that the reference handles reach the candidate, and how their
   * results compare. Rules apply in declaration order, and the first that selects a run's results
   * and is not a map decides. Only types with a rule are shadowed. A rule declares nothing until an
   * action ends it, and the first rule of a type to name pairs or payload decides them.
   */
  export interface IngressEventRule {
    /** Sends the candidate runs as its event type, instead of the reference's own type. */
    pairs(type: string): IngressEventRule;
    /** Maps the reference's payload, of type From, to what the candidate receives, of type To. */
    payload<From extends object, To extends object>(translate: (payload: From) => To): IngressEventRule;
    /** Maps each side's result, then applies the later rules to the result. */
    map<R extends object, C extends object>(mapping: Mapping<R, C>): void;
    /** Pairs results by the run and compares them as type T, or as what normalise returns for each. */
    match<T extends object>(normalise?: (result: T) => T): void;
    /** Checks the candidate's result, of type T, against the reference's. A failed check is a difference. */
    compare<T extends object>(check: (reference: T, candidate: T) => boolean): void;
    /** Does not compare the results of the runs. */
    ignore(): void;
  }
  export interface Ingress {
    /** Starts a rule for the runs of jobs of a reference event type that the reference handles. */
    event(type: string): IngressEventRule;
  }
  /**
   * Says how the candidate's triggers pair with the reference's triggers of a type. Rules apply in
   * declaration order, and the first that selects a trigger and is not a map decides.
   */
  export interface EgressEventRule {
    /** Pairs them with the candidate's triggers of type, instead of the reference's own type. */
    pairs(type: string): EgressEventRule;
    /** Lets reference triggers that no candidate trigger claims in the match window expire unquarantined. */
    optional(): EgressEventRule;
    /** Maps each side's payload, then applies the later rules to the result. */
    map<R extends object, C extends object>(mapping: Mapping<R, C>): void;
    /** Pairs triggers by their payload as type T, or by what normalise returns for it. */
    match<T extends object>(normalise?: (payload: T) => T): void;
    /** Pairs triggers by their type, then checks the candidate's payload, of type T, against the reference's. */
    compare<T extends object>(check: (reference: T, candidate: T) => boolean): void;
    /** Never pairs the reference's triggers. The candidate's are quarantined, as nothing pairs with them. */
    ignore(): void;
  }
  export interface Egress {
    /** Starts a rule for the jobs of a reference event type that a service triggers. */
    event(type: string): EgressEventRule;
  }
}
