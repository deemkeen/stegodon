# Migrations

This document specifies the database migration system for schema evolution and data backfills.

---

## Overview

Stegodon uses code-based migrations that run on startup:
- **Idempotent**: Safe to run multiple times
- **Non-destructive**: Adds columns/tables without removing data (obsolete indexes are dropped)
- **Backwards compatible**: Old data continues to work
- **Data backfills**: Populates denormalized fields

---

## Migration Execution

### Entry Point

```go
func (db *DB) RunActivityPubMigrations() error {
    log.Println("Running ActivityPub migrations...")
    return db.RunMigrations()
}
```

Called during app initialization when ActivityPub is enabled.

### Transaction Wrapper

All migrations run in a single transaction:

```go
func (db *DB) RunMigrations() error {
    return db.wrapTransaction(func(tx *sql.Tx) error {
        // Create tables
        // Create indices
        // Extend existing tables
        // Run data backfills
        return nil
    })
}
```

---

## Table Creation

### Create If Not Exists Pattern

```go
func (db *DB) createTableIfNotExists(tx *sql.Tx, createSQL string, tableName string) error {
    _, err := tx.Exec(createSQL)
    if err != nil {
        log.Printf("Error creating table %s: %v", tableName, err)
        return err
    }
    log.Printf("Table %s created or already exists", tableName)
    return nil
}
```

### Tables Created

| Table | Purpose |
|-------|---------|
| `follows` | Follow relationships |
| `remote_accounts` | Cached remote profiles |
| `activities` | Received ActivityPub activities |
| `likes` | Like/favorite records |
| `boosts` | Boost/reblog records |
| `delivery_queue` | Background delivery queue |
| `hashtags` | Unique hashtag registry |
| `note_hashtags` | Note-hashtag junction |
| `note_mentions` | Note-mention junction |
| `relays` | Relay subscriptions |
| `notifications` | User notifications |
| `info_boxes` | Web UI information boxes |

---

## Index Creation

Indices are created with `CREATE INDEX IF NOT EXISTS`:

```go
if _, err := tx.Exec(sqlCreateFollowsIndices); err != nil {
    log.Printf("Warning: Failed to create follows indices: %v", err)
}
```

**Warning only**: Index creation failures don't abort migration.

### Key Indices

| Table | Index | Purpose |
|-------|-------|---------|
| `activities` | `idx_activities_created_at` | Timeline ordering |
| `activities` | `idx_activities_object_uri` | Deduplication |
| `activities` | `idx_activities_from_relay` | Relay content filtering |
| `activities` | `idx_activities_actor_uri` | Actor URI lookups |
| `activities` | `idx_activities_relay_timeline` | Relay timeline branch, pinned with `INDEXED BY` (composite, partial) |
| `activities` | `idx_activities_remote_timeline` | Remote followed timeline queries (composite, partial) |
| `activities` | `idx_activities_timeline_top` | Top-level remote posts in time order for home/global timelines, pinned with `INDEXED BY` (partial) |
| `boosts` | `idx_boosts_remote_timeline` | Boosts by remote accounts in time order, pinned with `INDEXED BY` (partial) |
| `boosts` | `idx_boosts_local_timeline` | Boosts by local accounts in time order, pinned with `INDEXED BY` (partial) |
| `notes` | `idx_notes_in_reply_to_uri` | Thread queries |
| `notes` | `idx_notes_user_created` | Per-user timeline ordering |
| `notes` | `idx_notes_timeline` | Timeline queries (non-reply + time) |
| `follows` | `idx_follows_account_id` | Follower lookups |
| `delivery_queue` | `idx_delivery_queue_next_retry` | Queue processing |

---

## Column Extensions

### Extend Existing Tables

Adds new columns to existing tables without data loss:

```go
func (db *DB) extendExistingTables(tx *sql.Tx) {
    // Try to add columns (ignore errors if they exist)
    tx.Exec("ALTER TABLE accounts ADD COLUMN display_name TEXT")
    tx.Exec("ALTER TABLE accounts ADD COLUMN summary TEXT")
    tx.Exec("ALTER TABLE accounts ADD COLUMN avatar_url TEXT")
    tx.Exec("ALTER TABLE accounts ADD COLUMN is_admin INTEGER DEFAULT 0")
    tx.Exec("ALTER TABLE accounts ADD COLUMN muted INTEGER DEFAULT 0")
    // ...
}
```

**Error suppression**: `ALTER TABLE ADD COLUMN` fails silently if column exists.

### Extended Columns

| Table | Column | Default | Purpose |
|-------|--------|---------|---------|
| `accounts` | `display_name` | NULL | User display name |
| `accounts` | `summary` | NULL | User bio |
| `accounts` | `avatar_url` | NULL | Profile image |
| `accounts` | `is_admin` | 0 | Admin flag |
| `accounts` | `muted` | 0 | Muted by admin |
| `notes` | `visibility` | 'public' | Post visibility |
| `notes` | `in_reply_to_uri` | NULL | Reply parent |
| `notes` | `edited_at` | NULL | Edit timestamp |
| `notes` | `reply_count` | 0 | Denormalized count |
| `notes` | `like_count` | 0 | Denormalized count |
| `notes` | `boost_count` | 0 | Denormalized count |
| `activities` | `reply_count` | 0 | Denormalized count |
| `activities` | `from_relay` | 0 | Relay content flag |
| `follows` | `is_local` | 0 | Local follow flag |
| `likes` | `object_uri` | NULL | Remote post URI |
| `relays` | `follow_uri` | NULL | For Undo Follow |
| `relays` | `paused` | 0 | Pause flag |

---

## Data Backfills

### Backfill Activity Object URIs

Extracts `object_uri` from `raw_json` for existing activities:

```go
func (db *DB) backfillActivityObjectURIs(tx *sql.Tx) error {
    rows, err := tx.Query(`SELECT id, raw_json FROM activities
                           WHERE object_uri IS NULL OR object_uri = ''`)

    for rows.Next() {
        // Parse raw_json
        // Extract object.id
        // Update object_uri column
    }
}
```

**Purpose**: Enables efficient deduplication queries on `object_uri`.

### Backfill Activity Object URIs (Performance Migration)

Re-runs `object_uri` extraction as part of `MigratePerformanceIndexes` to catch any activities that were missed by the initial backfill or ingested without `object_uri` populated:

```go
func (db *DB) backfillActivitiesObjectURI() {
    rows, err := db.db.Query(`SELECT id, raw_json FROM activities
                               WHERE (object_uri IS NULL OR object_uri = '')
                               AND activity_type = 'Create'
                               AND raw_json IS NOT NULL AND raw_json != ''`)

    for rows.Next() {
        // Parse raw_json
        // Extract object.id or top-level id
        // Update object_uri column
    }
}
```

**Purpose**: Ensures `ReadActivityByObjectURI` always finds existing activities via the fast indexed `object_uri = ?` query. It has no `LIKE` fallback on `raw_json` anymore: an unknown object URI returns `(nil, nil)`.

### Backfill Reply Counts

Calculates denormalized `reply_count` for notes and activities:

```go
func (db *DB) backfillReplyCounts(tx *sql.Tx) error {
    // Skip if already done
    var hasData int
    tx.QueryRow(`SELECT COUNT(*) FROM notes WHERE reply_count > 0`).Scan(&hasData)
    if hasData > 0 {
        return nil
    }

    // Reset all counts
    tx.Exec(`UPDATE notes SET reply_count = 0`)
    tx.Exec(`UPDATE activities SET reply_count = 0`)

    // Count replies for each parent
    // Uses recursive counting for nested threads
}
```

**Features**:
- Skip check prevents redundant work
- Recursive counting for thread depth
- Handles both notes and activities

---

## Data Fixes

### Fix Orphaned Update Activities

Converts `Update` activities without corresponding `Create` to `Create`:

```go
func (db *DB) fixOrphanedUpdateActivities(tx *sql.Tx) error {
    rows, err := tx.Query(`
        SELECT u.id, u.activity_uri, u.actor_uri, u.object_uri, u.raw_json
        FROM activities u
        WHERE u.activity_type = 'Update'
        AND NOT EXISTS (
            SELECT 1 FROM activities c
            WHERE c.object_uri = u.object_uri
            AND c.activity_type = 'Create'
        )
        ...
    `)

    for rows.Next() {
        // Convert Update to Create
        tx.Exec(`UPDATE activities SET activity_type = 'Create' WHERE id = ?`, id)
    }
}
```

**Use case**: User followed after original post, only received Update.

### Seed Default Info Boxes

Creates default info boxes on first run:

```go
func (db *DB) seedDefaultInfoBoxes(tx *sql.Tx) error {
    // Check if any info boxes already exist
    var count int
    err := tx.QueryRow(`SELECT COUNT(*) FROM info_boxes`).Scan(&count)
    if count > 0 {
        return nil  // Skip if already seeded
    }

    // Seed default boxes
    defaultBoxes := []struct {
        title    string
        content  string
        orderNum int
    }{
        {title: "ssh-first fediverse blog", content: "...", orderNum: 1},
        {title: "features", content: "...", orderNum: 2},
        {title: "<svg>...</svg>github", content: "...", orderNum: 3},
    }

    for _, box := range defaultBoxes {
        tx.Exec(`INSERT INTO info_boxes (id, title, content, order_num, ...) VALUES (...)`)
    }
}
```

**Default boxes:**

| Order | Title | Content |
|-------|-------|---------|
| 1 | "ssh-first fediverse blog" | SSH connection instructions with `{{SSH_PORT}}` placeholder |
| 2 | "features" | Feature list (posts, follows, federation, RSS) |
| 3 | "(GitHub SVG icon) github" | Link to GitHub repository |

---

### Add Username Unique Constraint

Handles duplicate usernames before adding UNIQUE constraint:

```go
func (db *DB) addUsernameUniqueConstraint(tx *sql.Tx) error {
    // Find duplicates
    rows, err := tx.Query(`
        SELECT username, COUNT(*) as count
        FROM accounts
        GROUP BY LOWER(username)
        HAVING count > 1
    `)

    // Rename duplicates (keep oldest)
    for i := 1; i < len(accounts); i++ {
        newUsername := accounts[i].username + "_" + fmt.Sprintf("%d", i+1)
        tx.Exec(`UPDATE accounts SET username = ? WHERE id = ?`, newUsername, id)
    }

    // Add case-insensitive unique index
    tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_accounts_username
             ON accounts(username COLLATE NOCASE)`)
}
```

**Features**:
- Case-insensitive duplicate detection
- Keeps oldest account, renames newer ones
- Adds COLLATE NOCASE for future uniqueness

---

## Performance Index Migration

Additional performance indices added post-migration:

```go
func (db *DB) MigratePerformanceIndexes() error {
    // Single-column indexes
    db.db.Exec(`CREATE INDEX IF NOT EXISTS idx_notes_in_reply_to_uri ON notes(in_reply_to_uri)`)
    db.db.Exec(`CREATE INDEX IF NOT EXISTS idx_activities_object_uri ON activities(object_uri)`)
    db.db.Exec(`CREATE INDEX IF NOT EXISTS idx_activities_from_relay ON activities(from_relay)`)
    db.db.Exec(`CREATE INDEX IF NOT EXISTS idx_activities_actor_uri ON activities(actor_uri)`)

    // Composite indexes for timeline queries (eliminate full table scans + temp B-tree sorts)
    db.db.Exec(`CREATE INDEX IF NOT EXISTS idx_activities_remote_timeline
                ON activities(activity_type, local, actor_uri, created_at DESC)
                WHERE activity_type = 'Create' AND local = 0`)
    db.db.Exec(`CREATE INDEX IF NOT EXISTS idx_notes_user_created ON notes(user_id, created_at DESC)`)

    // Time-ordered partial indexes pinned with INDEXED BY in the timeline
    // queries, and removal of obsolete indexes
    db.ensureTimelineIndexes()
    db.db.Exec(`CREATE INDEX IF NOT EXISTS idx_notes_timeline ON notes(in_reply_to_uri, created_at DESC)`)

    // ... also adds in_reply_to, object_url columns + backfills ...
}
```

Can be called separately from main migration for existing databases.

### Timeline Indexes

`ensureTimelineIndexes()` creates the indexes in `timelineIndexes` and drops those in `obsoleteIndexes`:

```go
var timelineIndexes = []struct{ name, sql string }{
    {"idx_activities_timeline_top", `CREATE INDEX IF NOT EXISTS idx_activities_timeline_top
        ON activities(created_at DESC, actor_uri)
        WHERE activity_type = 'Create' AND local = 0 AND COALESCE(in_reply_to, '') = ''`},
    {"idx_activities_relay_timeline", `CREATE INDEX IF NOT EXISTS idx_activities_relay_timeline
        ON activities(from_relay, activity_type, local, created_at DESC)
        WHERE from_relay = 1 AND activity_type = 'Create' AND local = 0`},
    {"idx_boosts_remote_timeline", `CREATE INDEX IF NOT EXISTS idx_boosts_remote_timeline
        ON boosts(created_at DESC)
        WHERE remote_account_id IS NOT NULL AND remote_account_id != '' AND object_uri IS NOT NULL AND object_uri != ''`},
    {"idx_boosts_local_timeline", `CREATE INDEX IF NOT EXISTS idx_boosts_local_timeline
        ON boosts(created_at DESC)
        WHERE COALESCE(remote_account_id, '') = ''`},
}
```

The WHERE clauses must match the filters of the timeline queries word for word (`sqlTopLevelRemoteCreate` in `db/db.go`), otherwise SQLite cannot use the partial index and `INDEXED BY` fails the query.

| Dropped index | Reason |
|---------------|--------|
| `idx_activities_uri` | Duplicates the UNIQUE index on `activity_uri` |
| `idx_activities_processed` | Too unselective to help |
| `idx_activities_type` | Too unselective to help |
| `idx_activities_global_timeline` | Made the planner sort every remote post; replaced by `idx_activities_timeline_top` |

---

## One-Time Data Migrations

`RunStartupMigrations()` (`db/schema_migrations.go`) runs the schema steps above on every start. Data migrations run once via `runOnce` / `runOnceTx` and are recorded by name in `schema_migrations`; a failed one is retried on the next start. Names are never renamed or reused.

| Name | Purpose |
|------|---------|
| `0001_backfill_activity_object_uris` | Backfill `activities.object_uri` |
| `0002_backfill_reply_counts` | Backfill reply counts |
| `0003_fix_orphaned_update_activities` | Convert orphaned Update activities to Create |
| `0004_seed_default_info_boxes` | Seed default info boxes |
| `0005_cleanup_foreign_key_orphans` | Remove rows violating foreign keys |
| `0006_keys_pkcs1_to_pkcs8` | Convert keys from PKCS#1 to PKCS#8 |
| `0007_duplicate_follows` | Remove duplicate follows |
| `0008_local_reply_counts` | Fix local reply counts |
| `0009_backfill_activities_in_reply_to` | Backfill `activities.in_reply_to` |
| `0010_backfill_activities_object_url` | Backfill `activities.object_url` |
| `0011_backfill_activities_object_uri` | Backfill missing `object_uri` of Create activities |
| `0012_incremental_vacuum` | Switch the database to `auto_vacuum=INCREMENTAL` with a full `VACUUM` |

### 0012_incremental_vacuum

Run from `app.Initialize()` via `EnableIncrementalVacuum()` after the startup migrations and the first retention cleanup. SQLite only applies `auto_vacuum=INCREMENTAL` to an existing database during a full `VACUUM`, so the file is rewritten once (`PRAGMA auto_vacuum = INCREMENTAL` and `VACUUM` on the same connection). Skipped if the database already uses incremental mode.

- Needs free disk space about the size of the database
- Blocks writers while it runs; can take minutes on large databases
- On failure (e.g. disk full) it is logged and retried on the next start

Afterwards the retention cleanup (`db/retention.go`) releases freed pages with `PRAGMA incremental_vacuum` after each purge.

---

## Migration Order

1. **Create tables** - All `CREATE TABLE IF NOT EXISTS`
2. **Create indices** - All `CREATE INDEX IF NOT EXISTS`
3. **Extend tables** - `ALTER TABLE ADD COLUMN`
4. **Backfill data** - Object URIs, reply counts
5. **Fix data** - Orphaned updates, duplicate usernames
6. **Seed defaults** - Default info boxes
7. **Performance indexes** - Timeline indexes, drop obsolete indexes
8. **FTS5 search index** - Create FTS5 virtual table (`prefix='2 3'`), lookup table, and backfill; an existing table without prefix indexes is rebuilt once in place, keeping rowids (`addFTSPrefixIndex`)

---

## Idempotency Guarantees

| Operation | Idempotent | Method |
|-----------|------------|--------|
| Create table | Yes | `IF NOT EXISTS` |
| Create index | Yes | `IF NOT EXISTS` |
| Add column | Yes | Error suppression |
| Backfill | Yes | Skip check |
| Data fix | Yes | Only processes unfixed |
| Seed defaults | Yes | Count check (skip if > 0) |

---

## Logging

All migrations log progress:

```
Running ActivityPub migrations...
Table follows created or already exists
Table remote_accounts created or already exists
Warning: Failed to create follows indices: ...
Extended existing tables with new columns
Backfilled object_uri for 15 activities
Renamed duplicate username 'admin' (id: xxx) to 'admin_2'
Added UNIQUE constraint to accounts.username column
Completed backfilling reply counts
Converted 3 orphaned Update activities to Create
Info boxes already exist, skipping seed
Seeded 3 default info boxes
```

---

## Source Files

- `db/migrations.go` - All migration logic
- `db/schema_migrations.go` - `RunStartupMigrations()`, `runOnce` / `runOnceTx`, migration names
- `db/retention.go` - `enableIncrementalVacuum()`, retention cleanup
- `db/db.go` - RunActivityPubMigrations() entry point
