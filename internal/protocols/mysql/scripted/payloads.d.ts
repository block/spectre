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
