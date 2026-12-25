package machines_test

import (
	"context"
	"testing"
	"time"

	"github.com/zeyrie/quiver/internal/actor"
	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/auth/authtest"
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
	if ta.Kind != actor.Token || ta.OwnerID != e.actor.ID || len(ta.Scopes) != 1 || ta.Scopes[0] != "library:write" {
		t.Fatalf("token actor = %+v", ta)
	}
	_, err = e.svc.RequestGrant(ctx, ta, machines.GrantInput{Purpose: machines.GrantPurposeImport, Profile: "x"})
	wantKind(t, err, apperr.KindForbidden)
	authtest.AssertNoLeak(t, "the log", e.f.Logs.String(), e.secrets...)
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
