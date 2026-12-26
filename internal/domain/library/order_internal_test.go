package library

import (
	"testing"

	"github.com/zeyrie/quiver/internal/store/db"
)

func rowsAt(positions ...int32) []db.LockInstructionsForOrderRow {
	rows := make([]db.LockInstructionsForOrderRow, len(positions))
	for i, p := range positions {
		rows[i] = db.LockInstructionsForOrderRow{Position: p}
	}
	return rows
}

func TestOrderPositions(t *testing.T) {
	// Distinct positions are reused as they are.
	if got := orderPositions(rowsAt(-5, 3, 900)); got[0] != -5 || got[1] != 3 || got[2] != 900 {
		t.Errorf("distinct = %v", got)
	}
	// A tie renumbers 0, 1000, 2000, ….
	if got := orderPositions(rowsAt(0, 0, 4)); got[0] != 0 || got[1] != 1000 || got[2] != 2000 {
		t.Errorf("tie = %v", got)
	}
	if got := orderPositions(rowsAt(3)); got[0] != 3 {
		t.Errorf("one = %v", got)
	}
	if got := orderPositions(nil); len(got) != 0 {
		t.Errorf("none = %v", got)
	}
	// 1001 fit in steps of 1000; more are spread over the whole range, strictly increasing and in bounds.
	for _, n := range []int{1001, 1002, MaxOrderSlugs} {
		got := orderPositions(make([]db.LockInstructionsForOrderRow, n))
		if got[0] < MinPosition || got[n-1] > MaxPosition {
			t.Errorf("n=%d: range %d..%d", n, got[0], got[n-1])
		}
		for i := 1; i < n; i++ {
			if got[i] <= got[i-1] {
				t.Fatalf("n=%d: not increasing at %d: %d, %d", n, i, got[i-1], got[i])
			}
		}
	}
}
