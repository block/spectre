// Spectre's script API. Type arguments name schema types and field paths; Spectre
// reads them from the type checker when it loads scripts, so they must be explicit.
declare module "spectre" {
  // Same is exact type identity, so a structurally similar type is not mistaken
  // for an ancestor when cutting off recursive paths.
  type Same<A, B> = (<G>() => G extends A ? 1 : 2) extends <G>() => G extends B ? 1 : 2 ? true : false;
  type Visited<T, Ancestors extends unknown[]> = Ancestors extends [infer Head, ...infer Rest]
    ? Same<T, Head> extends true
      ? true
      : Visited<T, Rest>
    : false;

  type Element<V> = V extends readonly (infer E)[] ? E : V;
  type Segment<K extends string, V> = V extends readonly unknown[] ? `${K}[]` : K;
  // The runtime splits paths on dots and reads [] as list descent.
  type Unaddressable = "" | `${string}.${string}` | `${string}[]`;

  // Paths descend through objects and list elements, but not maps or cycles.
  type Nested<V, Prefix extends string, Missing, Ancestors extends unknown[]> = V extends object
    ? string extends keyof V
      ? never
      : Visited<V, Ancestors> extends true
        ? never
        : Fields<V, Prefix, Missing, Ancestors>
    : never;

  // Fields pairs each path with the value its normaliser receives, which may be
  // undefined when the field or any ancestor is optional.
  type Fields<T, Prefix extends string = "", Missing = never, Ancestors extends unknown[] = []> = {
    [K in keyof T & string]-?: K extends Unaddressable
      ? never
      :
          | [`${Prefix}${K}`, T[K] | Missing]
          | Nested<
              Element<NonNullable<T[K]>>,
              `${Prefix}${Segment<K, NonNullable<T[K]>>}.`,
              Missing | (undefined extends T[K] ? undefined : never),
              [T, ...Ancestors]
            >;
  }[keyof T & string];

  /** A JSON field path of T, with "[]" after each list. */
  export type FieldPath<T> = Fields<T>[0];
  /** The value a normaliser for path P of T receives and returns. */
  export type FieldValue<T, P> = Extract<Fields<T>, [P, unknown]>[1];

  /** A body compared as exact text, without parsing or validation. */
  export interface Text {
    readonly __spectreText: never;
  }
  /** A body compared by its decoded size and SHA-256 digest, at any size, without holding it in memory. */
  export interface Bytes {
    readonly __spectreBytes: never;
  }

  /** The side of a mirror that traffic came from. */
  export type Side = "reference" | "candidate";
  /** Maps either side's payload to the candidate's type. When the types differ, TypeScript narrows the payload by the side. */
  export type Mapping<R, C> = [R, C] extends [C, R]
    ? (payload: C, side: Side) => C
    : (...args: [payload: R, side: "reference"] | [payload: C, side: "candidate"]) => C;

  /**
   * The actions of a protocol whose rules read payloads P. Every rule must end with one action.
   * Map returns Mapped, normalise returns Identity, and compare takes Check.
   */
  export interface Rule<P, Mapped = P, Identity = P, Check = (reference: P, candidate: P) => boolean> {
    /** Maps each side's selected payloads, then applies the later rules to the result. */
    map(mapping: (payload: P, side: Side) => Mapped): void;
    /** Pairs and compares the selected traffic by its payload, or by what normalise returns for it. */
    match(normalise?: (payload: P) => Identity): void;
    /** Pairs the selected traffic by the rule's selector, then checks the paired payloads by the check. */
    compare(check: Check): void;
    /** Never pairs or compares the selected traffic. */
    ignore(): void;
  }
  /** The actions of an egress rule, which may also be optional. Self is the protocol's rule. */
  export interface EgressRule<Self, P, Mapped = P, Identity = P, Check = (reference: P, candidate: P) => boolean>
    extends Rule<P, Mapped, Identity, Check> {
    /** Lets the candidate leave out the reference's selected traffic. Requires a deciding action, never map. */
    optional(): Self;
  }

  /** The proxied service's inbound endpoints. Each protocol adds its own members. */
  export interface Ingress {}
  /** The service's outbound calls to its dependencies. Each protocol adds its own members. */
  export interface Egress {}
  export const ingress: Ingress;
  export const egress: Egress;
  /** Normalises field P of every T, a normalised type; returning undefined removes an optional field. */
  export function field<T extends object, P extends FieldPath<T>>(normalise: (value: FieldValue<T, P>) => FieldValue<T, P>): void;
  /** Declares N, T with some fields made optional, as T's normalised type, and normalises every T. */
  export function message<T extends object, N extends object = T>(normalise?: (value: N | undefined) => N | undefined): void;
  /** Returns the value of a script variable, such as an environment's host name. It throws if the variable is unset. */
  export function variable(name: string): string;
}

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
    /** Lets reference requests expire unquarantined. Requires a deciding action, never map. */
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
  }

  /** Answers requests decoded as T with an R built from claims of the sources' reference responses. */
  export interface EgressHTTPCombination<S, U> {
    /** Each claim takes a source request, waits for the reference's equivalent one, and returns its response. */
    using<T, R extends object>(combine: (request: EgressRequest<T>, claims: ((source: EgressRequest<S>) => ResponseBody<U>)[]) => R): void;
  }

  export interface Egress {
    /** Starts a rule for requests to a dependency matching "<METHOD> <host>/<path>". */
    http(pattern: string): EgressHTTPRule;
  }
}

// Types of the payloads the HTTP server creates itself. Every schema includes them, and
// schemas cannot redeclare their modules.

declare module "spectre.connect" {
  /** A Connect error code. */
  type Code =
    | "canceled"
    | "unknown"
    | "invalid_argument"
    | "deadline_exceeded"
    | "not_found"
    | "already_exists"
    | "permission_denied"
    | "resource_exhausted"
    | "failed_precondition"
    | "aborted"
    | "out_of_range"
    | "unimplemented"
    | "internal"
    | "unavailable"
    | "data_loss"
    | "unauthenticated";

  /** The JSON body of a failed Connect unary response. */
  interface Error {
    code: Code;
    message?: string;
    details?: ErrorDetail[];
  }

  /** One protobuf message attached to a Connect error. */
  interface ErrorDetail {
    /** The message's fully qualified type name. */
    type: string;
    /** The message as base64-encoded protobuf. */
    value: string;
    debug?: unknown;
  }
}

declare module "spectre.http" {
  /** A body as a Bytes match compares it: its decoded size and lower-case hex SHA-256 digest. */
  interface Digest {
    size: number;
    sha256: string;
  }

  /** A dependency request matched as Text, paired by its exact path, query, and text body. */
  interface TextRequest {
    /** The escaped path. */
    path: string;
    /** The encoded query string, without "?". */
    query: string;
    body: string;
  }

  /** A dependency request matched as Bytes, paired by its exact path, query, and body digest. */
  interface BytesRequest {
    /** The escaped path. */
    path: string;
    /** The encoded query string, without "?". */
    query: string;
    body: Digest;
  }
}

// The MySQL part of the spectre script API. It augments the shared Egress interface.
declare module "spectre" {
  /** A value of a MySQL statement or reply, as text, with NULL as null. */
  export type SQLValue = string | null;
  /** A value a script gives a statement, which MySQL reads as text. */
  export type SQLArgument = SQLValue | number | boolean;
  /** A row of a MySQL reply by column name: the AS name, or the column's own name. */
  export type Row = Record<string, SQLValue>;
  /** A statement pattern whose rows are R. MySQL sends every field as text or NULL. */
  export type Statement<R> = [R[keyof R]] extends [SQLValue] ? string : "row fields must be string | null";
  /** One statement pattern per row type in T. */
  export type Statements<T extends object[]> = { [I in keyof T]: Statement<T[I]> };
  /** Claims the reply of each reference statement with these values, and returns its rows. */
  export type Claims<T extends object[]> = { [I in keyof T]: (...values: SQLArgument[]) => T[I][] };
  /** Offers rows as the reply to each candidate statement with the values before them. */
  export type Offers<T extends object[]> = { [I in keyof T]: (...offered: [...values: SQLArgument[], rows: T[I][]]) => void };
  /** A MySQL statement as rules' functions read and return it. */
  export interface MySQLStatement {
    /** The default database the statement runs in. */
    database: string;
    /** The statement's text as sent. A mapped statement is parsed again, so its values are those of its text. */
    statement: string;
    /** The statement's literal values in the order they are written. A match rule pairs by the values its normalise function returns. */
    values: SQLValue[];
  }
  /**
   * Selects the service's MySQL statements by pattern: one statement, written with "?" for each value,
   * whatever its comments or spacing. Rules apply in declaration order, and the first that selects a statement decides.
   * Type arguments name the rows of the pattern's reply, which MySQL sends as text or NULL.
   */
  export interface EgressMySQL {
    <R extends object = Row>(statement: NoInfer<Statement<R>>): EgressMySQLRule<R>;
  }
  /**
   * Says what happens to the statements of one pattern, whose reply has rows R. Map changes only
   * statements, not replies. Match pairs by a statement's database, pattern and values; compare by
   * its database and pattern. The reference's ignored statements run unpaired, with or without a
   * request ID, and the candidate's are quarantined, as nothing answers them.
   */
  export interface EgressMySQLRule<R extends object = Row> extends EgressRule<EgressMySQLRule<R>, MySQLStatement> {
    /** Answers the selected candidate statement from the reference statements that the source patterns select. */
    replaces<T extends object[] = Row[]>(...sources: NoInfer<Statements<T>>): EgressMySQLCombination<R, T>;
    /** Splits the selected reference statement's reply into replies to the candidate's statements of the target patterns. */
    replacedBy<T extends object[] = Row[]>(...targets: NoInfer<Statements<T>>): EgressMySQLSplit<R, T>;
  }
  /** Answers a candidate statement from the reference statements it claims. */
  export interface EgressMySQLCombination<R extends object, T extends object[]> {
    /** Returns a candidate statement's rows from the statement and claims, one per source; a claimed reply answers nothing else. */
    using(combine: (statement: MySQLStatement, claims: Claims<T>) => R[]): void;
  }
  /** Splits a reference statement's reply into replies to the candidate's statements. */
  export interface EgressMySQLSplit<R extends object, T extends object[]> {
    /** Offers each reference reply's parts, one offer per target; a candidate statement claims the part offered with its values. */
    using(split: (statement: MySQLStatement, rows: R[], offers: Offers<T>) => void): void;
  }
  export interface Egress {
    /** The service's MySQL statements. */
    mysql: EgressMySQL;
  }
}

// Types of the payloads the MySQL server creates itself. Every schema includes them, and
// schemas cannot redeclare their modules.

declare module "spectre.mysql" {
  /** What egress pairs a MySQL statement by. */
  interface Pairing {
    key: Key;
    /** The session that a data statement ran under. */
    context?: Context;
    /** How a statement ended its transaction. Ends pair by outcome, and their key holds only the database. */
    outcome?: "commit" | "rollback";
    /** The depth, from 1, of the savepoint a savepoint statement names. Its key holds only the database. */
    savepoint?: number;
    /** Pairs the first statement of a transaction only with the first of another. */
    opens?: boolean;
    /** Pairs a statement only with statements of the same transaction. */
    transaction?: string;
  }

  /** The settings and user variables that a statement ran under. */
  interface Context {
    settings: Settings;
    /** User variables that the connection set with SET, by lower-case name without "@". */
    variables: Record<string, Value | null>;
    /** What the statement's transaction ran with. An autocommitted statement is its own transaction. */
    characteristics: Characteristics;
  }

  /** What a transaction runs with: from START TRANSACTION, else SET TRANSACTION, else the session's. */
  interface Characteristics {
    isolation: Isolation;
    readOnly: boolean;
    consistentSnapshot: boolean;
  }

  type Isolation = "READ-UNCOMMITTED" | "READ-COMMITTED" | "REPEATABLE-READ" | "SERIALIZABLE";

  /** The compared settings, as @@ reads them. A setting the server lacks is absent. */
  interface Settings {
    auto_increment_increment?: bigint;
    auto_increment_offset?: bigint;
    block_encryption_mode?: BlockEncryptionMode;
    character_set_client?: string;
    character_set_connection?: string;
    character_set_results?: string | null;
    character_set_server?: string;
    collation_connection?: string;
    collation_server?: string;
    cte_max_recursion_depth?: bigint;
    default_collation_for_utf8mb4?: string;
    default_storage_engine?: StorageEngine;
    default_table_encryption?: boolean;
    default_tmp_storage_engine?: StorageEngine;
    default_week_format?: bigint;
    div_precision_increment?: bigint;
    explicit_defaults_for_timestamp?: boolean;
    foreign_key_checks?: boolean;
    generated_random_password_length?: bigint;
    group_concat_max_len?: bigint;
    innodb_ft_enable_stopword?: boolean;
    innodb_ft_user_stopword_table?: string | null;
    lc_messages?: string;
    lc_time_names?: string;
    max_heap_table_size?: bigint;
    max_join_size?: bigint;
    max_points_in_geometry?: bigint;
    max_sort_length?: bigint;
    max_sp_recursion_depth?: bigint;
    old_alter_table?: boolean;
    parser_max_mem_size?: bigint;
    require_row_format?: boolean;
    restrict_fk_on_non_standard_key?: boolean;
    resultset_metadata?: "NONE" | "FULL";
    sql_auto_is_null?: boolean;
    sql_big_selects?: boolean;
    sql_mode?: SQLMode[];
    sql_notes?: boolean;
    sql_safe_updates?: boolean;
    sql_select_limit?: bigint;
    sql_warnings?: boolean;
    time_zone?: TimeZone;
    unique_checks?: boolean;
    updatable_views_with_limit?: "NO" | "YES";
    use_secondary_engine?: "OFF" | "ON" | "FORCED";
    windowing_use_high_precision?: boolean;
  }

  type BlockEncryptionMode =
    | "aes-128-cbc"
    | "aes-128-cfb1"
    | "aes-128-cfb128"
    | "aes-128-cfb8"
    | "aes-128-ecb"
    | "aes-128-ofb"
    | "aes-192-cbc"
    | "aes-192-cfb1"
    | "aes-192-cfb128"
    | "aes-192-cfb8"
    | "aes-192-ecb"
    | "aes-192-ofb"
    | "aes-256-cbc"
    | "aes-256-cfb1"
    | "aes-256-cfb128"
    | "aes-256-cfb8"
    | "aes-256-ecb"
    | "aes-256-ofb";

  type StorageEngine =
    | "InnoDB"
    | "MyISAM"
    | "MEMORY"
    | "CSV"
    | "ARCHIVE"
    | "BLACKHOLE"
    | "MRG_MYISAM"
    | "FEDERATED"
    | "PERFORMANCE_SCHEMA"
    | "ndbcluster";

  /** An SQL mode that sql_mode turns on. */
  type SQLMode =
    | "REAL_AS_FLOAT" |
    "PIPES_AS_CONCAT" |
    "ANSI_QUOTES" |
    "IGNORE_SPACE" |
    "ONLY_FULL_GROUP_BY" |
    "NO_UNSIGNED_SUBTRACTION" |
    "NO_DIR_IN_CREATE" |
    "ANSI" |
    "NO_AUTO_VALUE_ON_ZERO" |
    "NO_BACKSLASH_ESCAPES" |
    "STRICT_TRANS_TABLES" |
    "STRICT_ALL_TABLES" |
    "NO_ZERO_IN_DATE" |
    "NO_ZERO_DATE" |
    "ALLOW_INVALID_DATES" |
    "ERROR_FOR_DIVISION_BY_ZERO" |
    "TRADITIONAL" |
    "HIGH_NOT_PRECEDENCE" |
    "NO_ENGINE_SUBSTITUTION" |
    "PAD_CHAR_TO_FULL_LENGTH" |
    "TIME_TRUNCATE_FRACTIONAL";

  type TimeZone = SystemTimeZone | TimeZoneOffset | NamedTimeZone;

  /** The time zone of the server's host. */
  interface SystemTimeZone {
    kind: "system";
  }

  /** A time zone a fixed number of minutes from UTC. */
  interface TimeZoneOffset {
    kind: "offset";
    minutes: number;
  }

  /** A time zone from the server's time zone tables, in lower case, because the server finds zones without regard to case. */
  interface NamedTimeZone {
    kind: "named";
    name: string;
  }

  /** A non-NULL SQL value, typed as MySQL types it. */
  type Value = IntegerValue | DecimalValue | DoubleValue | StringValue;

  interface IntegerValue {
    type: "integer";
    value: bigint;
  }

  /** An exact decimal number, written as MySQL writes it. */
  interface DecimalValue {
    type: "decimal";
    value: string;
  }

  interface DoubleValue {
    type: "double";
    value: number;
  }

  interface StringValue {
    type: "string";
    value: string;
    /** The collation it was given in, which MySQL compares it in. */
    collation: string;
  }

  /** A statement's database, and its text or the pattern it matched with the values. */
  interface Key {
    database: string;
    statement?: string;
    pattern?: string;
    /** Values as text, with NULL as null. */
    values?: (string | null)[];
  }
}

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

// Types of the payloads the Redis server creates itself. Every schema includes them, and
// schemas cannot redeclare their modules.
//
// Arguments are text. One that is not UTF-8, or starts with a NUL, is a NUL followed by its base64.

declare module "spectre.redis" {
  /** What egress pairs a Redis command, or the commands of a MULTI block, by. */
  interface Pairing {
    /** The database the connection had selected. */
    db: number;
    command?: Command;
    /** The commands of a MULTI block, in order, which pair as one. */
    transaction?: Command[];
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

// The StatsD part of the spectre script API. It augments the shared Egress interface.
declare module "spectre" {
  /** A StatsD metric type. Timers, histograms and distributions are compared alike. */
  export type MetricType = "counter" | "gauge" | "timer" | "histogram" | "distribution" | "set";
  /** A series as one side sent it, or as an earlier rule mapped it. A tag without a value has the value "". */
  export interface Metric {
    readonly name: string;
    readonly type: MetricType;
    readonly tags: Readonly<Record<string, string>>;
  }
  /** The series a metric is paired as. Leaving out tags keeps the metric's own; the type is always the metric's. */
  export interface MetricIdentity {
    name: string;
    tags?: Record<string, string>;
  }
  /** The series a metric becomes. Scale multiplies its values. */
  export interface MappedMetric extends MetricIdentity {
    scale?: number;
  }
  /** Selects by a tag's value, or by a function of it, which receives undefined when the tag is absent. */
  type TagSelect = string | ((value: string | undefined) => boolean);
  /** How far a statistic may differ, in fractions of the reference's value: 0.1 is 10%. A bound left out is 0. */
  export interface Tolerance {
    /** Fails when the candidate is more than this fraction above the reference. */
    upper?: number;
    /** Fails when the candidate is more than this fraction below the reference. */
    lower?: number;
    /** Widens both bounds by this amount in the statistic's own units, such as 1 for 1ms of a timer. */
    slack?: number;
  }
  /** The statistics a rule checks in each window. A series is checked on the statistics its type has. */
  export interface MetricComparison {
    /** A counter's total. */
    total?: Tolerance;
    /** A gauge's mean. */
    mean?: Tolerance;
    /** How many distinct members a set has. */
    members?: Tolerance;
    /** How many values a timer, histogram or distribution has. */
    count?: Tolerance;
    /** Percentiles of a timer, histogram or distribution. */
    p50?: Tolerance;
    p75?: Tolerance;
    p90?: Tolerance;
    p95?: Tolerance;
    p99?: Tolerance;
  }
  /** A series' statistics in one window. Only the statistics the series' type has are present, and none of the percentiles when a mapped scale made a value too large for them. */
  export interface MetricStatistics {
    total?: number;
    mean?: number;
    members?: number;
    count?: number;
    p50?: number;
    p75?: number;
    p90?: number;
    p95?: number;
    p99?: number;
  }
  /**
   * Selects metrics of both sides. Rules apply in declaration order; a series that no rule decides is
   * matched. Match expects every statistic to be equal. Compare expects both sides to send the series,
   * and checks the comparison's statistics, or the function of both sides' statistics, in each
   * window. Ignore drops the series from both sides, so they are neither compared nor expected.
   */
  export interface EgressStatsDRule
    extends EgressRule<
      EgressStatsDRule,
      Metric,
      MappedMetric,
      MetricIdentity,
      MetricComparison | ((reference: MetricStatistics, candidate: MetricStatistics) => boolean)
    > {
    /** Narrows the rule to metrics whose tag matches. */
    tag(name: string, select: TagSelect): EgressStatsDRule;
  }
  export interface Egress {
    /** Starts a rule for metrics named like the pattern: "*" matches within a dot-separated segment and "**" across segments. */
    statsd(pattern: string): EgressStatsDRule;
  }
}


// The event part of the spectre script API. It augments the shared Ingress and Egress interfaces.
declare module "spectre" {
  /**
   * Says how the runs of a job that the reference handles reach the candidate, and how their
   * results compare. Rules apply in declaration order, and the first that selects a run's results
   * and is not a map decides. Only types with a rule are shadowed. Every rule must end with an action,
   * and the first rule of a type to name pairs or payload decides them.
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
    /** Lets reference triggers expire unquarantined. Requires a deciding action, never map. */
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

