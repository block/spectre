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
  /**
   * Selects the service's Redis commands by pattern. Rules apply in declaration order, and the first
   * that selects a command decides. Map changes only commands, not replies. Match reports commands
   * under the rule's pattern. Compare pairs by name and first key, then checks the rest. The
   * candidate's ignored commands are quarantined, as nothing answers them.
   */
  export interface EgressRedisRule
    extends EgressRule<
      EgressRedisRule,
      RedisCommand,
      RedisCommand,
      RedisCommand,
      RedisComparison | ((reference: RedisCommand, candidate: RedisCommand) => boolean)
    > {
    /** Answers the selected candidate commands from the reference's commands that the source patterns select. */
    replaces(...sources: string[]): EgressRedisCombination;
    /** Splits the reply of the selected reference commands into replies to the candidate's commands that the target patterns select. */
    replacedBy(...targets: string[]): EgressRedisSplit;
  }
  /** Answers a candidate command from the reference commands it claims. */
  export interface EgressRedisCombination {
    /** Returns a candidate command's reply from the command and claims, one per source; a claimed reply answers nothing else. */
    using(combine: (command: RedisCommand, claims: RedisClaim[]) => RedisReply): void;
  }
  /** Splits a reference command's reply into replies to the candidate's commands. */
  export interface EgressRedisSplit {
    /** Offers each reference reply's parts, one offer per target; a candidate command claims the part offered with its arguments. */
    using(split: (command: RedisCommand, reply: RedisReply, offers: RedisOffer[]) => void): void;
  }
  /**
   * Starts a rule for commands matching "<COMMAND> [<key pattern>]", where the key pattern matches
   * the command's first key. In it, "*" and "{name}" match within a ":"-separated segment, and "**"
   * across segments.
   */
  export interface EgressRedis {
    (pattern: string): EgressRedisRule;
    /** Permits replay between the given connection versions across paired Redis sockets. The versions must differ. */
    convertRESP(conversion: { reference: 2 | 3; candidate: 2 | 3 }): void;
  }
  export interface Egress {
    redis: EgressRedis;
  }
}
