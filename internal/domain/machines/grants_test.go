package machines_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"github.com/zeyrie/gokit/secret"

	"github.com/zeyrie/quiver/internal/actor"
	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/auth/authtest"
	"github.com/zeyrie/quiver/internal/domain/library"
	"github.com/zeyrie/quiver/internal/domain/machines"
)

// grantMachine enrolls a machine and returns its actor.
func (e *env) grantMachine() actor.Actor {
	e.t.Helper()
	enrolled := e.approveAndPoll(e.enroll(), "personal")
	m, err := e.svc.AuthenticateMachine(context.Background(), enrolled.Token)
	if err != nil {
		e.t.Fatal(err)
	}
	return m
}

// issued runs a grant through approval and pickup and returns its token.
func (e *env) issued(m actor.Actor, profile string) (machines.GrantStarted, string) {
	e.t.Helper()
	ctx := context.Background()
	gs, err := e.svc.RequestGrant(ctx, m, machines.GrantInput{Purpose: machines.GrantPurposeImport, Profile: profile})
	if err != nil {
		e.t.Fatal(err)
	}
	e.secrets = append(e.secrets, gs.UserCode)
	if _, err := e.svc.DecideGrant(ctx, e.actor, gs.UserCode, true); err != nil {
		e.t.Fatal(err)
	}
	tok, err := e.svc.PickUpGrant(ctx, m, gs.Grant.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	e.secrets = append(e.secrets, tok.Token)
	return gs, tok.Token
}

// Only a machine asks for and picks up grants; only its user finds and decides them.
func TestGrantActors(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	m := e.grantMachine()

	_, err := e.svc.RequestGrant(ctx, e.actor, machines.GrantInput{Purpose: machines.GrantPurposeImport, Profile: "x"})
	wantKind(t, err, apperr.KindForbidden)
	gs, err := e.svc.RequestGrant(ctx, m, machines.GrantInput{Purpose: machines.GrantPurposeImport, Profile: "x"})
	if err != nil {
		t.Fatal(err)
	}
	e.secrets = append(e.secrets, gs.UserCode)
	_, err = e.svc.DecideGrant(ctx, m, gs.UserCode, true)
	wantKind(t, err, apperr.KindForbidden)
	_, err = e.svc.FindGrant(ctx, m, gs.UserCode)
	wantKind(t, err, apperr.KindForbidden)
	_, err = e.svc.PickUpGrant(ctx, e.actor, gs.Grant.ID)
	wantKind(t, err, apperr.KindForbidden)

	// The token's actor carries the grant's scopes and the owner; it can't ask for grants itself.
	_, tok := e.issued(m, "x")
	ta, err := e.svc.AuthenticateGrantToken(ctx, tok)
	if err != nil {
		t.Fatal(err)
	}
	if ta.Kind != actor.Token || ta.OwnerID != e.actor.ID || len(ta.Scopes) != 1 || ta.Scopes[0] != "library:import" || ta.GrantProfile != "x" {
		t.Fatalf("token actor = %+v", ta)
	}
	_, err = e.svc.RequestGrant(ctx, ta, machines.GrantInput{Purpose: machines.GrantPurposeImport, Profile: "x"})
	wantKind(t, err, apperr.KindForbidden)
	authtest.AssertNoLeak(t, "the log", e.f.Logs.String(), e.secrets...)
}

// grantStatus returns the machine_grants.status of the grant that issued tok (via its token hash).
func (e *env) grantStatus(ctx context.Context, tok string) string {
	e.t.Helper()
	var status string
	if err := e.f.Store.Pool.QueryRow(ctx, `SELECT status FROM machine_grants WHERE token_hash = $1`, secret.Hash(tok)).Scan(&status); err != nil {
		e.t.Fatalf("grant status: %v", err)
	}
	return status
}

// A machine's open import grant ends when the machine is revoked in the console too (the same revoke path as
// the machine's own self-revoke and the inactivity job): the grant row is revoked, and the machine.revoked
// event counts it in grants_revoked.
func TestUserRevokeEndsOpenGrants(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	enrolled := e.approveAndPoll(e.enroll(), "personal")
	m, err := e.svc.AuthenticateMachine(ctx, enrolled.Token)
	if err != nil {
		t.Fatalf("AuthenticateMachine: %v", err)
	}
	_, grantTok := e.issued(m, "imported")
	if st := e.grantStatus(ctx, grantTok); st != "issued" {
		t.Fatalf("grant status = %q before the revoke, want issued", st)
	}
	revoked, err := e.svc.Revoke(ctx, e.actor, enrolled.MachineID, "lost")
	if err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if revoked.Status != "revoked" || revoked.RevokeReason != machines.ReasonUser {
		t.Fatalf("revoked = %+v", revoked)
	}
	if st := e.grantStatus(ctx, grantTok); st != "revoked" {
		t.Errorf("grant status after Revoke = %q, want revoked", st)
	}
	var grantsRevoked int
	if err := e.f.Store.Pool.QueryRow(ctx, `SELECT (data->>'grants_revoked')::int FROM events WHERE kind = $1 AND subject_id = $2`,
		machines.EventMachineRevoked, enrolled.MachineID).Scan(&grantsRevoked); err != nil {
		t.Fatalf("grants_revoked in the machine.revoked event: %v", err)
	}
	if grantsRevoked != 1 {
		t.Errorf("machine.revoked event grants_revoked = %d, want 1", grantsRevoked)
	}
	// Revoking again (already revoked) changes nothing and emits nothing more.
	if _, err := e.svc.Revoke(ctx, e.actor, enrolled.MachineID, "lost"); err != nil {
		t.Fatalf("second Revoke: %v", err)
	}
	if n := e.countEvents(ctx, "kind = $1 AND subject_id = $2", machines.EventMachineRevoked, enrolled.MachineID); n != 1 {
		t.Errorf("machine.revoked events = %d, want 1", n)
	}
}

// The daily job deletes ended grants after 30 days and keeps their events.
func TestMaintainDeletesOldGrants(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	m := e.grantMachine()
	gs, _ := e.issued(m, "x")
	if err := e.svc.RevokeGrant(ctx, m, gs.Grant.ID); err != nil {
		t.Fatal(err)
	}
	e.issued(m, "y") // an issued token: it expires after an hour
	// A pending request: it expires after 10 minutes. (Asking revokes the open "y" grant.)
	if _, err := e.svc.RequestGrant(ctx, m, machines.GrantInput{Purpose: machines.GrantPurposeImport, Profile: "z"}); err != nil {
		t.Fatal(err)
	}

	res, err := e.svc.Maintain(ctx)
	if err != nil || res.DeletedGrants != 0 {
		t.Fatalf("Maintain now: %+v %v", res, err)
	}
	e.f.Clock.Advance(31 * 24 * time.Hour)
	res, err = e.svc.Maintain(ctx)
	if err != nil || res.DeletedGrants != 3 {
		t.Fatalf("Maintain after 31 days: %+v %v", res, err)
	}
	if n := e.countEvents(ctx, "kind = $1", machines.EventGrantRequested); n != 3 {
		t.Errorf("grant.requested events = %d, want 3 (events stay)", n)
	}
}

// The domain narrows an import token by itself, without the API guard: it adds to the library and fills its own
// profile, and changes or removes nothing else.
func TestImportTokenInTheDomain(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	m := e.grantMachine()
	_, tok := e.issued(m, "imported")
	ta, err := e.svc.AuthenticateGrantToken(ctx, tok)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.lib.CreateInstruction(ctx, ta, library.CreateInstructionInput{Slug: "imp", Title: "Imp", Body: []byte("x\n")}); err != nil {
		t.Fatalf("CreateInstruction: %v", err)
	}
	_, err = e.lib.CreateProfile(ctx, ta, library.CreateProfileInput{Slug: "other", Name: "Other"})
	wantKind(t, err, apperr.KindForbidden)
	_, err = e.lib.CreateProfile(ctx, ta, library.CreateProfileInput{Slug: "imported", Name: "Imported", ParentSlug: "personal"})
	wantKind(t, err, apperr.KindForbidden)
	if _, err := e.lib.CreateProfile(ctx, ta, library.CreateProfileInput{Slug: "imported", Name: "Imported"}); err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	if _, err := e.lib.ReplaceProfileItems(ctx, ta, "imported", 1, nil); err != nil {
		t.Fatalf("ReplaceProfileItems on its profile: %v", err)
	}
	_, err = e.lib.ReplaceProfileItems(ctx, ta, "personal", 1, nil)
	wantKind(t, err, apperr.KindForbidden)
	name := "pwned"
	_, err = e.lib.UpdateProfile(ctx, ta, "personal", library.UpdateProfileInput{Name: &name})
	wantKind(t, err, apperr.KindForbidden)
	wantKind(t, e.lib.DeleteProfile(ctx, ta, "imported"), apperr.KindForbidden)
	_, err = e.lib.UpdateInstruction(ctx, ta, "imp", library.UpdateInstructionInput{Title: &name})
	wantKind(t, err, apperr.KindForbidden)
	// Even a token whose grant named an existing profile (as an older server allowed) fills and moves to only a
	// profile its machine's grants created.
	named := ta
	named.GrantProfile = "personal"
	_, err = e.lib.ReplaceProfileItems(ctx, named, "personal", 1, nil)
	wantKind(t, err, apperr.KindForbidden)
	personal := "personal"
	_, err = e.svc.Update(ctx, named, m.ID, machines.UpdateInput{Profile: &personal})
	wantKind(t, err, apperr.KindForbidden)
	// A token of another machine's grant can't fill the profile this machine's grant created.
	foreign := ta
	foreign.GrantMachine = uuid.New()
	_, err = e.lib.ReplaceProfileItems(ctx, foreign, "imported", 2, nil)
	wantKind(t, err, apperr.KindForbidden)
	// And a grant for an existing profile is refused, unless this machine's grant created it.
	_, err = e.svc.RequestGrant(ctx, m, machines.GrantInput{Purpose: machines.GrantPurposeImport, Profile: "personal"})
	wantCode(t, err, machines.CodeProfileExists)
	if _, err := e.svc.RequestGrant(ctx, m, machines.GrantInput{Purpose: machines.GrantPurposeImport, Profile: "imported"}); err != nil {
		t.Fatalf("re-import grant: %v", err)
	}
}

// S6: eight machines' worth of parallel pickups of one approved grant hand out exactly one token, every round.
func TestConcurrentGrantPickupsHandOutOneToken(t *testing.T) {
	e := newEnvWithConns(t, 20)
	ctx := context.Background()
	m := e.grantMachine()
	for round := range 10 {
		gs, err := e.svc.RequestGrant(ctx, m, machines.GrantInput{Purpose: machines.GrantPurposeImport, Profile: "imported"})
		if err != nil {
			t.Fatal(err)
		}
		e.secrets = append(e.secrets, gs.UserCode)
		if _, err := e.svc.DecideGrant(ctx, e.actor, gs.UserCode, true); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var wins atomic.Int32
		for range 8 {
			wg.Go(func() {
				tok, err := e.svc.PickUpGrant(ctx, m, gs.Grant.ID)
				if err == nil {
					wins.Add(1)
					e.mu.Lock()
					e.secrets = append(e.secrets, tok.Token)
					e.mu.Unlock()
				}
			})
		}
		wg.Wait()
		if n := wins.Load(); n != 1 {
			t.Fatalf("round %d: %d pickups succeeded, want exactly 1", round, n)
		}
	}
}

// S6: an approve racing a deny of the same grant: exactly one of them decides it, every round.
func TestConcurrentGrantDecisionsDecideOnce(t *testing.T) {
	e := newEnvWithConns(t, 20)
	ctx := context.Background()
	m := e.grantMachine()
	for round := range 10 {
		gs, err := e.svc.RequestGrant(ctx, m, machines.GrantInput{Purpose: machines.GrantPurposeImport, Profile: "imported"})
		if err != nil {
			t.Fatal(err)
		}
		e.secrets = append(e.secrets, gs.UserCode)
		var wg sync.WaitGroup
		var approved, denied atomic.Int32
		for _, approve := range []bool{true, false, true, false} {
			wg.Go(func() {
				if _, err := e.svc.DecideGrant(ctx, e.actor, gs.UserCode, approve); err == nil {
					if approve {
						approved.Add(1)
					} else {
						denied.Add(1)
					}
				}
			})
		}
		wg.Wait()
		if a, d := approved.Load(), denied.Load(); a+d != 1 {
			t.Fatalf("round %d: %d approvals and %d denials succeeded, want exactly one decision", round, a, d)
		}
		g, err := e.svc.FindGrant(ctx, e.actor, gs.UserCode)
		if err == nil {
			t.Fatalf("round %d: grant still pending after a decision: %+v", round, g.Status)
		}
	}
}
