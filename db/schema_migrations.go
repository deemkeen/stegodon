package db

import (
	"database/sql"
	"fmt"
	"log/slog"
)

// Startup migrations come in two kinds:
//
//   - Schema steps (CREATE TABLE/INDEX IF NOT EXISTS, ADD COLUMN) are idempotent and
//     cheap, so they run on every start. That way a schema change can never be
//     skipped, e.g. after restoring an older backup.
//   - Data migrations (backfills, one-off cleanups, seeding, key conversion) can be
//     slow on large databases or must not repeat (seeding would bring back info boxes
//     an admin deleted). They run once and are recorded by name in schema_migrations.
//     A failed data migration is not recorded and is retried on the next start.
//
// Names are permanent: never rename or reuse one, add a new name instead.

const sqlCreateSchemaMigrationsTable = `CREATE TABLE IF NOT EXISTS schema_migrations(
	name TEXT PRIMARY KEY,
	applied_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
)`

// Names of data migrations.
const (
	migrationBackfillObjectURIs          = "0001_backfill_activity_object_uris"
	migrationBackfillReplyCounts         = "0002_backfill_reply_counts"
	migrationFixOrphanedUpdates          = "0003_fix_orphaned_update_activities"
	migrationSeedInfoBoxes               = "0004_seed_default_info_boxes"
	migrationForeignKeyOrphans           = "0005_cleanup_foreign_key_orphans"
	migrationKeysToPKCS8                 = "0006_keys_pkcs1_to_pkcs8"
	migrationDuplicateFollows            = "0007_duplicate_follows"
	migrationLocalReplyCounts            = "0008_local_reply_counts"
	migrationBackfillActivitiesInReplyTo = "0009_backfill_activities_in_reply_to"
	migrationBackfillActivitiesObjectURL = "0010_backfill_activities_object_url"
	migrationBackfillActivitiesObjectURI = "0011_backfill_activities_object_uri"
	migrationIncrementalVacuum           = "0012_incremental_vacuum"
)

type execQuerier interface {
	Exec(query string, args ...any) (sql.Result, error)
	QueryRow(query string, args ...any) *sql.Row
}

func migrationApplied(q execQuerier, name string) (bool, error) {
	if _, err := q.Exec(sqlCreateSchemaMigrationsTable); err != nil {
		return false, fmt.Errorf("failed to create schema_migrations: %w", err)
	}
	var count int
	if err := q.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE name = ?`, name).Scan(&count); err != nil {
		return false, err
	}
	return count > 0, nil
}

func markMigrationApplied(q execQuerier, name string) error {
	_, err := q.Exec(`INSERT OR IGNORE INTO schema_migrations(name) VALUES (?)`, name)
	return err
}

// runOnce runs a data migration that manages its own transactions.
func (db *DB) runOnce(name string, fn func() error) error {
	applied, err := migrationApplied(db.db, name)
	if err != nil {
		return err
	}
	if applied {
		return nil
	}
	slog.Info("Running data migration", "migration", name)
	if err := fn(); err != nil {
		return fmt.Errorf("migration %s: %w", name, err)
	}
	return markMigrationApplied(db.db, name)
}

// runOnceNoErr runs a best-effort data migration that logs its own errors.
func (db *DB) runOnceNoErr(name string, fn func()) {
	if err := db.runOnce(name, func() error { fn(); return nil }); err != nil {
		slog.Warn("Data migration failed", "error", err)
	}
}

// runOnceTx runs a data migration inside an existing transaction. Errors are
// logged (like the other startup migrations) and leave the migration unrecorded.
func runOnceTx(tx *sql.Tx, name string, fn func(tx *sql.Tx) error) {
	applied, err := migrationApplied(tx, name)
	if err != nil {
		slog.Warn("Could not check migration", "migration", name, "error", err)
		return
	}
	if applied {
		return
	}
	slog.Info("Running data migration", "migration", name)
	if err := fn(tx); err != nil {
		slog.Warn("Migration failed, will retry on next start", "migration", name, "error", err)
		return
	}
	if err := markMigrationApplied(tx, name); err != nil {
		slog.Warn("Could not record migration", "migration", name, "error", err)
	}
}

// AppliedMigrations returns the names of all recorded data migrations.
func (db *DB) AppliedMigrations() ([]string, error) {
	if _, err := db.db.Exec(sqlCreateSchemaMigrationsTable); err != nil {
		return nil, err
	}
	rows, err := db.db.Query(`SELECT name FROM schema_migrations ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

// RunStartupMigrations brings the database up to date. Schema steps always run,
// data migrations only once (see above). Failures are logged and do not stop the
// server, matching the previous behaviour.
func (db *DB) RunStartupMigrations() {
	slog.Info("Running database migrations")
	if err := db.RunMigrations(); err != nil {
		slog.Warn("Schema migration errors", "error", err)
	}

	for _, m := range []struct {
		name string
		fn   func() error
	}{
		{migrationKeysToPKCS8, db.MigrateKeysToPKCS8},
		{migrationDuplicateFollows, db.MigrateDuplicateFollows},
		{migrationLocalReplyCounts, db.MigrateLocalReplyCounts},
	} {
		if err := db.runOnce(m.name, m.fn); err != nil {
			slog.Warn("Data migration failed", "error", err)
		}
	}

	if err := db.MigratePerformanceIndexes(); err != nil {
		slog.Warn("Performance indexes migration failed", "error", err)
	}
	if err := db.MigrateFTS5Search(); err != nil {
		slog.Warn("FTS5 search migration failed", "error", err)
	}

	// Recurring maintenance (not a one-off): drop stored posts of remote accounts
	// nobody follows anymore, and expired IP bans.
	if err := db.MigrateOrphanActivities(); err != nil {
		slog.Warn("Orphan activities cleanup failed", "error", err)
	}
	db.CleanupExpiredIPBans()

	slog.Info("Database migrations complete")
}

// EnableIncrementalVacuum rewrites the database file once so that space freed
// by deletions can be returned with ReclaimFreePages (see enableIncrementalVacuum).
func (db *DB) EnableIncrementalVacuum() {
	if err := db.runOnce(migrationIncrementalVacuum, db.enableIncrementalVacuum); err != nil {
		slog.Warn("Could not enable incremental vacuum, will retry on next start", "error", err)
	}
}
