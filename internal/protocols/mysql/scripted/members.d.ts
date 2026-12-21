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
  /** Says what happens to the statements of one pattern, whose reply has rows R. */
  export interface EgressMySQLRule<R extends object = Row> {
    /** Lets reference statements here that no candidate statement claims in the match window expire unquarantined. */
    optional(): EgressMySQLRule<R>;
    /** Maps each side's selected statements, then applies the later rules to the result. Replies are not mapped. */
    map(mapping: Mapping<MySQLStatement, MySQLStatement>): void;
    /** Pairs the selected statements exactly, or by what normalise returns for each: its database, statement pattern and values. */
    match(normalise?: (statement: MySQLStatement) => MySQLStatement): void;
    /** Pairs the selected statements by database and pattern, then checks the paired statements by the function. */
    compare(check: (reference: MySQLStatement, candidate: MySQLStatement) => boolean): void;
    /** Never pairs the reference's selected statements, with or without a request ID. The candidate's are quarantined, as nothing answers them. */
    ignore(): void;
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
