package storetest_test

import (
	"context"
	"testing"

	"github.com/zeyrie/quiver/internal/store/storetest"
)

// Two databases must be separate: a table made in one is not visible in the other.
func TestNewGivesEachTestItsOwnDatabase(t *testing.T) {
	ctx := context.Background()
	a := storetest.New(t)
	b := storetest.New(t)

	if _, err := a.Pool.Exec(ctx, "CREATE TABLE only_in_a (id int)"); err != nil {
		t.Fatalf("create table in a: %v", err)
	}
	var exists bool
	if err := b.Pool.QueryRow(ctx, "SELECT to_regclass('only_in_a') IS NOT NULL").Scan(&exists); err != nil {
		t.Fatalf("query b: %v", err)
	}
	if exists {
		t.Fatal("table created in database a is visible in database b")
	}
}
