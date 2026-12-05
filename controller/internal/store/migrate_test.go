package store

import "testing"

// Applying the migrations needs Postgres; make e2e-controller covers it.
func TestListMigrations(t *testing.T) {
	list, err := listMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) == 0 || list[0].version != 1 {
		t.Fatalf("migrations = %v, want the first one to be version 1", list)
	}
}
