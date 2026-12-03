package db

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// Retention keeps the activities table from growing without bound. Two kinds of
// rows are removed once they are older than the configured number of days:
//
//   - Relay posts nobody here interacted with. Kept are posts of followed
//     accounts, posts liked, boosted or replied to (locally or by a followed
//     account), and anything that has replies stored from outside the relay.
//   - Log activities (Delete, Undo, Update, Like, Announce, Add, ...). Their
//     effect is applied when they arrive; the row only serves to recognise a
//     redelivery, which the 12h signature window rejects anyway. Create rows,
//     Follow/Accept rows and our own (local) activities are never removed.
//
// Deletion runs in small batches so inbox writes are never blocked for long.

// RetentionPolicy says how many days to keep each kind of row; 0 keeps them forever.
type RetentionPolicy struct {
	RelayDays       int
	ActivityLogDays int
}

// Enabled reports whether any retention rule is active.
func (p RetentionPolicy) Enabled() bool {
	return p.RelayDays > 0 || p.ActivityLogDays > 0
}

// RetentionResult counts the rows removed by PurgeExpiredActivities.
type RetentionResult struct {
	RelayPosts    int
	LogActivities int
}

const retentionBatchSize = 500

// timestampLayout is how activities.created_at is written (see CreateActivity).
const timestampLayout = "2006-01-02 15:04:05"

const sqlSelectExpiredRelayPosts = `
	SELECT act.id, COALESCE(act.in_reply_to, ''), CAST(act.created_at AS TEXT)
	FROM activities act INDEXED BY idx_activities_relay_timeline
	WHERE act.from_relay = 1 AND act.activity_type = 'Create' AND act.local = 0
	AND act.created_at < ?1 AND act.created_at >= ?3
	-- posts of followed accounts stay
	AND NOT EXISTS (
		SELECT 1 FROM remote_accounts ra
		JOIN follows f ON f.target_account_id = ra.id AND f.accepted = 1
		WHERE ra.actor_uri = act.actor_uri
	)
	-- liked, boosted or replied to here
	AND NOT EXISTS (SELECT 1 FROM likes l WHERE l.object_uri = act.object_uri)
	AND NOT EXISTS (SELECT 1 FROM boosts b WHERE b.object_uri = act.object_uri)
	AND NOT EXISTS (SELECT 1 FROM notes n WHERE n.in_reply_to_uri = act.object_uri)
	-- replies that came in outside the relay (e.g. from followed accounts)
	AND NOT EXISTS (
		SELECT 1 FROM activities c INDEXED BY idx_activities_in_reply_to
		WHERE c.in_reply_to = act.object_uri AND c.from_relay = 0
	)
	ORDER BY act.created_at
	LIMIT ?2`

const sqlSelectExpiredLogActivities = `
	SELECT id, '', CAST(created_at AS TEXT)
	FROM activities INDEXED BY idx_activities_created_at
	WHERE created_at < ?1 AND created_at >= ?3
	AND local = 0
	AND activity_type NOT IN ('Create', 'Follow', 'Accept')
	ORDER BY created_at
	LIMIT ?2`

// PurgeExpiredActivities removes relay posts and log activities older than the
// policy allows. It returns how many rows were removed.
func (db *DB) PurgeExpiredActivities(policy RetentionPolicy, now time.Time) (RetentionResult, error) {
	var res RetentionResult
	if policy.RelayDays > 0 {
		cutoff := now.AddDate(0, 0, -policy.RelayDays).Format(timestampLayout)
		n, err := db.purgeInBatches(sqlSelectExpiredRelayPosts, cutoff, true)
		res.RelayPosts = n
		if err != nil {
			return res, fmt.Errorf("purge relay posts: %w", err)
		}
	}
	if policy.ActivityLogDays > 0 {
		cutoff := now.AddDate(0, 0, -policy.ActivityLogDays).Format(timestampLayout)
		n, err := db.purgeInBatches(sqlSelectExpiredLogActivities, cutoff, false)
		res.LogActivities = n
		if err != nil {
			return res, fmt.Errorf("purge log activities: %w", err)
		}
	}
	return res, nil
}

// purgeInBatches deletes the rows selected by query (id, in_reply_to,
// created_at) until none are left. Each batch continues at the created_at where
// the previous one stopped, so rows that must stay are not scanned again. With
// fixReplyCounts the reply counters of parents that stay are decremented for
// every deleted reply.
func (db *DB) purgeInBatches(query, cutoff string, fixReplyCounts bool) (int, error) {
	total := 0
	from := ""
	for {
		ids, parents, last, err := db.selectPurgeBatch(query, cutoff, from)
		if err != nil {
			return total, err
		}
		if len(ids) == 0 {
			return total, nil
		}
		err = db.wrapTransaction(func(tx *sql.Tx) error {
			placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
			args := make([]any, len(ids))
			for i, id := range ids {
				args[i] = id
			}
			if _, err := tx.Exec(`DELETE FROM posts_fts WHERE rowid IN (
				SELECT fts_rowid FROM posts_fts_lookup WHERE source_id IN (`+placeholders+`))`, args...); err != nil {
				return err
			}
			if _, err := tx.Exec(`DELETE FROM posts_fts_lookup WHERE source_id IN (`+placeholders+`)`, args...); err != nil {
				return err
			}
			if _, err := tx.Exec(`DELETE FROM activities WHERE id IN (`+placeholders+`)`, args...); err != nil {
				return err
			}
			if fixReplyCounts {
				for _, parent := range parents {
					db.decrementReplyCount(tx, parent)
				}
			}
			return nil
		})
		if err != nil {
			return total, err
		}
		total += len(ids)
		if len(ids) < retentionBatchSize {
			return total, nil
		}
		from = last
	}
}

func (db *DB) selectPurgeBatch(query, cutoff, from string) (ids, parents []string, last string, err error) {
	rows, err := db.db.Query(query, cutoff, retentionBatchSize, from)
	if err != nil {
		return nil, nil, "", err
	}
	defer rows.Close()
	for rows.Next() {
		var id, parent, createdAt string
		if err := rows.Scan(&id, &parent, &createdAt); err != nil {
			return nil, nil, "", err
		}
		ids = append(ids, id)
		if parent != "" {
			parents = append(parents, parent)
		}
		last = createdAt
	}
	return ids, parents, last, rows.Err()
}

// ReclaimFreePages returns pages freed by deletions to the file system. It only
// has an effect once the database uses auto_vacuum=INCREMENTAL (see
// migrationIncrementalVacuum).
func (db *DB) ReclaimFreePages() {
	var before int
	if err := db.db.QueryRow(`PRAGMA freelist_count`).Scan(&before); err != nil || before == 0 {
		return
	}
	if _, err := db.db.Exec(`PRAGMA incremental_vacuum`); err != nil {
		slog.Warn("Incremental vacuum failed", "error", err)
		return
	}
	var after int
	db.db.QueryRow(`PRAGMA freelist_count`).Scan(&after)
	if before > after {
		slog.Info("Released free database pages", "pages", before-after)
	}
	db.truncateWAL()
}

// truncateWAL checkpoints the write-ahead log and shrinks its file. A purge or
// VACUUM writes much of the database into the WAL.
func (db *DB) truncateWAL() {
	if _, err := db.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		slog.Warn("WAL checkpoint failed", "error", err)
	}
}

// RunRetention purges expired rows and releases the freed space.
func (db *DB) RunRetention(policy RetentionPolicy) {
	if !policy.Enabled() {
		return
	}
	start := time.Now()
	res, err := db.PurgeExpiredActivities(policy, start)
	if err != nil {
		slog.Warn("Retention cleanup failed", "error", err)
	}
	if res.RelayPosts > 0 || res.LogActivities > 0 {
		slog.Info("Retention cleanup removed old activities",
			"relay_posts", res.RelayPosts, "log_activities", res.LogActivities,
			"duration", time.Since(start).Round(time.Millisecond))
		db.ReclaimFreePages()
	}
}

// enableIncrementalVacuum switches an existing database to
// auto_vacuum=INCREMENTAL. SQLite only applies that mode during a full VACUUM,
// which rewrites the file once; afterwards ReclaimFreePages can shrink it
// without blocking. The VACUUM needs free disk space about the size of the
// database and blocks writers while it runs.
func (db *DB) enableIncrementalVacuum() error {
	var mode int
	if err := db.db.QueryRow(`PRAGMA auto_vacuum`).Scan(&mode); err != nil {
		return err
	}
	if mode == 2 { // already INCREMENTAL
		return nil
	}
	start := time.Now()
	slog.Info("Rewriting database file to enable incremental vacuum (one-time, may take a few minutes)")
	// The new mode is remembered per connection until VACUUM applies it, so
	// both statements must run on the same connection.
	ctx := context.Background()
	conn, err := db.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `PRAGMA auto_vacuum = INCREMENTAL`); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `VACUUM`); err != nil {
		return err
	}
	// VACUUM wrote the whole database through the WAL
	if _, err := conn.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		slog.Warn("WAL checkpoint failed", "error", err)
	}
	slog.Info("Database file rewritten", "duration", time.Since(start).Round(time.Second))
	return nil
}
