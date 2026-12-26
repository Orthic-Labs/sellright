# Migrations runbook

Migrations are SQL files in `engine/internal/migrations/sql`, built into the `sellright-engine` binary. Only `sellright-engine migrate` applies them, with the schema owner's credential in `DATABASE_URL`. Serving and the worker only check the schema.

## Adding a migration

1. Write `engine/internal/migrations/sql/<NNNN>_<name>.sql` by hand. Separate statements with `--> statement-breakpoint`.
2. Append it to `meta/_journal.json`. The runner applies the journal, not the folder:

   ```json
   { "idx": <next>, "version": "7", "when": <epoch-ms>, "tag": "<filename-without-.sql>", "breakpoints": true }
   ```

   `when` must be greater than the previous entry's: only entries newer than the newest applied one run.
3. Add the file's line to `engine/internal/migrations/testdata/applied.txt` (`sha256sum <file>`).
4. Run `pnpm engine:build`, then test ([engine/README.md](../../engine/README.md)).

Never edit a migration that has been applied anywhere, and never rewrite ledger hashes. Ship a new file. A test compares every file with `applied.txt`.

## One run at a time, DDL fails fast

A run takes one advisory lock (key `0x53524d494752`). A second run waits for it, for up to 15 minutes. Migration connections use `lock_timeout = 5s`, so DDL that cannot get its table lock fails with `MigrationLockTimeoutError` instead of stalling requests. Find the blocker in `pg_stat_activity` and run again. A setting given in the URL wins.

## Expand, then contract

`sellright-engine host` updates go back to the previous release when a step fails, and they keep the database. So every migration must work with the previous release's code. Do not, in the same release:

- drop or rename a column, table or enum value that the previous release uses;
- add a `NOT NULL` column without a default;
- narrow a type or add a constraint that old rows or old writes can break;
- change what an existing column means.

Expand in release N, move readers in N+1, and drop the old shape in N+2 at the earliest. A test refuses drops, renames, type changes and new `NOT NULL` rules, unless the file has the line `-- contract: unused since <version>`, naming the first release that no longer touches the old shape.

## Notes on existing files

- `0057_email_change_outbox_dedupe` preserves `magic_link` token kinds issued by older consumers.
- `0067_subscription_policy_reconcile` is a forward repair of the subscription policy.
- `0069_resolver_role_ownership` hands the two cross-store resolver functions to `sellright_resolver` when that role exists, and does nothing otherwise. See the [role runbook](postgres-app-role.md#resolver-role).
- `0095_migration_journal_probe` lets the runtime role read how far the journal is, without access to schema `drizzle`.
- `0097_admin_mfa`: before going back past it, run `sellright-engine totp-secrets --decrypt`.
- `0132_store_secret_services`: an engine from before it does not see keys of Listmonk, SheerID or a shop's own Turnstile that were saved
  or moved (`sellright-engine store-keys --apply`) after it. Run that command only once going back is no longer needed.

## Bootstrap settings

`sellright-engine bootstrap` also accepts `BOOTSTRAP_STORE_URL`, the store's public storefront URL (`store.config.storefrontUrl`). Gateway return URLs and email links are built from it.
