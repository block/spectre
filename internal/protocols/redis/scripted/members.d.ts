// The Redis part of the spectre script API. It augments the shared Egress interface.
declare module "spectre" {
  /** A Redis command, as rules' functions read and return it. */
  export type RedisCommand = import("spectre.redis").Command;
  /** A reply as RESP2 has it: bulk strings are strings, integers numbers and nulls null; status and error replies are objects. */
  export type RedisReply = string | number | null | RedisReply[] | { status: string } | { error: string };
  /** Claims the reply of the reference's source command with these arguments after its name, and returns it. */
  export type RedisClaim = (...arguments: string[]) => RedisReply;
  /** Offers a reply to the candidate's command with these arguments after its name. */
  export type RedisOffer = (...offered: [...arguments: string[], reply: RedisReply]) => void;
  /** What a compare rule allows to differ between paired commands, whose other arguments must be equal. */
  export interface RedisComparison {
    /** How many milliseconds the candidate's expiry may differ from the reference's. */
    expireMs: number;
  }
  /** Selects the service's Redis commands by pattern. Rules apply in declaration order, and the first that selects a command decides. */
  export interface EgressRedisRule {
    /** Lets reference commands here that no candidate command claims in the match window expire unquarantined. */
    optional(): EgressRedisRule;
    /** Reports the selected commands under the rule's pattern, and pairs them by their payload, or by what normalise returns for it. */
    match(normalise?: (command: RedisCommand) => RedisCommand): void;
    /** Maps each side's selected commands, then applies the later rules to the result. Replies are not mapped. */
    map(mapping: (command: RedisCommand, side: "reference" | "candidate") => RedisCommand): void;
    /** Pairs the selected commands by name and first key, then checks the rest by the comparison, or by the function. */
    compare(comparison: RedisComparison | ((reference: RedisCommand, candidate: RedisCommand) => boolean)): void;
    /** Never pairs the reference's selected commands. The candidate's are quarantined, as nothing answers them. */
    ignore(): void;
    /** Answers the selected candidate commands from the reference's commands that the source patterns select. */
    replaces(...sources: string[]): EgressRedisCombination;
  }
  /** Answers a candidate command from the reference commands it claims. */
  export interface EgressRedisCombination {
    /** Returns a candidate command's reply from the command and claims, one per source; a claimed reply answers nothing else. */
    using(combine: (command: RedisCommand, claims: RedisClaim[]) => RedisReply): void;
  }
  /** Names the one reference command that the candidate's commands replace. */
  export interface EgressRedisCommands {
    replaces(source: string): EgressRedisSplit;
  }
  /** Splits a reference command's reply into replies to the candidate's commands. */
  export interface EgressRedisSplit {
    /** Offers each reference reply's parts, one offer per candidate pattern; a candidate command claims the part offered with its arguments. */
    using(split: (command: RedisCommand, reply: RedisReply, offers: RedisOffer[]) => void): void;
  }
  /**
   * Starts a rule for commands matching "<COMMAND> [<key pattern>]", where the key pattern matches
   * the command's first key. In it, "*" and "{name}" match within a ":"-separated segment, and "**"
   * across segments.
   */
  export interface EgressRedis {
    (pattern: string): EgressRedisRule;
    /** Starts a replacement of one reference command by candidate commands matching the patterns. */
    commands(...patterns: string[]): EgressRedisCommands;
  }
  export interface Egress {
    /** The service's Redis commands. */
    redis: EgressRedis;
  }
}
