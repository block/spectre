declare module "spectre" {
  export interface EgressTestRule {
    optional(): EgressTestRule;
    map(mapping: (payload: unknown, side: "reference" | "candidate") => unknown): void;
    match(normalise?: (payload: unknown) => unknown): void;
    compare(check: ((reference: unknown, candidate: unknown) => boolean) | { slack: number }): void;
    ignore(): void;
    replaces(...sources: string[]): EgressTestCombination;
    replacedBy(...targets: string[]): EgressTestSplit;
    tagged(tag: string): EgressTestRule;
  }
  export interface EgressTestCombination {
    using(combine: (payload: unknown, claims: ((...identity: string[]) => unknown)[]) => unknown): void;
  }
  export interface EgressTestSplit {
    using(split: (payload: unknown, reply: unknown, offers: ((...offered: unknown[]) => void)[]) => void): void;
  }
  export interface Egress {
    test(pattern: string): EgressTestRule;
  }
}
