package textdiff

import "testing"

func TestUnified(t *testing.T) {
	if Unified("a", "b", []byte("x\n"), []byte("x\n")) != "" {
		t.Fatal("equal inputs should give no diff")
	}
	a := "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n"
	b := "1\n2\n3\n4\nfive\n6\n7\n8\n9\n10\neleven"
	got := Unified("old", "new", []byte(a), []byte(b))
	want := "--- old\n+++ new\n" +
		"@@ -2,9 +2,10 @@\n 2\n 3\n 4\n-5\n+five\n 6\n 7\n 8\n 9\n 10\n+eleven\n\\ No newline at end of file\n"
	far := "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n11\n12\n"
	farB := "one\n2\n3\n4\n5\n6\n7\n8\n9\n10\n11\ntwelve\n"
	wantFar := "--- a\n+++ b\n@@ -1,4 +1,4 @@\n-1\n+one\n 2\n 3\n 4\n@@ -9,4 +9,4 @@\n 9\n 10\n 11\n-12\n+twelve\n"
	if got := Unified("a", "b", []byte(far), []byte(farB)); got != wantFar {
		t.Fatalf("two hunks:\n%s", got)
	}
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	if got := Unified("old", "new", nil, []byte("new\n")); got != "--- old\n+++ new\n@@ -0,0 +1 @@\n+new\n" {
		t.Fatalf("create: %q", got)
	}
}
