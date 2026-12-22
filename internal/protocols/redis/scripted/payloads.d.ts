// Types of the payloads the Redis server creates itself. Every schema includes them, and
// schemas cannot redeclare their modules.
//
// Arguments are text. One that is not UTF-8, or starts with a NUL, is a NUL followed by its base64.

declare module "spectre.redis" {
  /** What egress pairs a Redis command, or the commands of a MULTI block, by. */
  interface Pairing extends Scope {
    command?: Command;
    /** The commands of a MULTI block, in order, which pair as one. */
    transaction?: Command[];
  }

  /** The Redis dependency and database a command reaches. */
  interface Scope {
    socket: string;
    /** The database the connection had selected. */
    db: number;
  }

  /** A command, read so that its spellings pair: SETEX reads as SET with an expiry. */
  type Command = Set | HSet | Del | Expire | Generic | Compared;

  /** When a key expires: after a number of milliseconds, or at a Unix time in milliseconds. */
  interface Expiry {
    afterMs?: number;
    atMs?: number;
  }

  /** SET, SETEX, PSETEX or SETNX. */
  interface Set {
    kind: "set";
    key: string;
    value: string;
    expire?: Expiry;
    keepTTL?: boolean;
    condition?: "NX" | "XX";
    get?: boolean;
  }

  /** HSET or HMSET. */
  interface HSet {
    kind: "hset";
    key: string;
    fields: Record<string, string>;
  }

  /** DEL, with its keys sorted. */
  interface Del {
    kind: "del";
    keys: string[];
  }

  /** EXPIRE, PEXPIRE, EXPIREAT or PEXPIREAT. */
  interface Expire {
    kind: "expire";
    key: string;
    expiry: Expiry;
    condition?: "NX" | "XX" | "GT" | "LT";
  }

  /** Any other command, by its upper-case name and its arguments as sent. */
  interface Generic {
    kind: "generic";
    name: string;
    arguments: string[];
  }

  /** A command that a compare rule pairs by its name and first key, and checks the rest of once paired. */
  interface Compared {
    kind: "compared";
    name: string;
    key?: string;
  }
}
