package db

import (
	"slices"
	"strings"
	"testing"
)

func TestRunMigrations_RecordsDataMigrations(t *testing.T) {
	d := setupFileDB(t)

	applied, err := d.AppliedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{migrationBackfillObjectURIs, migrationSeedInfoBoxes, migrationForeignKeyOrphans} {
		if !slices.Contains(applied, name) {
			t.Errorf("expected %s to be recorded, got %v", name, applied)
		}
	}
}

func TestRunMigrations_DataMigrationsRunOnce(t *testing.T) {
	d := setupFileDB(t)

	// The first run seeded default info boxes; an admin deletes all of them
	if _, err := d.db.Exec(`DELETE FROM info_boxes`); err != nil {
		t.Fatal(err)
	}

	// Restart: schema steps run again, the seed must not
	if err := d.RunMigrations(); err != nil {
		t.Fatalf("second RunMigrations: %v", err)
	}
	var count int
	if err := d.db.QueryRow(`SELECT COUNT(*) FROM info_boxes`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Errorf("info boxes were re-seeded on restart (%d rows)", count)
	}
}

func TestRunOnce_FailureIsRetried(t *testing.T) {
	d := setupFileDB(t)
	calls := 0
	failing := func() error { calls++; return errTest }
	if err := d.runOnce("test_failing", failing); err == nil {
		t.Fatal("expected error")
	}
	ok := func() error { calls++; return nil }
	if err := d.runOnce("test_failing", ok); err != nil {
		t.Fatal(err)
	}
	if err := d.runOnce("test_failing", ok); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Errorf("expected failed migration to be retried once and then skipped, got %d calls", calls)
	}
}

type testError string

func (e testError) Error() string { return string(e) }

const errTest = testError("boom")

func TestDeleteAccount_ReservesUsername(t *testing.T) {
	d := setupFileDB(t)
	id := insertTestAccount(t, d, "carol")

	if err := d.DeleteAccount(id); err != nil {
		t.Fatalf("DeleteAccount: %v", err)
	}

	for _, name := range []string{"carol", "Carol", "CAROL"} {
		reserved, err := d.IsUsernameReserved(name)
		if err != nil {
			t.Fatal(err)
		}
		if !reserved {
			t.Errorf("%s should be reserved after deletion", name)
		}
	}

	// A new account cannot take the name
	newID := insertTestAccount(t, d, "tmp-new-user")
	err := d.UpdateLoginById("carol", "Carol", "", newID)
	if err == nil || !strings.Contains(err.Error(), "deleted account") {
		t.Fatalf("expected reserved username to be rejected, got %v", err)
	}

	// Other names still work
	if err := d.UpdateLoginById("dave", "Dave", "", newID); err != nil {
		t.Fatalf("unexpected error for free username: %v", err)
	}
}
