// The Redis part of the spectre script API. It augments the shared Egress interface.
declare module "spectre" {
  /** Selects the service's Redis commands by pattern. */
  export interface EgressRedisRule {
    /** Lets reference commands here that no candidate command claims in the match window expire unquarantined. */
    optional(): EgressRedisRule;
    /** Reports the selected commands under the rule's pattern, and pairs them by their spectre.redis payload. */
    match(): void;
  }
  export interface Egress {
    /**
     * Starts a rule for commands matching "<COMMAND> [<key pattern>]", where the key pattern matches
     * the command's first key. In it, "*" and "{name}" match within a ":"-separated segment, and "**"
     * across segments.
     */
    redis(pattern: string): EgressRedisRule;
  }
}
