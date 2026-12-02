# Session/transaction state effects catalogue (MySQL 8.4.13, verified in Docker unless marked DOC or UNVERIFIED)

This is the evidence for the statement effects that SPECTRE's MySQL session
follows. The session in `internal/protocols/mysql/session` is what SPECTRE
builds in.

Manual pages (https://dev.mysql.com/doc/refman/8.4/en/): commit.html, implicit-commit.html, savepoint.html,
lock-tables.html, set-transaction.html, set-variable.html, set-names.html, set-character-set.html, xa-states.html,
xa-statements.html, lock-instance-for-backup.html, flush.html, optimizer-hints.html (SET_VAR), server-system-variables.html
(completion_type, autocommit), sql-prepared-statements.html, locking-functions.html, user-variables.html,
create-temporary-table.html, information-functions.html (LAST_INSERT_ID), kill.html, get-diagnostics.html, handler.html,
session-state-tracking.html. C API: mysql-reset-connection.html, mysql-change-user.html.
Protocol (https://dev.mysql.com/doc/dev/mysql-server/latest/): page_protocol_com_reset_connection.html,
page_protocol_com_change_user.html, page_protocol_com_set_option.html, page_protocol_com_quit.html,
page_protocol_com_stmt_reset.html, page_protocol_basic_ok_packet.html.

## Hidden states the proxy must carry (beyond the obvious)
- in-transaction flag (set when a statement first touches a transactional table, NOT by SET autocommit=0)
- autocommit
- session access mode / isolation (SET SESSION TRANSACTION, SET [SESSION] transaction_isolation / transaction_read_only)
- pending ONE-SHOT next-transaction characteristics (SET TRANSACTION ..., SET @@transaction_isolation=...)
- current transaction characteristics (needed for AND CHAIN)
- savepoint set (names), XA state (NONE/ACTIVE/IDLE/PREPARED), LOCK TABLES held, FTWRL held, LOCK INSTANCE held
- completion_type (changes meaning of COMMIT/ROLLBACK, can disconnect)
- charset vars, collation_connection; session sysvars; user vars; current DB; temp tables; prepared stmts (SQL and COM_STMT);
  GET_LOCK locks (counted); HANDLER handles; last_insert_id / insert_id; diagnostics area (warnings, found_rows, row_count)
- roles active (SET ROLE), resource group, sql_log_bin
- server reports in OK packet: status flags (IN_TRANS 0x1, AUTOCOMMIT 0x2, IN_TRANS_READONLY 0x2000, UNVERIFIED values from source
  knowledge, not the dev doc page) plus session trackers (session_track_state_change, _system_variables, _schema,
  _transaction_info) -- see session-state-tracking.html. Recommend using these as ground truth rather than parsing only.

## 1. Transaction control
| Statement | Effect | Implicit commit | Errors / notes |
|---|---|---|---|
| BEGIN [WORK] | starts txn | commits open txn first (verified); releases LOCK TABLES locks; keeps FTWRL; deletes savepoints | no modifiers allowed: BEGIN READ ONLY, BEGIN WITH CONSISTENT SNAPSHOT -> 1064 |
| START TRANSACTION [READ ONLY|READ WRITE|WITH CONSISTENT SNAPSHOT [, ...]] | same as BEGIN + characteristics | before only | READ ONLY, READ WRITE together -> 1064 syntax error (manual: "not permitted"). Repeats of same characteristic accepted. WCS under non-RR isolation: warning 138, ignored. Session default read-only makes plain START TRANSACTION read-only; explicit READ WRITE overrides. |
| READ ONLY txn | writes to permanent tables -> 1792 (25006) "Cannot execute statement in a READ ONLY transaction." CREATE TEMPORARY TABLE and ALTER on temp -> 1792 also; DML on existing temp table allowed (DOC) | | GET_LOCK allowed |
| COMMIT [WORK] [AND [NO] CHAIN] [[NO] RELEASE] | ends txn | n/a | order is CHAIN then RELEASE: `ROLLBACK AND NO RELEASE` is a syntax error (1064); `ROLLBACK NO RELEASE` and `COMMIT AND NO CHAIN NO RELEASE` valid |
| ROLLBACK [WORK] [...same...] | ends txn, deletes savepoints, keeps LOCK TABLES locks, does not restore LAST_INSERT_ID | | |
| AND CHAIN | new txn starts at once with SAME isolation + access mode as the txn just ended (verified via performance_schema.events_transactions_current: session isolation changed mid-txn was NOT used by the chained txn; it was used by the next plain COMMIT AND CHAIN) | | COMMIT AND CHAIN with NO open txn still starts a txn (verified, even autocommit=1) |
| completion_type | 0/NO_CHAIN default; 1/CHAIN; 2/RELEASE. SET with numbers or quoted names; unquoted RELEASE -> 1064; value 3 -> 1231 | | With 1: plain COMMIT/ROLLBACK chain. With 2: COMMIT or ROLLBACK (even with no open txn!) closes the connection after (verified). `COMMIT AND NO CHAIN` does not cancel RELEASE; needs NO RELEASE. Explicit `COMMIT RELEASE` disconnects under 0. |
| SAVEPOINT x | sets; duplicate name replaces old one (new position in order) | none | outside a txn (autocommit=1) accepted but vanishes (ROLLBACK TO -> 1305). Accepted right after SET autocommit=0. |
| ROLLBACK [WORK] TO [SAVEPOINT] x | undoes to x; x kept; later savepoints deleted | none | 1305 (42000) "SAVEPOINT x does not exist" |
| RELEASE SAVEPOINT x | removes x only | none | 1305 if missing |
| savepoints deleted by | COMMIT, ROLLBACK (no TO), BEGIN/START TRANSACTION, any implicit commit (CREATE TABLE etc. verified); NOT by CREATE TEMPORARY TABLE | | stored fn/trigger get own savepoint level (DOC) |
| SET autocommit = 0/1/OFF/ON/true/DEFAULT, @@autocommit, SESSION autocommit | | commits only when value goes 0->1 (verified: BEGIN;INSERT;SET autocommit=1 when already 1 -> txn stays open, rollback works). 0->0 and 1->1 no commit. | value 2 -> 1231. Does not start a txn. Does not release LOCK TABLES. In XA ACTIVE: 0->1 -> 1399. |
| autocommit=0 txn start | starts at first statement touching a transactional table (even if it then errors, e.g. dup key); SET TRANSACTION still allowed after SET autocommit=0, SELECT 1, SET @x, COMMIT | | |
| LOCK TABLES t [AS a] READ [LOCAL]|WRITE, ... | replaces held table locks | commits first (before only). | other tables -> 1100 "was not locked"; write to READ-locked -> 1099; temp tables exempt; not preparable; not in stored programs |
| UNLOCK TABLES | releases | commits only if LOCK TABLES locks held; not after FTWRL; no-op otherwise (verified) | |
| LOCK TABLES + txn | COMMIT/ROLLBACK/ SET autocommit=1 do not release locks (verified). BEGIN/START TRANSACTION release them. Manual: use SET autocommit=0, LOCK TABLES, COMMIT, UNLOCK TABLES | | FLUSH TABLES WITH READ LOCK while LOCK TABLES held -> 1192 |
| LOCK INSTANCE FOR BACKUP / UNLOCK INSTANCE | session-bound shared backup lock, released at disconnect | NO implicit commit either way (verified) | not preparable (1295); allowed in XA ACTIVE |
| FLUSH TABLES WITH READ LOCK | session-bound global read lock | COMMITS first (verified, manual: FLUSH commits) | own writes then fail 1223; BEGIN does not release it; UNLOCK TABLES releases it, no commit. Second FTWRL while holding: ok. |
| FLUSH TABLES t WITH READ LOCK, FLUSH TABLES, FLUSH PRIVILEGES, FLUSH STATUS | | all commit (verified) | FLUSH t WITH READ LOCK errors if LOCK TABLES active (DOC) |

## 2. Implicit commit list (manual implicit-commit.html) + verified extras
Commit BEFORE, and (except txn-control and locking statements) AFTER:
 DDL: ALTER EVENT/FUNCTION/PROCEDURE/SERVER/TABLE/TABLESPACE/VIEW; CREATE DATABASE/EVENT/FUNCTION/INDEX/PROCEDURE/ROLE/SERVER/
 SPATIAL REFERENCE SYSTEM/TABLE/TABLESPACE/TRIGGER/VIEW; DROP DATABASE/EVENT/FUNCTION/INDEX/PROCEDURE/ROLE/SERVER/SRS/TABLE/
 TABLESPACE/TRIGGER/VIEW; INSTALL PLUGIN; RENAME TABLE; TRUNCATE TABLE; UNINSTALL PLUGIN.
 Exceptions: CREATE/DROP TEMPORARY TABLE (and CREATE TEMPORARY TABLE ... SELECT / LIKE) do NOT commit; ALTER, CREATE INDEX, TRUNCATE, RENAME on a temp table DO commit (verified).
 mysql-schema: ALTER USER, CREATE USER, DROP USER, GRANT, RENAME USER, REVOKE, SET PASSWORD.
 Txn-control/locking: BEGIN, LOCK TABLES, SET autocommit=1 (if not already 1), START TRANSACTION, UNLOCK TABLES (only if LOCK TABLES locks held). No second commit after these.
 Data loading: LOAD DATA (NDB only; InnoDB none).
 Admin: ANALYZE TABLE, CACHE INDEX, CHECK TABLE, FLUSH, LOAD INDEX INTO CACHE, OPTIMIZE TABLE, REPAIR TABLE, RESET (not RESET PERSIST).
 Replication: START REPLICA, STOP REPLICA, RESET REPLICA, CHANGE REPLICATION SOURCE TO.
Verified commits NOT named in the manual list: SET DEFAULT ROLE, GRANT/REVOKE role, ALTER DATABASE, CREATE/DROP RESOURCE GROUP,
 INSTALL/UNINSTALL COMPONENT, ALTER INSTANCE ROTATE INNODB MASTER KEY, RESTART, RESET BINARY LOGS AND GTIDS (covered by RESET), CREATE ROLE.
Verified NO commit: SET GLOBAL/PERSIST/transaction defaults, RESET PERSIST, SET ROLE, SET RESOURCE GROUP, PURGE BINARY LOGS, CHECKSUM TABLE,
 SELECT ... FOR UPDATE, DO, KILL, HELP, EXPLAIN, SHOW, USE, SET NAMES, SET user var, PREPARE/DEALLOCATE, GET_LOCK, SAVEPOINT stmts, HANDLER, LOCK INSTANCE.
Timing: the commit happens BEFORE execution and survives a later failure of the statement (verified: CREATE TABLE existing, ALTER missing table,
 DROP missing, GRANT failing 1410, LOCK TABLES missing). A syntax error (1064) or "No database selected" (1046, CREATE EVENT/TRIGGER/FUNCTION with no DB) does NOT commit.
EXECUTE of a prepared DDL commits like the DDL (verified). CALL itself does not commit, but statements inside a procedure do, including START TRANSACTION
 and ROLLBACK acting on the CALLER's txn (verified).
Inside XA ACTIVE any implicit-committing statement -> 1399 XAER_RMFAIL (DOC). Observed also: BEGIN, START TRANSACTION, XA START, CREATE TABLE, LOCK TABLES, COMMIT, ROLLBACK all 1399 in ACTIVE.

## 3. SET forms (verified unless noted)
- `SET [SESSION|LOCAL] v=x`, `@@SESSION.v`, `@@LOCAL.v`, `@@v`, bare `v`: session scope (SET never touches global with these). Multiple assignments: last scope keyword carries to following bare names; @@ prefixes apply to one var only (DOC).
- GLOBAL/@@GLOBAL./PERSIST/PERSIST_ONLY: no session effect, no commit, privileges (DOC). SET GLOBAL on session-only var -> 1228; SESSION on global-only -> 1229 (DOC).
- `= DEFAULT` sets session value to the GLOBAL value.
- SET @u=expr / `:=`; `SELECT @a:=3`, `SELECT x INTO @v`, `DO @f:=9` all set user vars (verified); evaluation order undefined (DOC).
- SET NAMES cs [COLLATE c]: client=connection=results=cs; collation_connection = c or cs default (verified).
- SET CHARACTER SET cs / SET CHARSET cs: client=results=cs; connection=character_set_DATABASE, collation_connection=collation_database (verified; depends on current DB!). DEFAULT -> server GLOBAL defaults (utf8mb4 here), not the handshake charset (verified).
- SET character_set_connection=x also resets collation_connection to x's default; SET collation_connection=y sets character_set_connection to match (verified). character_set_results=NULL allowed. ucs2/utf16/utf32 as client charset -> 1231.
- SET TRANSACTION (no keyword, one-shot) / `SET @@transaction_isolation=..` / `SET @@transaction_read_only=..` (NOTE: the @@ form is also ONE-SHOT, per manual; verified: variable still reads old value while the next txn uses the new): inside a txn -> ERROR 1568 (25001) "Transaction characteristics can't be changed while a transaction is in progress". Applies to the next txn only; consumed when that txn ends. In autocommit mode it is consumed by the first successful statement on a transactional table; a failed (read-only error) or table-less SELECT statement does not consume it (verified).
- SET SESSION TRANSACTION ..., SET SESSION transaction_isolation=..., SET transaction_isolation=.. (bare), SET @@session.transaction_isolation: allowed inside txn, no effect on the running txn, apply to later txns (verified; bare form is session scope, unlike @@var).
- SET GLOBAL TRANSACTION: allowed in txn, no session effect, no commit (verified).
- sql_log_bin: `SET [SESSION] sql_log_bin` inside a txn -> 1694 (HY000) "Cannot modify @@session.sql_log_bin inside a transaction". Not settable by SET_VAR.
- SET PASSWORD: commits (listed). SET ROLE: changes active roles, no commit; failures 3530 when not granted. SET DEFAULT ROLE: commits (not in manual list). SET RESOURCE GROUP: session thread attribute, no commit.
- SET_VAR hint `/*+ SET_VAR(var=val) */` after SELECT/INSERT/UPDATE/DELETE/REPLACE keyword: per-statement session override restored after statement (verified for time_zone, max_execution_time, foreign_key_checks, sql_mode). NOT permitted (warning 3637, ignored): sql_log_bin, transaction_isolation, transaction_read_only, autocommit, character_set_results (verified). Hint is in statement text so SHOW WARNINGS/@@var inside the same statement see it. Not valid in subqueries (DOC).
- Stored procedures: SET of session vars inside CALL persists after CALL (@user vars, autocommit, SET NAMES: verified) EXCEPT sql_mode, which is restored to the caller's value at routine exit (verified). Temp tables created inside persist.

## 4. Other session-state statements
- USE db: changes current DB, no commit (verified); failed USE (1049) leaves DB unchanged. Not preparable.
- Temp tables: see section 2. ROLLBACK does not undo create/drop; inside XA -> 4091 error when xa_detach_on_prepare=ON; in READ ONLY txn CREATE TEMPORARY -> 1792.
- PREPARE/EXECUTE/DEALLOCATE PREPARE: session-scoped; re-PREPARE same name replaces; DEALLOCATE missing -> 1243. Preparable (verified): COMMIT, ROLLBACK, SET (autocommit, TRANSACTION, vars, NAMES, PASSWORD, DEFAULT ROLE, RESOURCE GROUP, @a), FLUSH, DO, KILL, CREATE TEMPORARY TABLE, DDL.
  NOT preparable (1295): START TRANSACTION, BEGIN, SAVEPOINT, ROLLBACK TO, RELEASE SAVEPOINT, LOCK TABLES, UNLOCK TABLES, LOCK INSTANCE, USE, XA, HANDLER. The same restriction applies to COM_STMT_PREPARE (same error text). So EXECUTE can hide COMMIT/ROLLBACK/SET autocommit/SET NAMES.
- GET_LOCK/RELEASE_LOCK/RELEASE_ALL_LOCKS: session scope, many per session, counted per name (two GET_LOCK k1 need two RELEASE), survive COMMIT/ROLLBACK/BEGIN (verified); released at disconnect, reset.
- HANDLER OPEN [AS]/READ/CLOSE: session handles, survive COMMIT/BEGIN/UNLOCK TABLES (verified); READ while LOCK TABLES held -> 1192; closed by reset.
- DO: evaluates expression (may assign vars, call GET_LOCK).
- KILL [CONNECTION|QUERY] id: no state change on the caller. KILL QUERY on own session -> 1317, txn and connection survive (verified). KILL on own connection disconnects, txn rolled back (verified). Killing another session rolls back its txn (disconnect rule, DOC lock-tables.html).
- LAST_INSERT_ID(expr): sets value remembered for later LAST_INSERT_ID(); ROLLBACK does not restore; failed insert leaves undefined; SET LAST_INSERT_ID=n / SET INSERT_ID=n are sysvars changing state; explicit non-magic id leaves it unchanged; procedures: value persists after CALL, functions/triggers restore (DOC).
- Diagnostics area: SHOW WARNINGS/SHOW ERRORS/GET DIAGNOSTICS/@@warning_count/FOUND_ROWS()/ROW_COUNT() depend on the previous statement. SET @x, BEGIN, COMMIT, USE all clear it (verified). SHOW WARNINGS, SHOW COUNT(*) WARNINGS, GET DIAGNOSTICS do not (verified); `SELECT @@warning_count` reads then the SELECT itself resets. ROW_COUNT after SELECT is -1.
- session sysvars via SELECT: none; but `SELECT ... INTO @v` sets user vars.

## 5. XA (verified)
XA START|BEGIN xid [JOIN|RESUME] -> ACTIVE; XA END -> IDLE; XA PREPARE -> PREPARED; XA COMMIT xid [ONE PHASE]; XA ROLLBACK; XA RECOVER [CONVERT XID].
- XA START inside open local txn -> 1400 (XAE09) XAER_OUTSIDE; txn stays open. XA START needs no open txn.
- ACTIVE: BEGIN/START TRANSACTION/XA START/CREATE TABLE/LOCK TABLES/COMMIT/ROLLBACK -> 1399 XAER_RMFAIL "...in the ACTIVE state"; SET TRANSACTION -> 1568; SET autocommit 0->1 -> 1399; SET autocommit=1 when already 1 ok; SET SESSION TRANSACTION, SAVEPOINT, FTWRL, LOCK INSTANCE accepted; CREATE TEMPORARY TABLE -> 4091.
- IDLE: table DML, BEGIN, XA START, plain XA COMMIT (needs ONE PHASE) -> 1399 "...IDLE state"; table-less SELECT ok.
- PREPARED: with default xa_detach_on_prepare=ON the transaction detaches from the session at PREPARE; session can start a new txn; any session can XA COMMIT/ROLLBACK it (verified: BEGIN;INSERT;COMMIT right after XA PREPARE worked, XA RECOVER shows it). With OFF it stays bound (DOC).
- Disconnect in ACTIVE/IDLE rolls back; PREPARED survives (DOC for PREPARED; UNVERIFIED for ACTIVE/IDLE rollback).

## 6. Protocol commands
- COM_QUIT: closes; open txn rolled back (verified via CLI exit; protocol page silent).
- COM_RESET_CONNECTION (0x1F) (verified via `mysql` CLI `resetconnection`): rolls back txn (verified), autocommit back to global, session sysvars to GLOBAL values incl. charsets (utf8mb4, i.e. NOT the handshake charset), time_zone, sql_mode; user vars gone; temp tables dropped; prepared stmts gone (1243); GET_LOCK locks released; HANDLER closed; LAST_INSERT_ID 0; session AND one-shot transaction characteristics reset (RR/RW); LOCK TABLES locks released (DOC); query attributes cleared (DOC). Current DATABASE() was retained in the CLI test (CLI may re-select: UNVERIFIED at wire level; manual silent). Does not re-authenticate; user/roles unchanged; connection attributes unchanged (not documented).
- COM_CHANGE_USER (0x11) (DOC; not run): re-auth, ALWAYS ROLLBACK, drops temp tables, unlocks tables, resets session vars to global, closes HANDLERs, releases GET_LOCK and prepared statements; user vars reset (protocol page); sets default DB to the supplied db (NULL = none); carries charset + connection attributes; on failure user/db unchanged but whether reset still happened is UNDOCUMENTED. LAST_INSERT_ID and charset effects not stated in docs.
- COM_INIT_DB (0x02): same as USE; no commit (SQL USE verified; wire command UNVERIFIED).
- COM_SET_OPTION (0x1A): only MYSQL_OPTION_MULTI_STATEMENTS_ON/OFF; per connection (page). Enum values 0/1 from source knowledge: UNVERIFIED. Affects whether one COM_QUERY may contain several statements.
- COM_PING (0x0E): no state change, no commit (UNVERIFIED; not documented on a fetched page).
- COM_STMT_PREPARE/EXECUTE/CLOSE/RESET/SEND_LONG_DATA/FETCH: server-side stmt handles are session state (released at reset/change user/disconnect). COM_STMT_RESET clears long data and closes cursor (page). Same preparable-statement limits as SQL PREPARE (1295). Executing a prepared DDL commits (SQL EXECUTE verified; wire UNVERIFIED but same engine).
- COM_PROCESS_KILL (0x0C): doc page returned 404; deprecated/removed - UNVERIFIED; use KILL statement.
- Handshake: charset byte (low 8 bits of collation id) in HandshakeResponse41 initialises character_set_client/connection/results and collation_connection (UNVERIFIED in dev doc; documented only by effect: after COM_RESET_CONNECTION they revert to server globals, verified). Connection attributes sent once (handshake) and again on COM_CHANGE_USER; read-only afterwards. CLIENT_FOUND_ROWS capability changes ROW_COUNT semantics (info-functions page).
