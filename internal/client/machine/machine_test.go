package machine

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/apply/applytest"
	"github.com/zeyrie/quiver/internal/client/clienttest"
	"github.com/zeyrie/quiver/internal/client/config"
	"github.com/zeyrie/quiver/internal/client/fakeserver"
	"github.com/zeyrie/quiver/internal/client/importer"
	"github.com/zeyrie/quiver/internal/client/keychain"
	"github.com/zeyrie/quiver/internal/client/manifest"
	"github.com/zeyrie/quiver/internal/client/targets/store"
)

func newDeps(t *testing.T, kc keychain.Store) (*Deps, *fakeserver.Server) {
	t.Helper()
	sb := clienttest.New(t)
	srv := fakeserver.New(t)
	return &Deps{Paths: sb.Paths, Keychain: kc, HTTP: srv.Client(), Targets: []apply.Target{store.New(), applytest.Fake{}},
		// Never consult this Mac's real PATH for target detection.
		LookPath: func(string) (string, error) { return "", exec.ErrNotFound }}, srv
}

func instant(context.Context, time.Duration) error { return nil }

func enrollOpts(srv *fakeserver.Server) EnrollOptions {
	return EnrollOptions{ServerURL: srv.URL, Hostname: "h", Platform: "darwin/arm64", Wait: instant}
}

// brokenKeychain fails every read.
type brokenKeychain struct{ *keychain.Memory }

func (brokenKeychain) Get(string) ([]byte, error) { return nil, errors.New("keychain is locked") }

func TestEnrollRefusals(t *testing.T) {
	ctx := context.Background()

	// Enrolled, but the token went missing: still refused (enrolling again would replace the machine key).
	kc := keychain.NewMemory()
	d, srv := newDeps(t, kc)
	if err := d.Paths.Ensure(); err != nil {
		t.Fatal(err)
	}
	if err := config.Save(d.Paths.ConfigFile(), config.Config{ServerURL: srv.URL, MachineID: "m-old"}); err != nil {
		t.Fatal(err)
	}
	if err := kc.Set(keychain.AccountMachineKey, bytes.Repeat([]byte{7}, 32)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Enroll(ctx, enrollOpts(srv)); !errors.Is(err, ErrAlreadyEnrolled) {
		t.Fatalf("err = %v, want ErrAlreadyEnrolled", err)
	}
	if k, _ := kc.Get(keychain.AccountMachineKey); !bytes.Equal(k, bytes.Repeat([]byte{7}, 32)) {
		t.Fatal("the existing machine key was replaced")
	}

	// Not enrolled, but a machine key is left over: refused, key untouched.
	if err := os.Remove(d.Paths.ConfigFile()); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Enroll(ctx, enrollOpts(srv)); !errors.Is(err, ErrKeyExists) {
		t.Fatalf("err = %v, want ErrKeyExists", err)
	}
	if k, _ := kc.Get(keychain.AccountMachineKey); !bytes.Equal(k, bytes.Repeat([]byte{7}, 32)) {
		t.Fatal("the existing machine key was replaced")
	}
	if len(srv.Enrollments()) != 0 {
		t.Fatal("contacted the server despite refusing")
	}

	// The keychain can't be read: refused, nothing written.
	bk := brokenKeychain{keychain.NewMemory()}
	d2, srv2 := newDeps(t, bk)
	if _, err := d2.Enroll(ctx, enrollOpts(srv2)); err == nil || !strings.Contains(err.Error(), "locked") || len(srv2.Enrollments()) != 0 {
		t.Fatalf("err = %v", err)
	}
	if accts, _ := bk.List(); len(accts) != 0 {
		t.Fatalf("keychain written: %v", accts)
	}

	// Another quiver holds the lock: refused.
	d3, srv3 := newDeps(t, keychain.NewMemory())
	unlock, err := d3.Lock()
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if _, err := d3.Enroll(ctx, enrollOpts(srv3)); err == nil {
		t.Fatal("enrolled while another quiver held the lock")
	}
}

func TestEnrollThenSyncAndRevoke(t *testing.T) {
	ctx := context.Background()
	kc := keychain.NewMemory()
	d, srv := newDeps(t, kc)
	srv.ApproveAfterPolls = 2
	srv.SetManifest(manifest.Manifest{Revision: 4, Profile: "p", Targets: []string{applytest.FakeName}})
	cfg, err := d.Enroll(ctx, enrollOpts(srv))
	if err != nil || cfg.MachineID != "m-test-1" {
		t.Fatalf("Enroll: %+v %v", cfg, err)
	}

	f, err := d.Fetch(ctx)
	if err != nil || f.Source != SourceServer || f.Manifest.Revision != 4 {
		t.Fatalf("Fetch: %+v %v", f, err)
	}
	e, p, err := d.Plan(ctx, f, PlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	sr, err := d.Apply(ctx, f, e, p, apply.Options{})
	if err != nil || !sr.Reported || sr.Result.AppliedRevision != 4 {
		t.Fatalf("Apply: %+v %v", sr, err)
	}
	if f, err := d.Fetch(ctx); err != nil || f.Source != SourceNotModified {
		t.Fatalf("second Fetch: %+v %v", f, err)
	}

	hooked := false
	d.OnRevoked = append(d.OnRevoked, func(context.Context) error { hooked = true; return nil })
	srv.Revoke()
	_, err = d.Fetch(ctx)
	var re *RevokedError
	if !errors.As(err, &re) || re.WipeErr != nil || !hooked {
		t.Fatalf("err = %v, hook ran = %v", err, hooked)
	}
	if accts, _ := kc.List(); len(accts) != 0 {
		t.Fatalf("keychain not wiped: %v", accts)
	}
	if c, err := config.Load(d.Paths.ConfigFile()); err != nil || c.Enrolled() {
		t.Fatalf("config after revoke: %+v %v", c, err)
	}
	if _, err := d.Fetch(ctx); !errors.Is(err, ErrNotEnrolled) {
		t.Fatalf("after revoke: %v", err)
	}
	st, err := d.Status(ctx)
	if err != nil || st.Enrolled || st.TokenPresent || st.AppliedRevision != 4 {
		t.Fatalf("status: %+v %v", st, err)
	}
}

// S3: the import journal belongs to one enrollment. Read under another account (or server, or machine) it's
// cleared, file and all, so a same-named profile in that account is never taken for import's own.
func TestJournalIsBoundToTheEnrollment(t *testing.T) {
	d, _ := newDeps(t, keychain.NewMemory())
	if err := d.Paths.Ensure(); err != nil {
		t.Fatal(err)
	}
	if err := config.Save(d.Paths.ConfigFile(), config.Config{ServerURL: "https://q.example", MachineID: "m-1", Account: "ann"}); err != nil {
		t.Fatal(err)
	}
	j, err := d.Journal()
	if err != nil {
		t.Fatal(err)
	}
	j.Profiles = []importer.CreatedProfile{{Slug: "work", ID: "ann-work"}}
	if err := d.SaveJournal(j); err != nil {
		t.Fatal(err)
	}
	if j, err := d.Journal(); err != nil || len(j.Profiles) != 1 {
		t.Fatalf("same enrollment: %+v, %v", j, err)
	}

	if err := config.Save(d.Paths.ConfigFile(), config.Config{ServerURL: "https://q.example", MachineID: "m-2", Account: "bob"}); err != nil {
		t.Fatal(err)
	}
	j, err = d.Journal()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := j.Created("work"); ok || j.Account != "bob" || j.MachineID != "m-2" {
		t.Fatalf("another account's journal = %+v; want an empty one for bob", j)
	}
	if _, err := os.Stat(filepath.Join(d.Paths.StateDir, importer.JournalFile)); !os.IsNotExist(err) {
		t.Fatalf("the other enrollment's import.json is still there: %v", err)
	}
}
