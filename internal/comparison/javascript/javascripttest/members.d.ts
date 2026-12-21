// The members of the fake protocol's script binding. It only has egress.
declare module "spectre" {
  /** Selects a dependency's requests by pattern. */
  export interface FakeEgressRule {
    /** Decodes the selected requests' bodies as T. */
    match<T extends object>(): void;
  }
  export interface Egress {
    /** Starts a rule for requests matching a pattern. */
    fake(pattern: string): FakeEgressRule;
  }
}
