package db

import (
	"database/sql"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/deemkeen/stegodon/domain"
	"github.com/google/uuid"
)

// setupFileDB creates a file-backed database with the production DSN (per-connection
// PRAGMAs), the full schema and all migrations, so pooled connections behave like
// production.
func setupFileDB(t *testing.T) *DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	sqlDB, err := sql.Open("sqlite", buildDSN(path))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	sqlDB.SetMaxOpenConns(10)
	t.Cleanup(func() { sqlDB.Close() })

	if _, err := sqlDB.Exec("PRAGMA journal_mode=WAL"); err != nil {
		t.Fatalf("wal: %v", err)
	}
	d := &DB{db: sqlDB}
	if err := d.CreateDB(); err != nil {
		t.Fatalf("CreateDB: %v", err)
	}
	if err := d.RunMigrations(); err != nil {
		t.Fatalf("RunMigrations: %v", err)
	}
	if err := d.MigrateFTS5Search(); err != nil {
		t.Fatalf("MigrateFTS5Search: %v", err)
	}
	return d
}

func insertTestAccount(t *testing.T, d *DB, username string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := d.db.Exec(`INSERT INTO accounts(id, username, publickey, first_time_login, web_public_key, web_private_key) VALUES (?, ?, ?, 0, 'pub', 'priv')`,
		id.String(), username, "pk-"+username)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	return id
}

func countRows(t *testing.T, d *DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := d.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", query, err)
	}
	return n
}

func TestForeignKeysEnabledOnAllPooledConnections(t *testing.T) {
	d := setupFileDB(t)

	// Hold several connections open at once so the pool must create new ones
	const n = 5
	conns := make([]*sql.Conn, 0, n)
	for i := 0; i < n; i++ {
		c, err := d.db.Conn(t.Context())
		if err != nil {
			t.Fatalf("conn: %v", err)
		}
		conns = append(conns, c)
	}
	defer func() {
		for _, c := range conns {
			c.Close()
		}
	}()

	for i, c := range conns {
		var fk, busy int
		if err := c.QueryRowContext(t.Context(), "PRAGMA foreign_keys").Scan(&fk); err != nil {
			t.Fatal(err)
		}
		if err := c.QueryRowContext(t.Context(), "PRAGMA busy_timeout").Scan(&busy); err != nil {
			t.Fatal(err)
		}
		if fk != 1 {
			t.Errorf("connection %d: foreign_keys=%d, want 1", i, fk)
		}
		if busy != 5000 {
			t.Errorf("connection %d: busy_timeout=%d, want 5000", i, busy)
		}
	}
}

func TestConcurrentWritesDoNotFailWithBusy(t *testing.T) {
	d := setupFileDB(t)
	accId := insertTestAccount(t, d, "writer")

	var wg sync.WaitGroup
	errs := make(chan error, 40)
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := d.CreateNote(accId, "concurrent note"); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent CreateNote failed: %v", err)
	}
}

func TestDeleteAccount_RemovesAllRelatedData(t *testing.T) {
	d := setupFileDB(t)
	victim := insertTestAccount(t, d, "leaving")
	other := insertTestAccount(t, d, "staying")

	noteId, err := d.CreateNote(victim, "a searchable farewell note #bye")
	if err != nil {
		t.Fatal(err)
	}
	otherNote, err := d.CreateNote(other, "other note")
	if err != nil {
		t.Fatal(err)
	}

	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := d.db.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	mustExec(`INSERT OR IGNORE INTO hashtags(name) VALUES ('bye')`)
	mustExec(`INSERT OR IGNORE INTO note_hashtags(note_id, hashtag_id) SELECT ?, id FROM hashtags WHERE name = 'bye'`, noteId.String())
	if err := d.LinkNoteMentions(noteId, []domain.NoteMention{{Id: uuid.New(), NoteId: noteId, MentionedActorURI: "https://x.example/users/a", MentionedUsername: "a", MentionedDomain: "x.example", CreatedAt: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	// Like/boost by another user on the victim's note, and by the victim on another note
	if err := d.CreateLike(&domain.Like{Id: uuid.New(), AccountId: other, NoteId: noteId, URI: "like-1", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := d.CreateLike(&domain.Like{Id: uuid.New(), AccountId: victim, NoteId: otherNote, URI: "like-2", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := d.CreateBoost(&domain.Boost{Id: uuid.New(), AccountId: other, NoteId: noteId, URI: "boost-1", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := d.CreateBoost(&domain.Boost{Id: uuid.New(), AccountId: victim, NoteId: otherNote, URI: "boost-2", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := d.CreateNotification(&domain.Notification{Id: uuid.New(), AccountId: victim, NotificationType: domain.NotificationLike, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := d.CreateNotification(&domain.Notification{Id: uuid.New(), AccountId: other, NotificationType: domain.NotificationLike, ActorId: victim, ActorUsername: "leaving", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := d.CreateUploadToken(victim, "tok-123", "avatar", time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := d.UpdateTermsAndConditions("terms v1"); err != nil {
		t.Fatal(err)
	}
	if err := d.RecordUserTermsAcceptance(victim); err != nil {
		t.Fatal(err)
	}

	if err, results := d.SearchPosts("farewell", 10); err != nil || len(results) == 0 {
		t.Fatalf("precondition: note should be searchable (err=%v, results=%d)", err, len(results))
	}

	if err := d.DeleteAccount(victim); err != nil {
		t.Fatalf("DeleteAccount: %v", err)
	}

	v := victim.String()
	checks := map[string]int{
		"accounts":              countRows(t, d, `SELECT COUNT(*) FROM accounts WHERE id = ?`, v),
		"notes":                 countRows(t, d, `SELECT COUNT(*) FROM notes WHERE user_id = ?`, v),
		"note_hashtags":         countRows(t, d, `SELECT COUNT(*) FROM note_hashtags WHERE note_id = ?`, noteId.String()),
		"note_mentions":         countRows(t, d, `SELECT COUNT(*) FROM note_mentions WHERE note_id = ?`, noteId.String()),
		"likes":                 countRows(t, d, `SELECT COUNT(*) FROM likes WHERE account_id = ? OR note_id = ?`, v, noteId.String()),
		"boosts":                countRows(t, d, `SELECT COUNT(*) FROM boosts WHERE account_id = ? OR note_id = ?`, v, noteId.String()),
		"notifications":         countRows(t, d, `SELECT COUNT(*) FROM notifications WHERE account_id = ? OR actor_id = ?`, v, v),
		"upload_tokens":         countRows(t, d, `SELECT COUNT(*) FROM upload_tokens WHERE account_id = ?`, v),
		"user_terms_acceptance": countRows(t, d, `SELECT COUNT(*) FROM user_terms_acceptance WHERE user_id = ?`, v),
	}
	for table, n := range checks {
		if n != 0 {
			t.Errorf("%s: %d rows left for deleted account", table, n)
		}
	}
	if err, results := d.SearchPosts("farewell", 10); err != nil || len(results) != 0 {
		t.Errorf("deleted note should not be searchable (err=%v, results=%d)", err, len(results))
	}

	// The other account is untouched
	if n := countRows(t, d, `SELECT COUNT(*) FROM notes WHERE user_id = ?`, other.String()); n != 1 {
		t.Errorf("other account's notes: got %d, want 1", n)
	}
}

func TestUpdateTermsWithAcceptancesAndForeignKeys(t *testing.T) {
	d := setupFileDB(t)
	acc := insertTestAccount(t, d, "reader")
	if err := d.UpdateTermsAndConditions("v1"); err != nil {
		t.Fatal(err)
	}
	if err := d.RecordUserTermsAcceptance(acc); err != nil {
		t.Fatal(err)
	}
	// INSERT OR REPLACE on the parent row must not violate the FK from acceptances
	if err := d.UpdateTermsAndConditions("v2"); err != nil {
		t.Fatalf("updating terms with existing acceptances failed: %v", err)
	}
}

func TestCleanupForeignKeyOrphans(t *testing.T) {
	d := setupFileDB(t)

	// Insert orphans with FK enforcement off on a dedicated connection,
	// simulating data written before enforcement was reliable.
	c, err := d.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.ExecContext(t.Context(), "PRAGMA foreign_keys = OFF"); err != nil {
		t.Fatal(err)
	}
	ghost := uuid.New().String()
	if _, err := c.ExecContext(t.Context(), `INSERT INTO note_mentions(id, note_id, mentioned_actor_uri, mentioned_username, mentioned_domain) VALUES (?, ?, 'u', 'n', 'd')`, uuid.New().String(), ghost); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ExecContext(t.Context(), `INSERT INTO notifications(id, account_id, notification_type) VALUES (?, ?, 'like')`, uuid.New().String(), ghost); err != nil {
		t.Fatal(err)
	}
	// Return the connection to the pool with enforcement re-enabled
	c.ExecContext(t.Context(), "PRAGMA foreign_keys = ON")
	c.Close()

	if err := d.wrapTransaction(d.cleanupForeignKeyOrphans); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, d, `SELECT COUNT(*) FROM note_mentions WHERE note_id = ?`, ghost); n != 0 {
		t.Errorf("orphaned note_mentions left: %d", n)
	}
	if n := countRows(t, d, `SELECT COUNT(*) FROM notifications WHERE account_id = ?`, ghost); n != 0 {
		t.Errorf("orphaned notifications left: %d", n)
	}

	var violations int
	rows, err := d.db.Query("PRAGMA foreign_key_check")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		violations++
	}
	rows.Close()
	if violations != 0 {
		t.Errorf("foreign_key_check reports %d violations after cleanup", violations)
	}
}

func TestDeleteDeliveriesByActor(t *testing.T) {
	d := setupFileDB(t)
	actor := "https://local.example/users/leaving"
	for i, a := range []string{actor, actor, "https://local.example/users/leavingtoo"} {
		item := &domain.DeliveryQueueItem{
			Id:           uuid.New(),
			InboxURI:     "https://remote.example/inbox",
			ActivityJSON: `{"actor":"` + a + `","type":"Create","n":` + string(rune('0'+i)) + `}`,
			NextRetryAt:  time.Now(),
			CreatedAt:    time.Now(),
		}
		if err := d.EnqueueDelivery(item); err != nil {
			t.Fatal(err)
		}
	}
	n, err := d.DeleteDeliveriesByActor(actor)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("deleted %d deliveries, want 2", n)
	}
	if left := countRows(t, d, `SELECT COUNT(*) FROM delivery_queue`); left != 1 {
		t.Errorf("remaining deliveries: %d, want 1 (prefix-similar actor must be kept)", left)
	}
}

func TestRecordTermsAcceptanceWithoutSavedTerms(t *testing.T) {
	d := setupFileDB(t)
	acc := insertTestAccount(t, d, "newbie")

	// No terms row exists yet: the UI shows default terms and the user accepts them
	if err := d.RecordUserTermsAcceptance(acc); err != nil {
		t.Fatalf("accepting default terms failed: %v", err)
	}
	needs, err := d.UserNeedsToAcceptTerms(acc)
	if err != nil {
		t.Fatal(err)
	}
	if needs {
		t.Error("user should not need to accept default terms again")
	}
}

func TestDeleteActivitiesByActorURI(t *testing.T) {
	d := setupFileDB(t)
	local := insertTestAccount(t, d, "host")
	noteId, err := d.CreateNote(local, "original post")
	if err != nil {
		t.Fatal(err)
	}
	parentURI := "https://local.example/notes/" + noteId.String()
	if _, err := d.db.Exec(`UPDATE notes SET object_uri = ? WHERE id = ?`, parentURI, noteId.String()); err != nil {
		t.Fatal(err)
	}

	gone := "https://remote.example/users/gone"
	stays := "https://remote.example/users/stays"
	add := func(actor, objectID, inReplyTo, content string) {
		t.Helper()
		raw := `{"type":"Create","actor":"` + actor + `","object":{"id":"` + objectID + `","type":"Note","content":"` + content + `"}}`
		if err := d.CreateActivity(&domain.Activity{
			Id: uuid.New(), ActivityURI: objectID + "/activity", ActivityType: "Create",
			ActorURI: actor, ObjectURI: objectID, InReplyTo: inReplyTo, RawJSON: raw, CreatedAt: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		if inReplyTo != "" {
			if err := d.IncrementReplyCountByURI(inReplyTo); err != nil {
				t.Fatal(err)
			}
		}
	}
	add(gone, "https://remote.example/users/gone/statuses/1", parentURI, "vanishing reply")
	add(gone, "https://remote.example/users/gone/statuses/2", "", "vanishing post")
	add(stays, "https://remote.example/users/stays/statuses/1", parentURI, "remaining reply")

	replyCount := func() int {
		return countRows(t, d, `SELECT reply_count FROM notes WHERE id = ?`, noteId.String())
	}
	if got := replyCount(); got != 2 {
		t.Fatalf("precondition: reply_count = %d, want 2", got)
	}

	n, err := d.DeleteActivitiesByActorURI(gone)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("deleted %d activities, want 2", n)
	}
	if left := countRows(t, d, `SELECT COUNT(*) FROM activities WHERE actor_uri = ?`, gone); left != 0 {
		t.Errorf("%d activities of deleted actor left", left)
	}
	if left := countRows(t, d, `SELECT COUNT(*) FROM activities WHERE actor_uri = ?`, stays); left != 1 {
		t.Errorf("other actor's activities: %d, want 1", left)
	}
	if got := replyCount(); got != 1 {
		t.Errorf("reply_count after deletion = %d, want 1", got)
	}
	if err, results := d.SearchPosts("vanishing", 10); err != nil || len(results) != 0 {
		t.Errorf("deleted activities should not be searchable (err=%v, results=%d)", err, len(results))
	}
}
