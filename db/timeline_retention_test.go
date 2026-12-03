package db

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"database/sql"

	"github.com/deemkeen/stegodon/domain"
	"github.com/google/uuid"
)

// setupTimelineDB is a file database with the full schema and timeline indexes.
func setupTimelineDB(t *testing.T) *DB {
	t.Helper()
	d := setupFileDB(t)
	d.ensureTimelineIndexes()
	return d
}

type timelineFixture struct {
	d       *DB
	t       *testing.T
	localID uuid.UUID
	seq     int
}

func newTimelineFixture(t *testing.T) *timelineFixture {
	d := setupTimelineDB(t)
	f := &timelineFixture{d: d, t: t, localID: uuid.New()}
	createTestAccount(t, d, f.localID, "alice", "ssh-key-"+f.localID.String(), "webpub", "webpriv")
	return f
}

func (f *timelineFixture) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := f.d.db.Exec(q, args...); err != nil {
		f.t.Fatalf("%s: %v", q, err)
	}
}

// remote creates a remote account, optionally followed by alice.
func (f *timelineFixture) remote(name string, followed bool) (id, actor string) {
	f.t.Helper()
	id = uuid.New().String()
	actor = "https://remote.example/users/" + name
	f.exec(`INSERT INTO remote_accounts(id, username, domain, actor_uri, inbox_uri, public_key_pem) VALUES (?, ?, 'remote.example', ?, ?, 'pem')`,
		id, name, actor, actor+"/inbox")
	if followed {
		f.exec(`INSERT INTO follows(id, account_id, target_account_id, uri, accepted, is_local) VALUES (?, ?, ?, ?, 1, 0)`,
			uuid.New().String(), f.localID.String(), id, "https://local.example/follows/"+id)
	}
	return id, actor
}

// post stores a remote Create activity (CreateActivity also indexes it for search).
func (f *timelineFixture) post(actor string, at time.Time, fromRelay bool, inReplyTo string) (id uuid.UUID, objectURI string) {
	f.t.Helper()
	f.seq++
	id = uuid.New()
	objectURI = fmt.Sprintf("https://remote.example/notes/%d", f.seq)
	raw := fmt.Sprintf(`{"type":"Create","object":{"id":%q,"content":"post number %d"}}`, objectURI, f.seq)
	if err := f.d.CreateActivity(&domain.Activity{
		Id: id, ActivityURI: objectURI + "/activity", ActivityType: "Create", ActorURI: actor,
		ObjectURI: objectURI, InReplyTo: inReplyTo, RawJSON: raw, Processed: true,
		CreatedAt: at, FromRelay: fromRelay,
	}); err != nil {
		f.t.Fatalf("CreateActivity: %v", err)
	}
	return id, objectURI
}

// logActivity stores a non-Create activity.
func (f *timelineFixture) logActivity(typ, actor string, at time.Time, local bool) uuid.UUID {
	f.t.Helper()
	f.seq++
	id := uuid.New()
	uri := fmt.Sprintf("https://remote.example/activities/%d", f.seq)
	if err := f.d.CreateActivity(&domain.Activity{
		Id: id, ActivityURI: uri, ActivityType: typ, ActorURI: actor, ObjectURI: uri + "/object",
		RawJSON: `{"type":"` + typ + `"}`, Processed: true, CreatedAt: at, Local: local,
	}); err != nil {
		f.t.Fatalf("CreateActivity: %v", err)
	}
	return id
}

// remoteBoost records that a remote account boosted objectURI.
func (f *timelineFixture) remoteBoost(boosterID, objectURI string, at time.Time) {
	f.t.Helper()
	f.exec(`INSERT INTO boosts(id, account_id, remote_account_id, note_id, object_uri, uri, created_at) VALUES (?, '', ?, ?, ?, ?, ?)`,
		uuid.New().String(), boosterID, uuid.New().String(), objectURI, objectURI+"/boost/"+uuid.New().String(), at.Format(timestampLayout))
}

// localBooster creates a local account that alice follows and that boosted objectURI.
func (f *timelineFixture) localBooster(name, objectURI string, at time.Time) {
	f.t.Helper()
	id := uuid.New()
	createTestAccount(f.t, f.d, id, name, "ssh-key-"+id.String(), "webpub", "webpriv")
	f.exec(`INSERT INTO follows(id, account_id, target_account_id, uri, accepted, is_local) VALUES (?, ?, ?, ?, 1, 1)`,
		uuid.New().String(), f.localID.String(), id.String(), "https://local.example/follows/"+id.String())
	f.exec(`INSERT INTO boosts(id, account_id, note_id, object_uri, uri, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		uuid.New().String(), id.String(), uuid.New().String(), objectURI, objectURI+"/boost/"+id.String(), at.Format(timestampLayout))
}

func (f *timelineFixture) exists(id uuid.UUID) bool {
	f.t.Helper()
	var n int
	if err := f.d.db.QueryRow(`SELECT COUNT(*) FROM activities WHERE id = ?`, id.String()).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n == 1
}

func TestHomeTimeline_FillsPageDespiteDuplicateBoosts(t *testing.T) {
	f := newTimelineFixture(t)
	now := time.Now()
	// The author is not followed: their posts only reach the home timeline as boosts
	_, author := f.remote("author", false)

	// One popular post, boosted by many followed local accounts: the newest
	// rows of the boost query are all the same post.
	_, popular := f.post(author, now.Add(-time.Hour), false, "")
	for i := range 12 {
		f.localBooster(fmt.Sprintf("booster%d", i), popular, now.Add(-time.Duration(i)*time.Minute))
	}
	// Older posts, each boosted once
	var others []string
	for i := range 10 {
		_, uri := f.post(author, now.Add(-2*time.Hour-time.Duration(i)*time.Minute), false, "")
		others = append(others, uri)
	}
	for i, uri := range others {
		f.localBooster(fmt.Sprintf("single%d", i), uri, now.Add(-time.Hour-time.Duration(i)*time.Minute))
	}

	err, posts := f.d.ReadHomeTimelinePosts(f.localID, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(*posts) != 5 {
		t.Fatalf("expected a full page of 5 posts, got %d", len(*posts))
	}
	seen := map[uuid.UUID]bool{}
	for _, p := range *posts {
		if seen[p.ID] {
			t.Errorf("post %s listed twice", p.ID)
		}
		seen[p.ID] = true
		if p.BoostedBy == "" {
			t.Errorf("post %s should be shown as a boost", p.ID)
		}
	}
}

func TestHomeTimeline_ExcludesRepliesAndUnfollowed(t *testing.T) {
	f := newTimelineFixture(t)
	now := time.Now()
	_, followed := f.remote("followed", true)
	_, stranger := f.remote("stranger", false)

	top, topURI := f.post(followed, now.Add(-3*time.Minute), false, "")
	reply, _ := f.post(followed, now.Add(-2*time.Minute), false, topURI)
	strangerPost, _ := f.post(stranger, now.Add(-time.Minute), false, "")
	relayPost, _ := f.post(stranger, now, true, "")

	err, posts := f.d.ReadHomeTimelinePosts(f.localID, 50)
	if err != nil {
		t.Fatal(err)
	}
	got := map[uuid.UUID]bool{}
	for _, p := range *posts {
		got[p.ID] = true
	}
	if !got[top] || !got[relayPost] {
		t.Errorf("expected followed post and relay post, got %v", got)
	}
	if got[reply] {
		t.Error("replies must not be in the home timeline")
	}
	if got[strangerPost] {
		t.Error("posts of unfollowed accounts must not be in the home timeline")
	}
	if (*posts)[0].ID != relayPost {
		t.Error("expected newest post first")
	}
}

func TestGlobalTimeline_PagesAreDistinctAndFull(t *testing.T) {
	f := newTimelineFixture(t)
	now := time.Now()
	_, author := f.remote("author", false)
	_, popular := f.post(author, now.Add(-time.Hour), false, "")
	for i := range 8 {
		f.localBooster(fmt.Sprintf("booster%d", i), popular, now.Add(-time.Duration(i)*time.Second))
	}
	for i := range 12 {
		f.post(author, now.Add(-2*time.Hour-time.Duration(i)*time.Minute), false, "")
	}

	err, page1 := f.d.ReadGlobalTimelinePosts(5, 0)
	if err != nil {
		t.Fatal(err)
	}
	err, page2 := f.d.ReadGlobalTimelinePosts(5, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(*page1) != 5 || len(*page2) != 5 {
		t.Fatalf("expected two full pages, got %d and %d", len(*page1), len(*page2))
	}
	seen := map[string]bool{}
	for _, p := range append(*page1, *page2...) {
		if seen[p.NoteId] {
			t.Errorf("post %s appears twice across pages", p.NoteId)
		}
		seen[p.NoteId] = true
	}
	if (*page1)[0].BoostedBy == "" {
		t.Error("the boosted post should be shown with its booster")
	}

	count, err := f.d.CountGlobalTimelinePosts()
	if err != nil {
		t.Fatal(err)
	}
	if count != 13 {
		t.Errorf("CountGlobalTimelinePosts = %d, want 13", count)
	}
}

func TestTimelineQueries_UseTimeOrderedIndexes(t *testing.T) {
	f := newTimelineFixture(t)
	plan := func(query string, args ...any) string {
		rows, err := f.d.db.Query("EXPLAIN QUERY PLAN "+query, args...)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var b strings.Builder
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				t.Fatal(err)
			}
			b.WriteString(detail + "\n")
		}
		return b.String()
	}
	home := plan(sqlSelectHomeNonBoostPosts, f.localID.String(), 50)
	for _, idx := range []string{"idx_activities_timeline_top", "idx_activities_relay_timeline"} {
		if !strings.Contains(home, idx) {
			t.Errorf("home timeline does not use %s:\n%s", idx, home)
		}
	}
	global := plan(sqlSelectGlobalTimelinePosts, 50)
	for _, idx := range []string{"idx_activities_timeline_top", "idx_boosts_remote_timeline", "idx_boosts_local_timeline"} {
		if !strings.Contains(global, idx) {
			t.Errorf("global timeline does not use %s:\n%s", idx, global)
		}
	}
}

func TestEnsureTimelineIndexes_DropsObsoleteIndexes(t *testing.T) {
	d := setupFileDB(t)
	if _, err := d.db.Exec(`CREATE INDEX IF NOT EXISTS idx_activities_global_timeline ON activities(activity_type, local, in_reply_to, created_at DESC) WHERE activity_type = 'Create' AND local = 0`); err != nil {
		t.Fatal(err)
	}
	d.ensureTimelineIndexes()
	for _, name := range obsoleteIndexes {
		var n int
		d.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, name).Scan(&n)
		if n != 0 {
			t.Errorf("index %s still exists", name)
		}
	}
	for _, idx := range timelineIndexes {
		var n int
		d.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, idx.name).Scan(&n)
		if n != 1 {
			t.Errorf("index %s missing", idx.name)
		}
	}
}

func TestReadActivityByObjectURI_UnknownReturnsNil(t *testing.T) {
	f := newTimelineFixture(t)
	_, actor := f.remote("someone", false)
	// The URI only appears inside raw_json of another activity: no match
	f.post(actor, time.Now(), false, "https://remote.example/notes/unknown")
	err, act := f.d.ReadActivityByObjectURI("https://remote.example/notes/unknown")
	if err != nil || act != nil {
		t.Fatalf("expected (nil, nil), got (%v, %v)", err, act)
	}
}

func TestPurgeExpiredActivities_RelayPosts(t *testing.T) {
	f := newTimelineFixture(t)
	now := time.Now()
	old := now.AddDate(0, 0, -40)
	_, stranger := f.remote("stranger", false)
	_, followed := f.remote("followed", true)
	boosterID, _ := f.remote("booster", true)

	expired, _ := f.post(stranger, old, true, "")
	recent, _ := f.post(stranger, now.AddDate(0, 0, -5), true, "")
	ofFollowed, _ := f.post(followed, old, true, "")
	liked, likedURI := f.post(stranger, old, true, "")
	f.exec(`INSERT INTO likes(id, account_id, note_id, uri, object_uri) VALUES (?, ?, ?, ?, ?)`,
		uuid.New().String(), f.localID.String(), uuid.New().String(), likedURI+"/like", likedURI)
	boosted, boostedURI := f.post(stranger, old, true, "")
	f.remoteBoost(boosterID, boostedURI, old)
	repliedLocally, repliedURI := f.post(stranger, old, true, "")
	if _, err := f.d.CreateNoteWithReply(f.localID, "my reply", repliedURI); err != nil {
		t.Fatal(err)
	}
	withFollowedReply, threadURI := f.post(stranger, old, true, "")
	f.post(followed, old, false, threadURI)

	// A relay reply to a kept post: deleted, and the parent's count goes down
	parent, parentURI := f.post(followed, old, false, "")
	f.exec(`UPDATE activities SET reply_count = 1 WHERE id = ?`, parent.String())
	relayReply, _ := f.post(stranger, old, true, parentURI)

	res, err := f.d.PurgeExpiredActivities(RetentionPolicy{RelayDays: 30}, now)
	if err != nil {
		t.Fatal(err)
	}
	if res.RelayPosts != 2 {
		t.Errorf("expected 2 relay posts removed, got %d", res.RelayPosts)
	}
	for name, id := range map[string]uuid.UUID{"expired": expired, "relay reply": relayReply} {
		if f.exists(id) {
			t.Errorf("%s relay post should be removed", name)
		}
	}
	for name, id := range map[string]uuid.UUID{
		"recent": recent, "of followed account": ofFollowed, "liked": liked, "boosted": boosted,
		"replied locally": repliedLocally, "with reply from followed": withFollowedReply, "parent": parent,
	} {
		if !f.exists(id) {
			t.Errorf("%s post must be kept", name)
		}
	}

	var replyCount int
	f.d.db.QueryRow(`SELECT reply_count FROM activities WHERE id = ?`, parent.String()).Scan(&replyCount)
	if replyCount != 0 {
		t.Errorf("parent reply_count = %d, want 0 after its reply was purged", replyCount)
	}

	// Search index entries of removed posts are gone, the others stay
	var lookups int
	f.d.db.QueryRow(`SELECT COUNT(*) FROM posts_fts_lookup WHERE source_id IN (?, ?)`, expired.String(), relayReply.String()).Scan(&lookups)
	if lookups != 0 {
		t.Errorf("search lookup rows of purged posts remain: %d", lookups)
	}
	var lookupCount, ftsCount int
	f.d.db.QueryRow(`SELECT COUNT(*) FROM posts_fts_lookup`).Scan(&lookupCount)
	f.d.db.QueryRow(`SELECT COUNT(*) FROM posts_fts`).Scan(&ftsCount)
	if lookupCount != ftsCount {
		t.Errorf("search index out of sync: %d lookup rows, %d index rows", lookupCount, ftsCount)
	}
}

func TestPurgeExpiredActivities_LogActivities(t *testing.T) {
	f := newTimelineFixture(t)
	now := time.Now()
	old := now.AddDate(0, 0, -10)
	_, actor := f.remote("someone", false)

	oldDelete := f.logActivity("Delete", actor, old, false)
	oldUndo := f.logActivity("Undo", actor, old, false)
	recentDelete := f.logActivity("Delete", actor, now.AddDate(0, 0, -1), false)
	oldFollow := f.logActivity("Follow", actor, old, false)
	oldAccept := f.logActivity("Accept", actor, old, false)
	ownOld := f.logActivity("Follow", actor, old, true)
	oldCreate, _ := f.post(actor, old, false, "")

	res, err := f.d.PurgeExpiredActivities(RetentionPolicy{ActivityLogDays: 7}, now)
	if err != nil {
		t.Fatal(err)
	}
	if res.LogActivities != 2 || res.RelayPosts != 0 {
		t.Errorf("unexpected result %+v", res)
	}
	if f.exists(oldDelete) || f.exists(oldUndo) {
		t.Error("old Delete/Undo should be removed")
	}
	for name, id := range map[string]uuid.UUID{"recent delete": recentDelete, "follow": oldFollow, "accept": oldAccept, "local": ownOld, "create": oldCreate} {
		if !f.exists(id) {
			t.Errorf("%s must be kept", name)
		}
	}
}

func TestPurgeExpiredActivities_ManyBatches(t *testing.T) {
	f := newTimelineFixture(t)
	now := time.Now()
	old := now.AddDate(0, 0, -60)
	_, stranger := f.remote("stranger", false)
	_, followed := f.remote("followed", true)
	// Kept rows older than the deleted ones must not stop the batching
	for i := range 30 {
		f.post(followed, old.Add(-time.Duration(i)*time.Hour), true, "")
	}
	total := retentionBatchSize*2 + 7
	tx, err := f.d.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := range total {
		at := old.Add(time.Duration(i) * time.Second).Format(timestampLayout)
		uri := fmt.Sprintf("https://remote.example/bulk/%d", i)
		if _, err := tx.Exec(sqlInsertActivity, uuid.New().String(), uri+"/a", "Create", stranger, uri, "", "", `{}`, 1, 0, at, 1); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	res, err := f.d.PurgeExpiredActivities(RetentionPolicy{RelayDays: 30}, now)
	if err != nil {
		t.Fatal(err)
	}
	if res.RelayPosts != total {
		t.Errorf("removed %d relay posts, want %d", res.RelayPosts, total)
	}
}

func TestPurgeExpiredActivities_Disabled(t *testing.T) {
	f := newTimelineFixture(t)
	_, stranger := f.remote("stranger", false)
	id, _ := f.post(stranger, time.Now().AddDate(-1, 0, 0), true, "")
	res, err := f.d.PurgeExpiredActivities(RetentionPolicy{}, time.Now())
	if err != nil || res != (RetentionResult{}) {
		t.Fatalf("expected nothing removed, got %+v %v", res, err)
	}
	if !f.exists(id) {
		t.Error("post removed although retention is disabled")
	}
}

func TestEnableIncrementalVacuum(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vacuum.db")
	sqlDB, err := sql.Open("sqlite", buildDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sqlDB.Close() })
	d := &DB{db: sqlDB}
	if _, err := sqlDB.Exec(`PRAGMA auto_vacuum = NONE; CREATE TABLE junk(x TEXT); INSERT INTO junk VALUES (randomblob(100000))`); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlDB.Exec(`DELETE FROM junk`); err != nil {
		t.Fatal(err)
	}
	d.EnableIncrementalVacuum()
	var mode int
	if err := sqlDB.QueryRow(`PRAGMA auto_vacuum`).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != 2 {
		t.Fatalf("auto_vacuum = %d, want 2 (INCREMENTAL)", mode)
	}
	applied, _ := d.AppliedMigrations()
	if !strings.Contains(strings.Join(applied, ","), migrationIncrementalVacuum) {
		t.Error("migration not recorded")
	}
	// Freed pages are released now
	sqlDB.Exec(`INSERT INTO junk VALUES (randomblob(200000))`)
	sqlDB.Exec(`DELETE FROM junk`)
	d.ReclaimFreePages()
	var free int
	sqlDB.QueryRow(`PRAGMA freelist_count`).Scan(&free)
	if free != 0 {
		t.Errorf("freelist_count = %d after ReclaimFreePages", free)
	}
}

func TestAddFTSPrefixIndex_KeepsRowsAndRowids(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fts.db")
	sqlDB, err := sql.Open("sqlite", buildDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sqlDB.Close() })
	d := &DB{db: sqlDB}
	if _, err := sqlDB.Exec(`CREATE VIRTUAL TABLE posts_fts USING fts5(content, author, tokenize='unicode61');
		INSERT INTO posts_fts(rowid, content, author) VALUES (7, 'golang release notes', '@a@x'), (42, 'linux kernel', '@b@y')`); err != nil {
		t.Fatal(err)
	}
	if err := d.addFTSPrefixIndex(); err != nil {
		t.Fatal(err)
	}
	var ddl string
	sqlDB.QueryRow(`SELECT sql FROM sqlite_master WHERE name = 'posts_fts'`).Scan(&ddl)
	if !strings.Contains(ddl, "prefix") {
		t.Fatalf("prefix index missing: %s", ddl)
	}
	var rowid int
	if err := sqlDB.QueryRow(`SELECT rowid FROM posts_fts WHERE posts_fts MATCH '"lin"*'`).Scan(&rowid); err != nil || rowid != 42 {
		t.Fatalf("prefix search after rebuild: rowid=%d err=%v", rowid, err)
	}
	// Running it again is a no-op
	if err := d.addFTSPrefixIndex(); err != nil {
		t.Fatal(err)
	}
}

func TestSearchPosts_RanksAndSnippets(t *testing.T) {
	f := newTimelineFixture(t)
	_, actor := f.remote("someone", false)
	now := time.Now()
	for i := range 5 {
		f.post(actor, now.Add(-time.Duration(i)*time.Minute), false, "")
	}
	err, results := f.d.SearchPosts("post", 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 3 {
		t.Fatalf("expected 3 results, got %d", len(results))
	}
	for _, r := range results {
		if !strings.Contains(r.Snippet, "<<post>>") {
			t.Errorf("snippet without highlight: %q", r.Snippet)
		}
		if r.Author != "@someone@remote.example" {
			t.Errorf("unexpected author %q", r.Author)
		}
	}
	// A query of one-letter words is not run at all
	err, results = f.d.SearchPosts("a b", 3)
	if err != nil || len(results) != 0 {
		t.Errorf("one-letter query: %v %v", results, err)
	}
}
