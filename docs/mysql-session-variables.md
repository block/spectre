# MySQL session variables audit

This is the evidence for the MySQL settings that SPECTRE follows. It lists all
648 system variables of MySQL 8.4.13, read and set in Docker, with the class
that the audit gave each. The settings table in
`internal/protocols/mysql/session/settings.go` is what SPECTRE builds in, and
it has since moved some settings between classes.

| Class | Meaning |
|---|---|
| R | Changes what a statement does or returns, so it is compared. |
| T | Transaction state, which the session follows as characteristics. |
| O | Operational, such as timeouts and buffer sizes, so it is ignored. |
| N | Changes with every statement, or names the connection, so it is not followed. |
| X | Cannot be set for a session, or needs privileges an application lacks. |

| Name | Class | Default | Session settable | Reason |
|---|---|---|---|---|
| `activate_all_roles_on_login` | X | OFF | no | global scope only; SET SESSION rejected |
| `admin_address` | X |  | no | read-only at runtime (startup option or fixed) |
| `admin_port` | X | 33062 | no | read-only at runtime (startup option or fixed) |
| `admin_ssl_ca` | X |  | no | global scope only; SET SESSION rejected |
| `admin_ssl_capath` | X |  | no | global scope only; SET SESSION rejected |
| `admin_ssl_cert` | X |  | no | global scope only; SET SESSION rejected |
| `admin_ssl_cipher` | X |  | no | global scope only; SET SESSION rejected |
| `admin_ssl_crl` | X |  | no | global scope only; SET SESSION rejected |
| `admin_ssl_crlpath` | X |  | no | global scope only; SET SESSION rejected |
| `admin_ssl_key` | X |  | no | global scope only; SET SESSION rejected |
| `admin_tls_ciphersuites` | X |  | no | global scope only; SET SESSION rejected |
| `admin_tls_version` | X | TLSv1.2,TLSv1.3 | no | global scope only; SET SESSION rejected |
| `authentication_policy` | X | *,, | no | global scope only; SET SESSION rejected |
| `auto_generate_certs` | X | ON | no | read-only at runtime (startup option or fixed) |
| `auto_increment_increment` | R | 1 | yes | changes generated auto-increment ids |
| `auto_increment_offset` | R | 1 | yes | changes generated auto-increment ids |
| `autocommit` | T | ON | yes | toggles implicit commit after each statement |
| `automatic_sp_privileges` | X | ON | no | global scope only; SET SESSION rejected |
| `back_log` | X | 151 | no | read-only at runtime (startup option or fixed) |
| `basedir` | X | /usr/ | no | read-only at runtime (startup option or fixed) |
| `big_tables` | O | OFF | yes | temp tables on disk; no visible change |
| `bind_address` | X | * | no | read-only at runtime (startup option or fixed) |
| `binlog_cache_size` | X | 32768 | no | global scope only; SET SESSION rejected |
| `binlog_checksum` | X | CRC32 | no | global scope only; SET SESSION rejected |
| `binlog_direct_non_transactional_updates` | X | OFF | privileged | binlog ordering side effect; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: R |
| `binlog_encryption` | X | OFF | no | global scope only; SET SESSION rejected |
| `binlog_error_action` | X | ABORT_SERVER | no | global scope only; SET SESSION rejected |
| `binlog_expire_logs_auto_purge` | X | ON | no | global scope only; SET SESSION rejected |
| `binlog_expire_logs_seconds` | X | 2592000 | no | global scope only; SET SESSION rejected |
| `binlog_format` | X | ROW | privileged | can make unsafe statements fail; changes binlog contents; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: R |
| `binlog_group_commit_sync_delay` | X | 0 | no | global scope only; SET SESSION rejected |
| `binlog_group_commit_sync_no_delay_count` | X | 0 | no | global scope only; SET SESSION rejected |
| `binlog_gtid_simple_recovery` | X | ON | no | read-only at runtime (startup option or fixed) |
| `binlog_max_flush_queue_time` | X | 0 | no | global scope only; SET SESSION rejected |
| `binlog_order_commits` | X | ON | no | global scope only; SET SESSION rejected |
| `binlog_rotate_encryption_master_key_at_startup` | X | OFF | no | read-only at runtime (startup option or fixed) |
| `binlog_row_event_max_size` | X | 8192 | no | read-only at runtime (startup option or fixed) |
| `binlog_row_image` | X | FULL | privileged | binlog payload only; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: O |
| `binlog_row_metadata` | X | MINIMAL | no | global scope only; SET SESSION rejected |
| `binlog_row_value_options` | X |  | privileged | binlog payload only; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: O |
| `binlog_rows_query_log_events` | X | OFF | privileged | binlog payload only; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: O |
| `binlog_stmt_cache_size` | X | 32768 | no | global scope only; SET SESSION rejected |
| `binlog_transaction_compression` | X | OFF | privileged | binlog payload only; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: O |
| `binlog_transaction_compression_level_zstd` | X | 3 | privileged | binlog payload only; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: O |
| `binlog_transaction_dependency_history_size` | X | 25000 | no | global scope only; SET SESSION rejected |
| `block_encryption_mode` | R | aes-128-ecb | yes | AES_ENCRYPT/AES_DECRYPT output |
| `build_id` | X | 4726643f057e357f9eda31e095cfbde7273e4825 | no | read-only at runtime (startup option or fixed) |
| `bulk_insert_buffer_size` | X | 8388608 | privileged | MyISAM buffer size; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: O |
| `caching_sha2_password_auto_generate_rsa_keys` | X | ON | no | read-only at runtime (startup option or fixed) |
| `caching_sha2_password_digest_rounds` | X | 5000 | no | read-only at runtime (startup option or fixed) |
| `caching_sha2_password_private_key_path` | X | private_key.pem | no | read-only at runtime (startup option or fixed) |
| `caching_sha2_password_public_key_path` | X | public_key.pem | no | read-only at runtime (startup option or fixed) |
| `character_set_client` | R | utf8mb4 | yes | how statement bytes are decoded |
| `character_set_connection` | R | utf8mb4 | yes | literal charset and string comparison |
| `character_set_database` | X | utf8mb4 | privileged | default charset; follows USE to set; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: R |
| `character_set_filesystem` | X | binary | privileged | file name charset for LOAD DATA/INTO OUTFILE; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: R |
| `character_set_results` | R | utf8mb4 | yes | result charset conversion; NULL disables conversion |
| `character_set_server` | R | utf8mb4 | yes | default charset for new schemas and tables |
| `character_set_system` | X | utf8mb3 | no | read-only at runtime (startup option or fixed) |
| `character_sets_dir` | X | /usr/share/mysql-8.4/charsets/ | no | read-only at runtime (startup option or fixed) |
| `check_proxy_users` | X | OFF | no | global scope only; SET SESSION rejected |
| `collation_connection` | R | utf8mb4_0900_ai_ci | yes | string comparison and ordering of literals |
| `collation_database` | R | utf8mb4_0900_ai_ci | yes | default collation; follows USE |
| `collation_server` | R | utf8mb4_0900_ai_ci | yes | default collation for new schemas and tables |
| `completion_type` | T | NO_CHAIN | yes | COMMIT/ROLLBACK may chain or release the connection |
| `concurrent_insert` | X | AUTO | no | global scope only; SET SESSION rejected |
| `connect_timeout` | X | 10 | no | global scope only; SET SESSION rejected |
| `connection_memory_chunk_size` | X | 8192 | privileged | memory accounting granularity; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: O |
| `connection_memory_limit` | X | 18446744073709551615 | privileged | statement fails when the limit is exceeded; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: R |
| `core_file` | X | OFF | no | read-only at runtime (startup option or fixed) |
| `create_admin_listener_thread` | X | OFF | no | read-only at runtime (startup option or fixed) |
| `cte_max_recursion_depth` | R | 1000 | yes | recursive CTE fails past the limit |
| `datadir` | X | /var/lib/mysql/ | no | read-only at runtime (startup option or fixed) |
| `default_collation_for_utf8mb4` | R | utf8mb4_0900_ai_ci | yes | collation chosen for utf8mb4 without COLLATE |
| `default_password_lifetime` | X | 0 | no | global scope only; SET SESSION rejected |
| `default_storage_engine` | R | InnoDB | yes | engine of created tables |
| `default_table_encryption` | R | OFF | yes | encryption of created schemas and tables |
| `default_tmp_storage_engine` | R | InnoDB | yes | engine of created temporary tables |
| `default_week_format` | R | 0 | yes | WEEK() mode |
| `delay_key_write` | X | ON | no | global scope only; SET SESSION rejected |
| `delayed_insert_limit` | X | 100 | no | global scope only; SET SESSION rejected |
| `delayed_insert_timeout` | X | 300 | no | global scope only; SET SESSION rejected |
| `delayed_queue_size` | X | 1000 | no | global scope only; SET SESSION rejected |
| `disabled_storage_engines` | X |  | no | read-only at runtime (startup option or fixed) |
| `disconnect_on_expired_password` | X | ON | no | read-only at runtime (startup option or fixed) |
| `div_precision_increment` | R | 4 | yes | division result scale |
| `end_markers_in_json` | R | OFF | yes | EXPLAIN FORMAT=JSON output |
| `enforce_gtid_consistency` | X | OFF | no | global scope only; SET SESSION rejected |
| `eq_range_index_dive_limit` | R | 200 | yes | plan choice; can reorder unordered results |
| `error_count` | N | 0 | no | warning-style counter; resets each statement |
| `event_scheduler` | X | ON | no | global scope only; SET SESSION rejected |
| `explain_format` | R | TRADITIONAL | yes | EXPLAIN default output format |
| `explain_json_format_version` | R | 1 | yes | EXPLAIN JSON output |
| `explicit_defaults_for_timestamp` | R | ON | yes | TIMESTAMP column defaults and NULL handling |
| `external_user` | N |  | no | per-connection auth identity; NULL without external auth |
| `flush` | X | OFF | no | global scope only; SET SESSION rejected |
| `flush_time` | X | 0 | no | global scope only; SET SESSION rejected |
| `foreign_key_checks` | R | ON | yes | FK enforcement; statements succeed or fail |
| `ft_boolean_syntax` | X | + -><()~*:""&\| | no | global scope only; SET SESSION rejected |
| `ft_max_word_len` | X | 84 | no | read-only at runtime (startup option or fixed) |
| `ft_min_word_len` | X | 4 | no | read-only at runtime (startup option or fixed) |
| `ft_query_expansion_limit` | X | 20 | no | read-only at runtime (startup option or fixed) |
| `ft_stopword_file` | X | (built-in) | no | read-only at runtime (startup option or fixed) |
| `general_log` | X | OFF | no | global scope only; SET SESSION rejected |
| `general_log_file` | X | /var/lib/mysql/2268623fa996.log | no | global scope only; SET SESSION rejected |
| `generated_random_password_length` | R | 20 | yes | length of generated passwords |
| `global_connection_memory_limit` | X | 18446744073709551615 | no | global scope only; SET SESSION rejected |
| `global_connection_memory_tracking` | X | OFF | privileged | memory accounting; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: O |
| `group_concat_max_len` | R | 1024 | yes | GROUP_CONCAT truncates output |
| `group_replication_consistency` | T | BEFORE_ON_PRIMARY_FAILOVER | yes | group replication transaction consistency level |
| `gtid_executed` | N |  | no | changes with every committed GTID transaction; read-only |
| `gtid_executed_compression_period` | X | 0 | no | global scope only; SET SESSION rejected |
| `gtid_mode` | X | OFF | no | global scope only; SET SESSION rejected |
| `gtid_next` | X | AUTOMATIC | privileged | assigns the GTID of the next transaction; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: T |
| `gtid_owned` | N |  | no | GTID held by this connection; empty without GTID transactions |
| `gtid_purged` | X |  | no | global scope only; SET SESSION rejected |
| `have_compress` | X | YES | no | read-only at runtime (startup option or fixed) |
| `have_dynamic_loading` | X | YES | no | read-only at runtime (startup option or fixed) |
| `have_geometry` | X | YES | no | read-only at runtime (startup option or fixed) |
| `have_profiling` | X | YES | no | read-only at runtime (startup option or fixed) |
| `have_query_cache` | X | NO | no | read-only at runtime (startup option or fixed) |
| `have_rtree_keys` | X | YES | no | read-only at runtime (startup option or fixed) |
| `have_statement_timeout` | X | YES | no | read-only at runtime (startup option or fixed) |
| `have_symlink` | X | DISABLED | no | read-only at runtime (startup option or fixed) |
| `histogram_generation_max_mem_size` | X | 20000000 | privileged | ANALYZE TABLE histogram can fail; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: R |
| `host_cache_size` | X | 0 | no | global scope only; SET SESSION rejected |
| `hostname` | X | 2268623fa996 | no | read-only at runtime (startup option or fixed) |
| `identity` | N | 0 | yes | alias of last_insert_id |
| `immediate_server_version` | X | 999999 | privileged | replication applier metadata; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: O |
| `information_schema_stats_expiry` | R | 86400 | yes | staleness of information_schema statistics |
| `init_connect` | X |  | no | global scope only; SET SESSION rejected |
| `init_file` | X |  | no | read-only at runtime (startup option or fixed) |
| `init_replica` | X |  | no | global scope only; SET SESSION rejected |
| `init_slave` | X |  | no | global scope only; SET SESSION rejected |
| `innodb_adaptive_flushing` | X | ON | no | global scope only; SET SESSION rejected |
| `innodb_adaptive_flushing_lwm` | X | 10 | no | global scope only; SET SESSION rejected |
| `innodb_adaptive_hash_index` | X | OFF | no | global scope only; SET SESSION rejected |
| `innodb_adaptive_hash_index_parts` | X | 8 | no | read-only at runtime (startup option or fixed) |
| `innodb_adaptive_max_sleep_delay` | X | 150000 | no | global scope only; SET SESSION rejected |
| `innodb_api_bk_commit_interval` | X | 5 | no | global scope only; SET SESSION rejected |
| `innodb_api_disable_rowlock` | X | OFF | no | read-only at runtime (startup option or fixed) |
| `innodb_api_enable_binlog` | X | OFF | no | read-only at runtime (startup option or fixed) |
| `innodb_api_enable_mdl` | X | OFF | no | read-only at runtime (startup option or fixed) |
| `innodb_api_trx_level` | X | 0 | no | global scope only; SET SESSION rejected |
| `innodb_autoextend_increment` | X | 64 | no | global scope only; SET SESSION rejected |
| `innodb_autoinc_lock_mode` | X | 2 | no | read-only at runtime (startup option or fixed) |
| `innodb_buffer_pool_chunk_size` | X | 134217728 | no | read-only at runtime (startup option or fixed) |
| `innodb_buffer_pool_dump_at_shutdown` | X | ON | no | global scope only; SET SESSION rejected |
| `innodb_buffer_pool_dump_now` | X | OFF | no | global scope only; SET SESSION rejected |
| `innodb_buffer_pool_dump_pct` | X | 25 | no | global scope only; SET SESSION rejected |
| `innodb_buffer_pool_filename` | X | ib_buffer_pool | no | global scope only; SET SESSION rejected |
| `innodb_buffer_pool_in_core_file` | X | OFF | no | global scope only; SET SESSION rejected |
| `innodb_buffer_pool_instances` | X | 1 | no | read-only at runtime (startup option or fixed) |
| `innodb_buffer_pool_load_abort` | X | OFF | no | global scope only; SET SESSION rejected |
| `innodb_buffer_pool_load_at_startup` | X | ON | no | read-only at runtime (startup option or fixed) |
| `innodb_buffer_pool_load_now` | X | OFF | no | global scope only; SET SESSION rejected |
| `innodb_buffer_pool_size` | X | 134217728 | no | global scope only; SET SESSION rejected |
| `innodb_change_buffer_max_size` | X | 25 | no | global scope only; SET SESSION rejected |
| `innodb_change_buffering` | X | none | no | global scope only; SET SESSION rejected |
| `innodb_checksum_algorithm` | X | crc32 | no | global scope only; SET SESSION rejected |
| `innodb_cmp_per_index_enabled` | X | OFF | no | global scope only; SET SESSION rejected |
| `innodb_commit_concurrency` | X | 0 | no | global scope only; SET SESSION rejected |
| `innodb_compression_failure_threshold_pct` | X | 5 | no | global scope only; SET SESSION rejected |
| `innodb_compression_level` | X | 6 | no | global scope only; SET SESSION rejected |
| `innodb_compression_pad_pct_max` | X | 50 | no | global scope only; SET SESSION rejected |
| `innodb_concurrency_tickets` | X | 5000 | no | global scope only; SET SESSION rejected |
| `innodb_data_file_path` | X | ibdata1:12M:autoextend | no | read-only at runtime (startup option or fixed) |
| `innodb_data_home_dir` | X |  | no | read-only at runtime (startup option or fixed) |
| `innodb_ddl_buffer_size` | O | 1048576 | yes | online DDL index build buffer |
| `innodb_ddl_threads` | O | 4 | yes | online DDL index build threads |
| `innodb_deadlock_detect` | X | ON | no | global scope only; SET SESSION rejected |
| `innodb_dedicated_server` | X | OFF | no | read-only at runtime (startup option or fixed) |
| `innodb_default_row_format` | X | dynamic | no | global scope only; SET SESSION rejected |
| `innodb_directories` | X |  | no | read-only at runtime (startup option or fixed) |
| `innodb_disable_sort_file_cache` | X | OFF | no | global scope only; SET SESSION rejected |
| `innodb_doublewrite` | X | ON | no | global scope only; SET SESSION rejected |
| `innodb_doublewrite_batch_size` | X | 0 | no | read-only at runtime (startup option or fixed) |
| `innodb_doublewrite_dir` | X |  | no | read-only at runtime (startup option or fixed) |
| `innodb_doublewrite_files` | X | 2 | no | read-only at runtime (startup option or fixed) |
| `innodb_doublewrite_pages` | X | 128 | no | read-only at runtime (startup option or fixed) |
| `innodb_extend_and_initialize` | X | ON | no | global scope only; SET SESSION rejected |
| `innodb_fast_shutdown` | X | 1 | no | global scope only; SET SESSION rejected |
| `innodb_file_per_table` | X | ON | no | global scope only; SET SESSION rejected |
| `innodb_fill_factor` | X | 100 | no | global scope only; SET SESSION rejected |
| `innodb_flush_log_at_timeout` | X | 1 | no | global scope only; SET SESSION rejected |
| `innodb_flush_log_at_trx_commit` | X | 1 | no | global scope only; SET SESSION rejected |
| `innodb_flush_method` | X | O_DIRECT | no | read-only at runtime (startup option or fixed) |
| `innodb_flush_neighbors` | X | 0 | no | global scope only; SET SESSION rejected |
| `innodb_flush_sync` | X | ON | no | global scope only; SET SESSION rejected |
| `innodb_flushing_avg_loops` | X | 30 | no | global scope only; SET SESSION rejected |
| `innodb_force_load_corrupted` | X | OFF | no | read-only at runtime (startup option or fixed) |
| `innodb_force_recovery` | X | 0 | no | read-only at runtime (startup option or fixed) |
| `innodb_fsync_threshold` | X | 0 | no | global scope only; SET SESSION rejected |
| `innodb_ft_aux_table` | X |  | no | global scope only; SET SESSION rejected |
| `innodb_ft_cache_size` | X | 8000000 | no | read-only at runtime (startup option or fixed) |
| `innodb_ft_enable_diag_print` | X | OFF | no | global scope only; SET SESSION rejected |
| `innodb_ft_enable_stopword` | R | ON | yes | fulltext search results |
| `innodb_ft_max_token_size` | X | 84 | no | read-only at runtime (startup option or fixed) |
| `innodb_ft_min_token_size` | X | 3 | no | read-only at runtime (startup option or fixed) |
| `innodb_ft_num_word_optimize` | X | 2000 | no | global scope only; SET SESSION rejected |
| `innodb_ft_result_cache_limit` | X | 2000000000 | no | global scope only; SET SESSION rejected |
| `innodb_ft_server_stopword_table` | X |  | no | global scope only; SET SESSION rejected |
| `innodb_ft_sort_pll_degree` | X | 2 | no | read-only at runtime (startup option or fixed) |
| `innodb_ft_total_cache_size` | X | 640000000 | no | read-only at runtime (startup option or fixed) |
| `innodb_ft_user_stopword_table` | R |  | yes | fulltext search results |
| `innodb_idle_flush_pct` | X | 100 | no | global scope only; SET SESSION rejected |
| `innodb_io_capacity` | X | 10000 | no | global scope only; SET SESSION rejected |
| `innodb_io_capacity_max` | X | 20000 | no | global scope only; SET SESSION rejected |
| `innodb_lock_wait_timeout` | R | 50 | yes | lock wait fails the statement with an error |
| `innodb_log_buffer_size` | X | 67108864 | no | global scope only; SET SESSION rejected |
| `innodb_log_checksums` | X | ON | no | global scope only; SET SESSION rejected |
| `innodb_log_compressed_pages` | X | ON | no | global scope only; SET SESSION rejected |
| `innodb_log_file_size` | X | 50331648 | no | read-only at runtime (startup option or fixed) |
| `innodb_log_files_in_group` | X | 2 | no | read-only at runtime (startup option or fixed) |
| `innodb_log_group_home_dir` | X | ./ | no | read-only at runtime (startup option or fixed) |
| `innodb_log_spin_cpu_abs_lwm` | X | 80 | no | global scope only; SET SESSION rejected |
| `innodb_log_spin_cpu_pct_hwm` | X | 50 | no | global scope only; SET SESSION rejected |
| `innodb_log_wait_for_flush_spin_hwm` | X | 400 | no | global scope only; SET SESSION rejected |
| `innodb_log_write_ahead_size` | X | 8192 | no | global scope only; SET SESSION rejected |
| `innodb_log_writer_threads` | X | ON | no | global scope only; SET SESSION rejected |
| `innodb_lru_scan_depth` | X | 1024 | no | global scope only; SET SESSION rejected |
| `innodb_max_dirty_pages_pct` | X | 90.000000 | no | global scope only; SET SESSION rejected |
| `innodb_max_dirty_pages_pct_lwm` | X | 10.000000 | no | global scope only; SET SESSION rejected |
| `innodb_max_purge_lag` | X | 0 | no | global scope only; SET SESSION rejected |
| `innodb_max_purge_lag_delay` | X | 0 | no | global scope only; SET SESSION rejected |
| `innodb_max_undo_log_size` | X | 1073741824 | no | global scope only; SET SESSION rejected |
| `innodb_monitor_disable` | X |  | no | global scope only; SET SESSION rejected |
| `innodb_monitor_enable` | X |  | no | global scope only; SET SESSION rejected |
| `innodb_monitor_reset` | X |  | no | global scope only; SET SESSION rejected |
| `innodb_monitor_reset_all` | X |  | no | global scope only; SET SESSION rejected |
| `innodb_old_blocks_pct` | X | 37 | no | global scope only; SET SESSION rejected |
| `innodb_old_blocks_time` | X | 1000 | no | global scope only; SET SESSION rejected |
| `innodb_online_alter_log_max_size` | X | 134217728 | no | global scope only; SET SESSION rejected |
| `innodb_open_files` | X | 4000 | no | read-only at runtime (startup option or fixed) |
| `innodb_optimize_fulltext_only` | X | OFF | no | global scope only; SET SESSION rejected |
| `innodb_page_cleaners` | X | 1 | no | read-only at runtime (startup option or fixed) |
| `innodb_page_size` | X | 16384 | no | read-only at runtime (startup option or fixed) |
| `innodb_parallel_read_threads` | O | 4 | yes | speed of parallel scans only |
| `innodb_print_all_deadlocks` | X | OFF | no | global scope only; SET SESSION rejected |
| `innodb_print_ddl_logs` | X | OFF | no | global scope only; SET SESSION rejected |
| `innodb_purge_batch_size` | X | 300 | no | global scope only; SET SESSION rejected |
| `innodb_purge_rseg_truncate_frequency` | X | 128 | no | global scope only; SET SESSION rejected |
| `innodb_purge_threads` | X | 1 | no | read-only at runtime (startup option or fixed) |
| `innodb_random_read_ahead` | X | OFF | no | global scope only; SET SESSION rejected |
| `innodb_read_ahead_threshold` | X | 56 | no | global scope only; SET SESSION rejected |
| `innodb_read_io_threads` | X | 8 | no | read-only at runtime (startup option or fixed) |
| `innodb_read_only` | X | OFF | no | read-only at runtime (startup option or fixed) |
| `innodb_redo_log_archive_dirs` | X |  | no | global scope only; SET SESSION rejected |
| `innodb_redo_log_capacity` | X | 104857600 | no | global scope only; SET SESSION rejected |
| `innodb_redo_log_encrypt` | X | OFF | no | global scope only; SET SESSION rejected |
| `innodb_replication_delay` | X | 0 | no | global scope only; SET SESSION rejected |
| `innodb_rollback_on_timeout` | X | OFF | no | read-only at runtime (startup option or fixed) |
| `innodb_rollback_segments` | X | 128 | no | global scope only; SET SESSION rejected |
| `innodb_segment_reserve_factor` | X | 12.500000 | no | global scope only; SET SESSION rejected |
| `innodb_sort_buffer_size` | X | 1048576 | no | read-only at runtime (startup option or fixed) |
| `innodb_spin_wait_delay` | X | 6 | no | global scope only; SET SESSION rejected |
| `innodb_spin_wait_pause_multiplier` | X | 50 | no | global scope only; SET SESSION rejected |
| `innodb_stats_auto_recalc` | X | ON | no | global scope only; SET SESSION rejected |
| `innodb_stats_include_delete_marked` | X | OFF | no | global scope only; SET SESSION rejected |
| `innodb_stats_method` | X | nulls_equal | no | global scope only; SET SESSION rejected |
| `innodb_stats_on_metadata` | X | OFF | no | global scope only; SET SESSION rejected |
| `innodb_stats_persistent` | X | ON | no | global scope only; SET SESSION rejected |
| `innodb_stats_persistent_sample_pages` | X | 20 | no | global scope only; SET SESSION rejected |
| `innodb_stats_transient_sample_pages` | X | 8 | no | global scope only; SET SESSION rejected |
| `innodb_status_output` | X | OFF | no | global scope only; SET SESSION rejected |
| `innodb_status_output_locks` | X | OFF | no | global scope only; SET SESSION rejected |
| `innodb_strict_mode` | X | ON | privileged | DDL warnings become errors; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: R |
| `innodb_sync_array_size` | X | 1 | no | read-only at runtime (startup option or fixed) |
| `innodb_sync_spin_loops` | X | 30 | no | global scope only; SET SESSION rejected |
| `innodb_table_locks` | T | ON | yes | LOCK TABLES with autocommit=0 takes InnoDB locks |
| `innodb_temp_data_file_path` | X | ibtmp1:12M:autoextend | no | read-only at runtime (startup option or fixed) |
| `innodb_temp_tablespaces_dir` | X | ./#innodb_temp/ | no | read-only at runtime (startup option or fixed) |
| `innodb_thread_concurrency` | X | 0 | no | global scope only; SET SESSION rejected |
| `innodb_thread_sleep_delay` | X | 10000 | no | global scope only; SET SESSION rejected |
| `innodb_tmpdir` | X |  | privileged | temp directory for online ALTER; needs FILE; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: O |
| `innodb_undo_directory` | X | ./ | no | read-only at runtime (startup option or fixed) |
| `innodb_undo_log_encrypt` | X | OFF | no | global scope only; SET SESSION rejected |
| `innodb_undo_log_truncate` | X | ON | no | global scope only; SET SESSION rejected |
| `innodb_undo_tablespaces` | X | 2 | no | global scope only; SET SESSION rejected |
| `innodb_use_fdatasync` | X | ON | no | global scope only; SET SESSION rejected |
| `innodb_use_native_aio` | X | ON | no | read-only at runtime (startup option or fixed) |
| `innodb_validate_tablespace_paths` | X | ON | no | read-only at runtime (startup option or fixed) |
| `innodb_version` | X | 8.4.13 | no | read-only at runtime (startup option or fixed) |
| `innodb_write_io_threads` | X | 4 | no | read-only at runtime (startup option or fixed) |
| `insert_id` | N | 0 | yes | next AUTO_INCREMENT value; reset to 0 after one statement |
| `interactive_timeout` | O | 28800 | yes | idle timeout for interactive clients |
| `internal_tmp_mem_storage_engine` | X | TempTable | privileged | internal temp table engine; MEMORY can fill; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: R |
| `join_buffer_size` | R | 262144 | yes | join algorithm; can reorder unordered results |
| `keep_files_on_create` | R | OFF | yes | MyISAM CREATE fails if data file exists |
| `key_buffer_size` | X | 8388608 | no | global scope only; SET SESSION rejected |
| `key_cache_age_threshold` | X | 300 | no | global scope only; SET SESSION rejected |
| `key_cache_block_size` | X | 1024 | no | global scope only; SET SESSION rejected |
| `key_cache_division_limit` | X | 100 | no | global scope only; SET SESSION rejected |
| `keyring_operations` | X | ON | no | global scope only; SET SESSION rejected |
| `large_files_support` | X | ON | no | read-only at runtime (startup option or fixed) |
| `large_page_size` | X | 0 | no | read-only at runtime (startup option or fixed) |
| `large_pages` | X | OFF | no | read-only at runtime (startup option or fixed) |
| `last_insert_id` | N | 0 | yes | set by inserts; per connection state |
| `lc_messages` | R | en_US | yes | language of error and warning text |
| `lc_messages_dir` | X | /usr/share/mysql-8.4/ | no | read-only at runtime (startup option or fixed) |
| `lc_time_names` | R | en_US | yes | DAYNAME/MONTHNAME/DATE_FORMAT language |
| `license` | X | GPL | no | read-only at runtime (startup option or fixed) |
| `local_infile` | X | OFF | no | global scope only; SET SESSION rejected |
| `lock_wait_timeout` | R | 31536000 | yes | metadata lock wait fails the statement |
| `locked_in_memory` | X | OFF | no | read-only at runtime (startup option or fixed) |
| `log_bin` | X | ON | no | read-only at runtime (startup option or fixed) |
| `log_bin_basename` | X | /var/lib/mysql/binlog | no | read-only at runtime (startup option or fixed) |
| `log_bin_index` | X | /var/lib/mysql/binlog.index | no | read-only at runtime (startup option or fixed) |
| `log_bin_trust_function_creators` | X | OFF | no | global scope only; SET SESSION rejected |
| `log_error` | X | stderr | no | read-only at runtime (startup option or fixed) |
| `log_error_services` | X | log_filter_internal; log_sink_internal | no | global scope only; SET SESSION rejected |
| `log_error_suppression_list` | X |  | no | global scope only; SET SESSION rejected |
| `log_error_verbosity` | X | 2 | no | global scope only; SET SESSION rejected |
| `log_output` | X | FILE | no | global scope only; SET SESSION rejected |
| `log_queries_not_using_indexes` | X | OFF | no | global scope only; SET SESSION rejected |
| `log_raw` | X | OFF | no | global scope only; SET SESSION rejected |
| `log_replica_updates` | X | ON | no | read-only at runtime (startup option or fixed) |
| `log_slave_updates` | X | ON | no | read-only at runtime (startup option or fixed) |
| `log_slow_admin_statements` | X | OFF | no | global scope only; SET SESSION rejected |
| `log_slow_extra` | X | OFF | no | global scope only; SET SESSION rejected |
| `log_slow_replica_statements` | X | OFF | no | global scope only; SET SESSION rejected |
| `log_slow_slave_statements` | X | OFF | no | global scope only; SET SESSION rejected |
| `log_statements_unsafe_for_binlog` | X | ON | no | global scope only; SET SESSION rejected |
| `log_throttle_queries_not_using_indexes` | X | 0 | no | global scope only; SET SESSION rejected |
| `log_timestamps` | X | UTC | no | global scope only; SET SESSION rejected |
| `long_query_time` | O | 10.000000 | yes | slow log threshold |
| `low_priority_updates` | X | OFF | privileged | write scheduling priority; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: O |
| `lower_case_file_system` | X | OFF | no | read-only at runtime (startup option or fixed) |
| `lower_case_table_names` | X | 0 | no | read-only at runtime (startup option or fixed) |
| `mandatory_roles` | X |  | no | global scope only; SET SESSION rejected |
| `master_verify_checksum` | X | OFF | no | global scope only; SET SESSION rejected |
| `max_allowed_packet` | X | 67108864 | no | session value read-only; SET GLOBAL only |
| `max_binlog_cache_size` | X | 18446744073709547520 | no | global scope only; SET SESSION rejected |
| `max_binlog_size` | X | 1073741824 | no | global scope only; SET SESSION rejected |
| `max_binlog_stmt_cache_size` | X | 18446744073709547520 | no | global scope only; SET SESSION rejected |
| `max_connect_errors` | X | 100 | no | global scope only; SET SESSION rejected |
| `max_connections` | X | 151 | no | global scope only; SET SESSION rejected |
| `max_delayed_threads` | X | 20 | privileged | INSERT DELAYED removed; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: O |
| `max_digest_length` | X | 1024 | no | read-only at runtime (startup option or fixed) |
| `max_error_count` | X | 1024 | privileged | limits number of stored warnings; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: R |
| `max_execution_time` | R | 0 | yes | kills SELECT past the limit with an error |
| `max_heap_table_size` | R | 16777216 | yes | MEMORY table full error |
| `max_insert_delayed_threads` | X | 20 | privileged | INSERT DELAYED removed; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: O |
| `max_join_size` | R | 18446744073709551615 | yes | rejects large joins with an error |
| `max_length_for_sort_data` | R | 4096 | yes | filesort algorithm; can reorder ties |
| `max_points_in_geometry` | R | 65536 | yes | geometry function error past the limit |
| `max_prepared_stmt_count` | X | 16382 | no | global scope only; SET SESSION rejected |
| `max_relay_log_size` | X | 0 | no | global scope only; SET SESSION rejected |
| `max_seeks_for_key` | R | 18446744073709551615 | yes | plan choice; can reorder unordered results |
| `max_sort_length` | R | 1024 | yes | bytes compared when sorting; changes order |
| `max_sp_recursion_depth` | R | 0 | yes | stored procedure recursion error |
| `max_user_connections` | X | 0 | no | session value read-only; SET GLOBAL only |
| `max_write_lock_count` | X | 18446744073709551615 | no | global scope only; SET SESSION rejected |
| `min_examined_row_limit` | X | 0 | privileged | slow log filter; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: O |
| `myisam_data_pointer_size` | X | 6 | no | global scope only; SET SESSION rejected |
| `myisam_max_sort_file_size` | X | 9223372036853727232 | no | global scope only; SET SESSION rejected |
| `myisam_mmap_size` | X | 18446744073709551615 | no | read-only at runtime (startup option or fixed) |
| `myisam_recover_options` | X | OFF | no | read-only at runtime (startup option or fixed) |
| `myisam_sort_buffer_size` | O | 8388608 | yes | MyISAM index build buffer |
| `myisam_stats_method` | R | nulls_unequal | yes | MyISAM index statistics feed the optimizer |
| `myisam_use_mmap` | X | OFF | no | global scope only; SET SESSION rejected |
| `mysql_native_password_proxy_users` | X | OFF | no | global scope only; SET SESSION rejected |
| `mysqlx_bind_address` | X | * | no | read-only at runtime (startup option or fixed) |
| `mysqlx_compression_algorithms` | X | DEFLATE_STREAM,LZ4_MESSAGE,ZSTD_STREAM | no | global scope only; SET SESSION rejected |
| `mysqlx_connect_timeout` | X | 30 | no | global scope only; SET SESSION rejected |
| `mysqlx_deflate_default_compression_level` | X | 3 | no | global scope only; SET SESSION rejected |
| `mysqlx_deflate_max_client_compression_level` | X | 5 | no | global scope only; SET SESSION rejected |
| `mysqlx_document_id_unique_prefix` | X | 0 | no | global scope only; SET SESSION rejected |
| `mysqlx_enable_hello_notice` | X | ON | no | global scope only; SET SESSION rejected |
| `mysqlx_idle_worker_thread_timeout` | X | 60 | no | global scope only; SET SESSION rejected |
| `mysqlx_interactive_timeout` | X | 28800 | no | global scope only; SET SESSION rejected |
| `mysqlx_lz4_default_compression_level` | X | 2 | no | global scope only; SET SESSION rejected |
| `mysqlx_lz4_max_client_compression_level` | X | 8 | no | global scope only; SET SESSION rejected |
| `mysqlx_max_allowed_packet` | X | 67108864 | no | global scope only; SET SESSION rejected |
| `mysqlx_max_connections` | X | 100 | no | global scope only; SET SESSION rejected |
| `mysqlx_min_worker_threads` | X | 2 | no | global scope only; SET SESSION rejected |
| `mysqlx_port` | X | 33060 | no | read-only at runtime (startup option or fixed) |
| `mysqlx_port_open_timeout` | X | 0 | no | read-only at runtime (startup option or fixed) |
| `mysqlx_read_timeout` | O | 30 | yes | X Protocol only |
| `mysqlx_socket` | X | /var/run/mysqld/mysqlx.sock | no | read-only at runtime (startup option or fixed) |
| `mysqlx_ssl_ca` | X |  | no | read-only at runtime (startup option or fixed) |
| `mysqlx_ssl_capath` | X |  | no | read-only at runtime (startup option or fixed) |
| `mysqlx_ssl_cert` | X |  | no | read-only at runtime (startup option or fixed) |
| `mysqlx_ssl_cipher` | X |  | no | read-only at runtime (startup option or fixed) |
| `mysqlx_ssl_crl` | X |  | no | read-only at runtime (startup option or fixed) |
| `mysqlx_ssl_crlpath` | X |  | no | read-only at runtime (startup option or fixed) |
| `mysqlx_ssl_key` | X |  | no | read-only at runtime (startup option or fixed) |
| `mysqlx_wait_timeout` | O | 28800 | yes | X Protocol only |
| `mysqlx_write_timeout` | O | 60 | yes | X Protocol only |
| `mysqlx_zstd_default_compression_level` | X | 3 | no | global scope only; SET SESSION rejected |
| `mysqlx_zstd_max_client_compression_level` | X | 11 | no | global scope only; SET SESSION rejected |
| `net_buffer_length` | X | 16384 | no | session value read-only; SET GLOBAL only |
| `net_read_timeout` | O | 30 | yes | network read timeout; aborts only stalled clients |
| `net_retry_count` | O | 10 | yes | network retry count |
| `net_write_timeout` | O | 60 | yes | network write timeout; aborts only stalled clients |
| `ngram_token_size` | X | 2 | no | read-only at runtime (startup option or fixed) |
| `offline_mode` | X | OFF | no | global scope only; SET SESSION rejected |
| `old_alter_table` | R | OFF | yes | ALTER TABLE algorithm and locking |
| `open_files_limit` | X | 20480 | no | read-only at runtime (startup option or fixed) |
| `optimizer_max_subgraph_pairs` | R | 100000 | yes | plan choice; can reorder unordered results |
| `optimizer_prune_level` | R | 1 | yes | plan choice; can reorder unordered results |
| `optimizer_search_depth` | R | 62 | yes | plan choice; can reorder unordered results |
| `optimizer_switch` | R | index_merge=on,index_merge_union=on,index_merge_sort_union=on,index_merge_intersection=on,engine_condition_pushdown=on,index_condition_pushdown=on,mrr=on,mrr_cost_based=on,block_nested_loop=on,batched_key_access=off,materialization=on,semijoin=on,loosescan=on,firstmatch=on,duplicateweedout=on,subquery_materialization_cost_based=on,use_index_extensions=on,condition_fanout_filter=on,derived_merge=on,use_invisible_indexes=off,skip_scan=on,hash_join=on,subquery_to_derived=off,prefer_ordering_index=on,hypergraph_optimizer=off,derived_condition_pushdown=on,hash_set_operations=on | yes | plan choice; can reorder unordered results and change index use |
| `optimizer_trace` | O | enabled=off,one_line=off | yes | diagnostic trace only |
| `optimizer_trace_features` | O | greedy_search=on,range_optimizer=on,dynamic_range=on,repeated_subselect=on | yes | diagnostic trace only |
| `optimizer_trace_limit` | O | 1 | yes | diagnostic trace only |
| `optimizer_trace_max_mem_size` | O | 1048576 | yes | diagnostic trace only |
| `optimizer_trace_offset` | O | -1 | yes | diagnostic trace only |
| `original_commit_timestamp` | X | 36028797018963968 | privileged | replication applier metadata; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: O |
| `original_server_version` | X | 999999 | privileged | replication applier metadata; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: O |
| `parser_max_mem_size` | R | 18446744073709551615 | yes | statement fails when parser memory exceeded |
| `partial_revokes` | X | OFF | no | global scope only; SET SESSION rejected |
| `password_history` | X | 0 | no | global scope only; SET SESSION rejected |
| `password_require_current` | X | OFF | no | global scope only; SET SESSION rejected |
| `password_reuse_interval` | X | 0 | no | global scope only; SET SESSION rejected |
| `performance_schema` | X | ON | no | read-only at runtime (startup option or fixed) |
| `performance_schema_accounts_size` | X | -1 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_digests_size` | X | 10000 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_error_size` | X | 5566 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_events_stages_history_long_size` | X | 10000 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_events_stages_history_size` | X | 10 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_events_statements_history_long_size` | X | 10000 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_events_statements_history_size` | X | 10 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_events_transactions_history_long_size` | X | 10000 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_events_transactions_history_size` | X | 10 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_events_waits_history_long_size` | X | 10000 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_events_waits_history_size` | X | 10 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_hosts_size` | X | -1 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_max_cond_classes` | X | 150 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_max_cond_instances` | X | -1 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_max_digest_length` | X | 1024 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_max_digest_sample_age` | X | 60 | no | global scope only; SET SESSION rejected |
| `performance_schema_max_file_classes` | X | 80 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_max_file_handles` | X | 32768 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_max_file_instances` | X | -1 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_max_index_stat` | X | -1 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_max_logger_classes` | X | 80 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_max_memory_classes` | X | 470 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_max_metadata_locks` | X | -1 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_max_meter_classes` | X | 30 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_max_metric_classes` | X | 600 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_max_mutex_classes` | X | 350 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_max_mutex_instances` | X | -1 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_max_prepared_statements_instances` | X | -1 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_max_program_instances` | X | -1 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_max_rwlock_classes` | X | 100 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_max_rwlock_instances` | X | -1 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_max_socket_classes` | X | 10 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_max_socket_instances` | X | -1 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_max_sql_text_length` | X | 1024 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_max_stage_classes` | X | 175 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_max_statement_classes` | X | 220 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_max_statement_stack` | X | 10 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_max_table_handles` | X | -1 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_max_table_instances` | X | -1 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_max_table_lock_stat` | X | -1 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_max_thread_classes` | X | 100 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_max_thread_instances` | X | -1 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_session_connect_attrs_size` | X | 512 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_setup_actors_size` | X | -1 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_setup_objects_size` | X | -1 | no | read-only at runtime (startup option or fixed) |
| `performance_schema_show_processlist` | X | OFF | no | global scope only; SET SESSION rejected |
| `performance_schema_users_size` | X | -1 | no | read-only at runtime (startup option or fixed) |
| `persist_only_admin_x509_subject` | X |  | no | read-only at runtime (startup option or fixed) |
| `persist_sensitive_variables_in_plaintext` | X | ON | no | read-only at runtime (startup option or fixed) |
| `persisted_globals_load` | X | ON | no | read-only at runtime (startup option or fixed) |
| `pid_file` | X | /var/run/mysqld/mysqld.pid | no | read-only at runtime (startup option or fixed) |
| `plugin_dir` | X | /usr/lib64/mysql/plugin/ | no | read-only at runtime (startup option or fixed) |
| `port` | X | 3306 | no | read-only at runtime (startup option or fixed) |
| `preload_buffer_size` | X | 32768 | privileged | MyISAM index preload buffer; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: O |
| `print_identified_with_as_hex` | R | OFF | yes | SHOW CREATE USER output |
| `profiling` | O | OFF | yes | SHOW PROFILE data only |
| `profiling_history_size` | O | 15 | yes | SHOW PROFILE data only |
| `protocol_compression_algorithms` | X | zlib,zstd,uncompressed | no | global scope only; SET SESSION rejected |
| `protocol_version` | X | 10 | no | read-only at runtime (startup option or fixed) |
| `proxy_user` | N |  | no | per-connection auth identity; NULL without proxy users |
| `pseudo_replica_mode` | X | OFF | privileged | replication applier flag; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: O |
| `pseudo_slave_mode` | X | OFF | privileged | replication applier flag; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: O |
| `pseudo_thread_id` | N | (dynamic) | privileged | connection id; privileged to set |
| `query_alloc_block_size` | O | 8192 | yes | memory allocation |
| `query_prealloc_size` | O | 8192 | yes | memory allocation |
| `rand_seed1` | N | 0 | yes | seeds RAND(); reads back 0 |
| `rand_seed2` | N | 0 | yes | seeds RAND(); reads back 0 |
| `range_alloc_block_size` | O | 4096 | yes | memory allocation |
| `range_optimizer_max_mem_size` | R | 8388608 | yes | plan choice; can reorder unordered results |
| `rbr_exec_mode` | R | STRICT | yes | IDEMPOTENT hides row event errors |
| `read_buffer_size` | O | 131072 | yes | scan buffer size |
| `read_only` | X | OFF | no | global scope only; SET SESSION rejected |
| `read_rnd_buffer_size` | O | 262144 | yes | sorted read buffer size |
| `regexp_stack_limit` | X | 8000000 | no | global scope only; SET SESSION rejected |
| `regexp_time_limit` | X | 32 | no | global scope only; SET SESSION rejected |
| `relay_log` | X | 2268623fa996-relay-bin | no | read-only at runtime (startup option or fixed) |
| `relay_log_basename` | X | /var/lib/mysql/2268623fa996-relay-bin | no | read-only at runtime (startup option or fixed) |
| `relay_log_index` | X | /var/lib/mysql/2268623fa996-relay-bin.index | no | read-only at runtime (startup option or fixed) |
| `relay_log_purge` | X | ON | no | global scope only; SET SESSION rejected |
| `relay_log_recovery` | X | OFF | no | read-only at runtime (startup option or fixed) |
| `relay_log_space_limit` | X | 0 | no | read-only at runtime (startup option or fixed) |
| `replica_allow_batching` | X | ON | no | global scope only; SET SESSION rejected |
| `replica_checkpoint_group` | X | 512 | no | global scope only; SET SESSION rejected |
| `replica_checkpoint_period` | X | 300 | no | global scope only; SET SESSION rejected |
| `replica_compressed_protocol` | X | OFF | no | global scope only; SET SESSION rejected |
| `replica_exec_mode` | X | STRICT | no | global scope only; SET SESSION rejected |
| `replica_load_tmpdir` | X | /tmp | no | read-only at runtime (startup option or fixed) |
| `replica_max_allowed_packet` | X | 1073741824 | no | global scope only; SET SESSION rejected |
| `replica_net_timeout` | X | 60 | no | global scope only; SET SESSION rejected |
| `replica_parallel_type` | X | LOGICAL_CLOCK | no | global scope only; SET SESSION rejected |
| `replica_parallel_workers` | X | 4 | no | global scope only; SET SESSION rejected |
| `replica_pending_jobs_size_max` | X | 134217728 | no | global scope only; SET SESSION rejected |
| `replica_preserve_commit_order` | X | ON | no | global scope only; SET SESSION rejected |
| `replica_skip_errors` | X | OFF | no | read-only at runtime (startup option or fixed) |
| `replica_sql_verify_checksum` | X | ON | no | global scope only; SET SESSION rejected |
| `replica_transaction_retries` | X | 10 | no | global scope only; SET SESSION rejected |
| `replica_type_conversions` | X |  | no | global scope only; SET SESSION rejected |
| `replication_optimize_for_static_plugin_config` | X | OFF | no | global scope only; SET SESSION rejected |
| `replication_sender_observe_commit_only` | X | OFF | no | global scope only; SET SESSION rejected |
| `report_host` | X |  | no | read-only at runtime (startup option or fixed) |
| `report_password` | X |  | no | read-only at runtime (startup option or fixed) |
| `report_port` | X | 3306 | no | read-only at runtime (startup option or fixed) |
| `report_user` | X |  | no | read-only at runtime (startup option or fixed) |
| `require_row_format` | R | OFF | yes | statement-based DML fails when ON |
| `require_secure_transport` | X | OFF | no | global scope only; SET SESSION rejected |
| `restrict_fk_on_non_standard_key` | R | ON | yes | DDL fails when FK uses a non-unique key |
| `resultset_metadata` | R | FULL | yes | result set metadata sent to the client |
| `rpl_read_size` | X | 8192 | no | global scope only; SET SESSION rejected |
| `rpl_stop_replica_timeout` | X | 31536000 | no | global scope only; SET SESSION rejected |
| `rpl_stop_slave_timeout` | X | 31536000 | no | global scope only; SET SESSION rejected |
| `schema_definition_cache` | X | 256 | no | global scope only; SET SESSION rejected |
| `secondary_engine_cost_threshold` | R | 100000.000000 | yes | plan choice between engines |
| `secure_file_priv` | X | /var/lib/mysql-files/ | no | read-only at runtime (startup option or fixed) |
| `select_into_buffer_size` | X | 131072 | privileged | SELECT INTO buffer; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: O |
| `select_into_disk_sync` | O | OFF | yes | SELECT INTO fsync behaviour |
| `select_into_disk_sync_delay` | X | 0 | privileged | SELECT INTO fsync delay; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: O |
| `server_id` | X | 1 | no | global scope only; SET SESSION rejected |
| `server_id_bits` | X | 32 | no | global scope only; SET SESSION rejected |
| `server_uuid` | X | 0bdd1f3c-e9fe-11f1-9cd3-060b0e89c319 | no | read-only at runtime (startup option or fixed) |
| `session_track_gtids` | O | OFF | yes | OK packet tracking only |
| `session_track_schema` | O | ON | yes | OK packet tracking only |
| `session_track_state_change` | O | OFF | yes | OK packet tracking only |
| `session_track_system_variables` | O | time_zone,autocommit,character_set_client,character_set_results,character_set_connection | yes | OK packet tracking only |
| `session_track_transaction_info` | O | OFF | yes | OK packet tracking only |
| `set_operations_buffer_size` | O | 262144 | yes | memory for hashed UNION/EXCEPT |
| `sha256_password_auto_generate_rsa_keys` | X | ON | no | read-only at runtime (startup option or fixed) |
| `sha256_password_private_key_path` | X | private_key.pem | no | read-only at runtime (startup option or fixed) |
| `sha256_password_proxy_users` | X | OFF | no | global scope only; SET SESSION rejected |
| `sha256_password_public_key_path` | X | public_key.pem | no | read-only at runtime (startup option or fixed) |
| `show_create_table_skip_secondary_engine` | R | OFF | yes | SHOW CREATE TABLE output |
| `show_create_table_verbosity` | R | OFF | yes | SHOW CREATE TABLE output |
| `show_gipk_in_create_table_and_information_schema` | R | ON | yes | hidden primary key visibility |
| `skip_external_locking` | X | ON | no | read-only at runtime (startup option or fixed) |
| `skip_name_resolve` | X | ON | no | read-only at runtime (startup option or fixed) |
| `skip_networking` | X | OFF | no | read-only at runtime (startup option or fixed) |
| `skip_replica_start` | X | OFF | no | read-only at runtime (startup option or fixed) |
| `skip_show_database` | X | OFF | no | read-only at runtime (startup option or fixed) |
| `skip_slave_start` | X | OFF | no | read-only at runtime (startup option or fixed) |
| `slave_allow_batching` | X | ON | no | global scope only; SET SESSION rejected |
| `slave_checkpoint_group` | X | 512 | no | global scope only; SET SESSION rejected |
| `slave_checkpoint_period` | X | 300 | no | global scope only; SET SESSION rejected |
| `slave_compressed_protocol` | X | OFF | no | global scope only; SET SESSION rejected |
| `slave_exec_mode` | X | STRICT | no | global scope only; SET SESSION rejected |
| `slave_load_tmpdir` | X | /tmp | no | read-only at runtime (startup option or fixed) |
| `slave_max_allowed_packet` | X | 1073741824 | no | global scope only; SET SESSION rejected |
| `slave_net_timeout` | X | 60 | no | global scope only; SET SESSION rejected |
| `slave_parallel_type` | X | LOGICAL_CLOCK | no | global scope only; SET SESSION rejected |
| `slave_parallel_workers` | X | 4 | no | global scope only; SET SESSION rejected |
| `slave_pending_jobs_size_max` | X | 134217728 | no | global scope only; SET SESSION rejected |
| `slave_preserve_commit_order` | X | ON | no | global scope only; SET SESSION rejected |
| `slave_skip_errors` | X | OFF | no | read-only at runtime (startup option or fixed) |
| `slave_sql_verify_checksum` | X | ON | no | global scope only; SET SESSION rejected |
| `slave_transaction_retries` | X | 10 | no | global scope only; SET SESSION rejected |
| `slave_type_conversions` | X |  | no | global scope only; SET SESSION rejected |
| `slow_launch_time` | X | 2 | no | global scope only; SET SESSION rejected |
| `slow_query_log` | X | OFF | no | global scope only; SET SESSION rejected |
| `slow_query_log_file` | X | /var/lib/mysql/2268623fa996-slow.log | no | global scope only; SET SESSION rejected |
| `socket` | X | /var/run/mysqld/mysqld.sock | no | read-only at runtime (startup option or fixed) |
| `sort_buffer_size` | R | 262144 | yes | filesort can fail with out of sort memory when too small |
| `source_verify_checksum` | X | OFF | no | global scope only; SET SESSION rejected |
| `sql_auto_is_null` | R | OFF | yes | WHERE id IS NULL matches last inserted row |
| `sql_big_selects` | R | ON | yes | large SELECT rejected with an error |
| `sql_buffer_result` | O | OFF | yes | buffers results; no visible change |
| `sql_generate_invisible_primary_key` | X | OFF | privileged | created tables get a hidden primary key; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: R |
| `sql_log_bin` | X | ON | privileged | skips binary log so replicas diverge; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: R |
| `sql_log_off` | X | OFF | privileged | general log only; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: O |
| `sql_mode` | R | ONLY_FULL_GROUP_BY,STRICT_TRANS_TABLES,NO_ZERO_IN_DATE,NO_ZERO_DATE,ERROR_FOR_DIVISION_BY_ZERO,NO_ENGINE_SUBSTITUTION | yes | syntax, strictness and value semantics |
| `sql_notes` | R | ON | yes | note-level warnings |
| `sql_quote_show_create` | R | ON | yes | SHOW CREATE output quoting |
| `sql_replica_skip_counter` | X | 0 | no | global scope only; SET SESSION rejected |
| `sql_require_primary_key` | X | OFF | privileged | CREATE TABLE fails without a primary key; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: R |
| `sql_safe_updates` | R | OFF | yes | UPDATE and DELETE without key are rejected |
| `sql_select_limit` | R | 18446744073709551615 | yes | silently truncates SELECT results |
| `sql_slave_skip_counter` | X | 0 | no | global scope only; SET SESSION rejected |
| `sql_warnings` | R | OFF | yes | single-row INSERT warnings |
| `ssl_ca` | X | ca.pem | no | global scope only; SET SESSION rejected |
| `ssl_capath` | X |  | no | global scope only; SET SESSION rejected |
| `ssl_cert` | X | server-cert.pem | no | global scope only; SET SESSION rejected |
| `ssl_cipher` | X |  | no | global scope only; SET SESSION rejected |
| `ssl_crl` | X |  | no | global scope only; SET SESSION rejected |
| `ssl_crlpath` | X |  | no | global scope only; SET SESSION rejected |
| `ssl_fips_mode` | X | OFF | no | read-only at runtime (startup option or fixed) |
| `ssl_key` | X | server-key.pem | no | global scope only; SET SESSION rejected |
| `ssl_session_cache_mode` | X | ON | no | global scope only; SET SESSION rejected |
| `ssl_session_cache_timeout` | X | 300 | no | global scope only; SET SESSION rejected |
| `statement_id` | N | (dynamic) | no | increments with every statement |
| `stored_program_cache` | X | 256 | no | global scope only; SET SESSION rejected |
| `stored_program_definition_cache` | X | 256 | no | global scope only; SET SESSION rejected |
| `super_read_only` | X | OFF | no | global scope only; SET SESSION rejected |
| `sync_binlog` | X | 1 | no | global scope only; SET SESSION rejected |
| `sync_master_info` | X | 10000 | no | global scope only; SET SESSION rejected |
| `sync_relay_log` | X | 10000 | no | global scope only; SET SESSION rejected |
| `sync_relay_log_info` | X | 10000 | no | global scope only; SET SESSION rejected |
| `sync_source_info` | X | 10000 | no | global scope only; SET SESSION rejected |
| `system_time_zone` | X | UTC | no | read-only at runtime (startup option or fixed) |
| `table_definition_cache` | X | 2000 | no | global scope only; SET SESSION rejected |
| `table_encryption_privilege_check` | X | OFF | no | global scope only; SET SESSION rejected |
| `table_open_cache` | X | 4000 | no | global scope only; SET SESSION rejected |
| `table_open_cache_instances` | X | 16 | no | read-only at runtime (startup option or fixed) |
| `tablespace_definition_cache` | X | 256 | no | global scope only; SET SESSION rejected |
| `temptable_max_mmap` | X | 0 | no | global scope only; SET SESSION rejected |
| `temptable_max_ram` | X | 1073741824 | no | global scope only; SET SESSION rejected |
| `temptable_use_mmap` | X | OFF | no | global scope only; SET SESSION rejected |
| `terminology_use_previous` | R | NONE | yes | output of SHOW and I_S uses old terms |
| `thread_cache_size` | X | 9 | no | global scope only; SET SESSION rejected |
| `thread_handling` | X | one-thread-per-connection | no | read-only at runtime (startup option or fixed) |
| `thread_stack` | X | 1048576 | no | read-only at runtime (startup option or fixed) |
| `time_zone` | R | SYSTEM | yes | NOW(), TIMESTAMP conversion, CONVERT_TZ |
| `timestamp` | N | (dynamic) | yes | tracks wall clock unless SET; SET freezes NOW() |
| `tls_certificates_enforced_validation` | X | OFF | no | read-only at runtime (startup option or fixed) |
| `tls_ciphersuites` | X |  | no | global scope only; SET SESSION rejected |
| `tls_version` | X | TLSv1.2,TLSv1.3 | no | global scope only; SET SESSION rejected |
| `tmp_table_size` | O | 16777216 | yes | temp table spill threshold |
| `tmpdir` | X | /tmp | no | read-only at runtime (startup option or fixed) |
| `transaction_alloc_block_size` | O | 8192 | yes | memory allocation |
| `transaction_allow_batching` | T | OFF | yes | NDB batches statements within a transaction |
| `transaction_isolation` | T | REPEATABLE-READ | yes | isolation level of the session |
| `transaction_prealloc_size` | O | 4096 | yes | memory allocation |
| `transaction_read_only` | T | OFF | yes | session default access mode |
| `unique_checks` | R | ON | yes | unique index enforcement |
| `updatable_views_with_limit` | R | YES | yes | UPDATE through view with LIMIT: error or warning |
| `use_secondary_engine` | R | ON | yes | routes queries to secondary engine; FORCED can fail |
| `version` | X | 8.4.13 | no | read-only at runtime (startup option or fixed) |
| `version_comment` | X | MySQL Community Server - GPL | no | read-only at runtime (startup option or fixed) |
| `version_compile_machine` | X | aarch64 | no | read-only at runtime (startup option or fixed) |
| `version_compile_os` | X | Linux | no | read-only at runtime (startup option or fixed) |
| `version_compile_zlib` | X | 1.3.2 | no | read-only at runtime (startup option or fixed) |
| `version_with_update` | X | 8.4.13.0 | no | read-only at runtime (startup option or fixed) |
| `wait_timeout` | O | 28800 | yes | idle timeout |
| `warning_count` | N | 0 | no | warning counter; resets each statement (SHOW/diagnostic statements excepted) |
| `windowing_use_high_precision` | R | ON | yes | window function numeric precision |
| `xa_detach_on_prepare` | X | ON | privileged | XA transaction detaches from session at XA PREPARE; needs SESSION_VARIABLES_ADMIN, SYSTEM_VARIABLES_ADMIN or SUPER; class if allowed: T |
