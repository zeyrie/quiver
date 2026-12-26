package machines_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/zeyrie/gokit/ids"

	"github.com/zeyrie/quiver/internal/actor"
	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/auth/authtest"
	"github.com/zeyrie/quiver/internal/domain/library"
	"github.com/zeyrie/quiver/internal/domain/machines"
	"github.com/zeyrie/quiver/internal/events"
)

type env struct {
	t     *testing.T
	f     *authtest.Fixture
	lib   *library.Service
	svc   *machines.Service
	user  authtest.SetUp
	actor actor.Actor
	// secrets collects every plain device code, user code and token the helpers produced, for leak checks.
	secrets []string
	mu      sync.Mutex // guards secrets in concurrent tests
}

func newEnv(t *testing.T) *env {
	t.Helper()
	f := authtest.New(t)
	lib := library.New(f.Store, events.NewRecorder(f.Clock), ids.V7{}, f.Clock)
	svc, err := machines.New(machines.Options{
		Store: f.Store, Events: events.NewRecorder(f.Clock), IDs: ids.V7{}, Clock: f.Clock, Random: rand.Reader,
	})
	if err != nil {
		t.Fatalf("machines.New: %v", err)
	}
	u := f.CreateAndSetUp("alice", "alice@example.com", true)
	a := actor.Actor{Kind: actor.User, ID: u.User.ID, OwnerID: u.User.ID}
	e := &env{t: t, f: f, lib: lib, svc: svc, user: u, actor: a}
	e.createProfile("personal")
	return e
}

func (e *env) createProfile(slug string) {
	e.t.Helper()
	if _, err := e.lib.CreateProfile(context.Background(), e.actor, library.CreateProfileInput{
		Slug: slug, Name: strings.ToUpper(slug[:1]) + slug[1:],
	}); err != nil {
		e.t.Fatalf("create profile %q: %v", slug, err)
	}
}

func fakePublicKey(t *testing.T) string {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(key)
}

// enroll starts an enrollment as the CLI would and keeps its codes for leak checks.
func (e *env) enroll() machines.Started {
	e.t.Helper()
	started, err := e.svc.RequestEnrollment(context.Background(), machines.EnrollInput{
		PublicKey: fakePublicKey(e.t), Platform: "darwin/arm64", Hostname: "test-mac",
	}, machines.Client{})
	if err != nil {
		e.t.Fatalf("RequestEnrollment: %v", err)
	}
	e.secrets = append(e.secrets, started.DeviceCode, started.UserCode, strings.ReplaceAll(started.UserCode, "-", ""))
	return started
}

// approveAndPoll claims, approves on the given profile, waits out the poll interval and picks up the machine.
func (e *env) approveAndPoll(started machines.Started, profile string) machines.Enrolled {
	e.t.Helper()
	ctx := context.Background()
	if _, err := e.svc.Claim(ctx, e.actor, started.UserCode); err != nil {
		e.t.Fatalf("Claim: %v", err)
	}
	// Find the request by listing pending ones (it's the only pending request).
	pending, err := e.svc.ListPending(ctx, e.actor)
	if err != nil || len(pending) != 1 {
		e.t.Fatalf("ListPending = %d requests, %v; want 1", len(pending), err)
	}
	if _, err := e.svc.Approve(ctx, e.actor, pending[0].ID, machines.ApproveInput{Profile: profile}); err != nil {
		e.t.Fatalf("Approve: %v", err)
	}
	e.f.Clock.Advance(6 * time.Second)
	enrolled, err := e.svc.Poll(ctx, started.DeviceCode)
	if err != nil {
		e.t.Fatalf("Poll: %v", err)
	}
	e.secrets = append(e.secrets, enrolled.Token, strings.TrimPrefix(enrolled.Token, machines.TokenPrefix))
	return enrolled
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("want error with code %q, got nil", code)
	}
	e, ok := apperr.As(err)
	if !ok {
		t.Fatalf("err = %v, want an apperr with code %q", err, code)
	}
	if e.Code != code {
		t.Fatalf("err code = %q (%v), want %q", e.Code, err, code)
	}
}

func wantKind(t *testing.T, err error, kind apperr.Kind) {
	t.Helper()
	if err == nil {
		t.Fatalf("want error of kind %v, got nil", kind)
	}
	if !apperr.IsKind(err, kind) {
		t.Fatalf("err = %v, want kind %v", err, kind)
	}
}

func (e *env) countEvents(ctx context.Context, where string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.f.Store.Pool.QueryRow(ctx, "SELECT count(*) FROM events WHERE "+where, args...).Scan(&n); err != nil {
		e.t.Fatalf("count events: %v", err)
	}
	return n
}

func TestDeviceFlowHappyPath(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	started := e.enroll()
	if started.ID == (uuid.UUID{}) || started.ExpiresIn != machines.EnrollmentLifetime || started.Interval != machines.PollInterval {
		t.Fatalf("started = %+v", started)
	}
	if len(started.DeviceCode) != 52 {
		t.Errorf("device code %q isn't 52 characters", started.DeviceCode)
	}
	if !regexp.MustCompile(`^[BCDFGHJKLMNPQRSTVWXZ]{4}-[BCDFGHJKLMNPQRSTVWXZ]{4}$`).MatchString(started.UserCode) {
		t.Errorf("user code %q doesn't look like XXXX-XXXX", started.UserCode)
	}

	// Nobody approved yet: the first poll (no LastPolledAt yet) is authorization_pending.
	_, err := e.svc.Poll(ctx, started.DeviceCode)
	if !errors.Is(err, machines.ErrPending) || !apperr.IsCode(err, machines.CodeAuthorizationPending) {
		t.Fatalf("first poll = %v, want ErrPending / authorization_pending", err)
	}

	// Claim with a sloppy spelling of the user code.
	sloppy := strings.ToLower(strings.ReplaceAll(started.UserCode, "-", " "))
	req, err := e.svc.Claim(ctx, e.actor, sloppy)
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if req.ID != started.ID || req.Status != "pending" || req.Hostname != "test-mac" || req.Platform != "darwin-arm64" {
		t.Errorf("claimed request = %+v", req)
	}
	if !regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{4}(-[0-9A-HJKMNP-TV-Z]{4}){3}$`).MatchString(req.Fingerprint) {
		t.Errorf("fingerprint = %q", req.Fingerprint)
	}

	approved, err := e.svc.Approve(ctx, e.actor, req.ID, machines.ApproveInput{Profile: "personal"})
	if err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if approved.Status != "approved" || approved.DecidedAt == nil {
		t.Errorf("approved request = %+v", approved)
	}

	e.f.Clock.Advance(6 * time.Second)
	enrolled, err := e.svc.Poll(ctx, started.DeviceCode)
	if err != nil {
		t.Fatalf("Poll after approval: %v", err)
	}
	e.secrets = append(e.secrets, enrolled.Token, strings.TrimPrefix(enrolled.Token, machines.TokenPrefix))
	if enrolled.MachineID == (uuid.UUID{}) {
		t.Error("enrolled machine ID is zero")
	}
	if !strings.HasPrefix(enrolled.Token, machines.TokenPrefix) || !machines.LooksLikeMachineToken(enrolled.Token) {
		t.Fatalf("token %q doesn't look like a machine token", enrolled.Token)
	}

	// The device code is used up: the next poll is invalid_grant, just like an unknown code.
	e.f.Clock.Advance(6 * time.Second)
	_, err = e.svc.Poll(ctx, started.DeviceCode)
	if !errors.Is(err, machines.ErrInvalidGrant) || !apperr.IsCode(err, machines.CodeInvalidGrant) {
		t.Errorf("second poll = %v, want ErrInvalidGrant / invalid_grant", err)
	}

	// The token authenticates as a machine actor of the same owner.
	mActor, err := e.svc.AuthenticateMachine(ctx, enrolled.Token)
	if err != nil {
		t.Fatalf("AuthenticateMachine: %v", err)
	}
	if mActor.Kind != actor.Machine || mActor.ID != enrolled.MachineID || mActor.OwnerID != e.user.User.ID {
		t.Errorf("machine actor = %+v, want machine %s of owner %s", mActor, enrolled.MachineID, e.user.User.ID)
	}

	// The list shows one active machine on "personal" with a fingerprint.
	list, err := e.svc.List(ctx, e.actor)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("List = %d machines, want 1", len(list))
	}
	m := list[0]
	if m.ID != enrolled.MachineID || m.Status != "active" || m.Profile != "personal" || m.OwnerID != e.user.User.ID {
		t.Errorf("machine = %+v", m)
	}
	if m.Label != "test-mac" || m.Hostname != "test-mac" || m.Platform != "darwin-arm64" {
		t.Errorf("machine identity = %+v", m)
	}
	if !regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{4}(-[0-9A-HJKMNP-TV-Z]{4}){3}$`).MatchString(m.Fingerprint) {
		t.Errorf("machine fingerprint = %q", m.Fingerprint)
	}
	if m.Fingerprint != req.Fingerprint {
		t.Errorf("machine fingerprint %q != request fingerprint %q", m.Fingerprint, req.Fingerprint)
	}
}

func TestPollSlowDown(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	started := e.enroll()

	// First poll records LastPolledAt.
	if _, err := e.svc.Poll(ctx, started.DeviceCode); !errors.Is(err, machines.ErrPending) {
		t.Fatalf("first poll = %v, want ErrPending", err)
	}
	e.f.Clock.Advance(time.Second)
	_, err := e.svc.Poll(ctx, started.DeviceCode)
	var sd *machines.SlowDownError
	if !errors.As(err, &sd) {
		t.Fatalf("poll 1s later = %v, want *SlowDownError", err)
	}
	if sd.Interval != 10*time.Second {
		t.Errorf("slow down interval = %v, want 10s", sd.Interval)
	}
	// Waiting out the new interval answers authorization_pending again.
	e.f.Clock.Advance(11 * time.Second)
	if _, err := e.svc.Poll(ctx, started.DeviceCode); !errors.Is(err, machines.ErrPending) {
		t.Errorf("poll 11s later = %v, want ErrPending", err)
	}
}

func TestPollExpiry(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	started := e.enroll()

	e.f.Clock.Advance(machines.EnrollmentLifetime + time.Second)
	_, err := e.svc.Poll(ctx, started.DeviceCode)
	if !errors.Is(err, machines.ErrExpired) || !apperr.IsCode(err, machines.CodeExpiredToken) {
		t.Fatalf("poll after expiry = %v, want ErrExpired / expired_token", err)
	}
	if n := e.countEvents(ctx, "kind = $1", machines.EventEnrollmentExpired); n != 1 {
		t.Errorf("enrollment.expired events = %d, want 1", n)
	}
	// The expired code can't be claimed any more.
	_, err = e.svc.Claim(ctx, e.actor, started.UserCode)
	wantKind(t, err, apperr.KindNotFound)
}

func TestApprovedProfileDeletedBeforePickup(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.createProfile("temp")
	started := e.enroll()

	if _, err := e.svc.Claim(ctx, e.actor, started.UserCode); err != nil {
		t.Fatalf("Claim: %v", err)
	}
	pending, err := e.svc.ListPending(ctx, e.actor)
	if err != nil || len(pending) != 1 {
		t.Fatalf("ListPending = %d, %v", len(pending), err)
	}
	if _, err := e.svc.Approve(ctx, e.actor, pending[0].ID, machines.ApproveInput{Profile: "temp"}); err != nil {
		t.Fatalf("Approve: %v", err)
	}

	// No machine is on "temp" yet, so the profile can be deleted.
	if err := e.lib.DeleteProfile(ctx, e.actor, "temp"); err != nil {
		t.Fatalf("DeleteProfile(temp): %v", err)
	}

	e.f.Clock.Advance(6 * time.Second)
	_, err = e.svc.Poll(ctx, started.DeviceCode)
	if !errors.Is(err, machines.ErrDenied) || !apperr.IsCode(err, machines.CodeAccessDenied) {
		t.Fatalf("poll after profile deletion = %v, want ErrDenied / access_denied", err)
	}
	list, err := e.svc.List(ctx, e.actor)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 0 {
		t.Errorf("a machine was created: %+v", list)
	}
	if n := e.countEvents(ctx, "kind = $1 AND data->>'reason' = 'profile_deleted'", machines.EventEnrollmentDenied); n != 1 {
		t.Errorf("profile_deleted denied events = %d, want 1", n)
	}
}

func TestProfileInUse(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	enrolled := e.approveAndPoll(e.enroll(), "personal")

	err := e.lib.DeleteProfile(ctx, e.actor, "personal")
	if !apperr.IsCode(err, "profile_in_use") || !apperr.IsCode(err, machines.CodeProfileInUse) {
		t.Fatalf("DeleteProfile in use = %v, want profile_in_use", err)
	}

	revoked, err := e.svc.Revoke(ctx, e.actor, enrolled.MachineID, "retired")
	if err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if revoked.Status != "revoked" || revoked.RevokeReason != machines.ReasonUser || revoked.RevokedAt == nil {
		t.Errorf("revoked = %+v", revoked)
	}

	if err := e.lib.DeleteProfile(ctx, e.actor, "personal"); err != nil {
		t.Fatalf("DeleteProfile after revoke: %v", err)
	}
	m, err := e.svc.Get(ctx, e.actor, enrolled.MachineID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if m.Profile != "" || m.ProfileID != nil || m.Status != "revoked" {
		t.Errorf("machine after profile deletion = %+v, want Profile \"\" and status revoked", m)
	}
}

func TestIsolationBetweenUsers(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	started := e.enroll()
	if _, err := e.svc.Claim(ctx, e.actor, started.UserCode); err != nil {
		t.Fatalf("Claim: %v", err)
	}
	pending, err := e.svc.ListPending(ctx, e.actor)
	if err != nil || len(pending) != 1 {
		t.Fatalf("ListPending = %d, %v", len(pending), err)
	}
	reqID := pending[0].ID

	// Bob is a regular member with his own profile "personal".
	bob := e.f.CreateAndSetUp("bob", "bob@example.com", false)
	b := actor.Actor{Kind: actor.User, ID: bob.User.ID, OwnerID: bob.User.ID}
	if _, err := e.lib.CreateProfile(ctx, b, library.CreateProfileInput{Slug: "personal", Name: "Personal"}); err != nil {
		t.Fatalf("create Bob's profile: %v", err)
	}

	// Bob can't claim Alice's code (it looks like a wrong code), nor see, approve or deny her request.
	_, err = e.svc.Claim(ctx, b, started.UserCode)
	wantKind(t, err, apperr.KindNotFound)
	_, err = e.svc.GetRequest(ctx, b, reqID)
	wantKind(t, err, apperr.KindNotFound)
	_, err = e.svc.Approve(ctx, b, reqID, machines.ApproveInput{Profile: "personal"})
	wantKind(t, err, apperr.KindNotFound)
	_, err = e.svc.Deny(ctx, b, reqID)
	wantKind(t, err, apperr.KindNotFound)

	// Alice approves and picks up her machine.
	if _, err := e.svc.Approve(ctx, e.actor, reqID, machines.ApproveInput{Profile: "personal"}); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	e.f.Clock.Advance(6 * time.Second)
	enrolled, err := e.svc.Poll(ctx, started.DeviceCode)
	if err != nil {
		t.Fatalf("Poll: %v", err)
	}

	// Bob can't get, update or revoke Alice's machine, and his list is empty.
	_, err = e.svc.Get(ctx, b, enrolled.MachineID)
	wantKind(t, err, apperr.KindNotFound)
	label := "hijacked"
	_, err = e.svc.Update(ctx, b, enrolled.MachineID, machines.UpdateInput{Label: &label})
	wantKind(t, err, apperr.KindNotFound)
	_, err = e.svc.Revoke(ctx, b, enrolled.MachineID, "hijacked")
	wantKind(t, err, apperr.KindNotFound)
	list, err := e.svc.List(ctx, b)
	if err != nil {
		t.Fatalf("Bob's List: %v", err)
	}
	if len(list) != 0 {
		t.Errorf("Bob sees machines: %+v", list)
	}

	// Alice's machine is untouched.
	m, err := e.svc.Get(ctx, e.actor, enrolled.MachineID)
	if err != nil {
		t.Fatalf("Alice's Get: %v", err)
	}
	if m.Status != "active" || m.Label != "test-mac" || m.Profile != "personal" {
		t.Errorf("Alice's machine changed: %+v", m)
	}
}

// A machine revokes itself (quiver unenroll): its token stops working at once, the reason is unenrolled, the
// event names the machine as actor, and only a machine actor may do it. Another user's machine can't be
// touched, and an open import grant of the revoked machine stops working with it.
func TestRevokeSelf(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	enrolled := e.approveAndPoll(e.enroll(), "personal")
	mActor, err := e.svc.AuthenticateMachine(ctx, enrolled.Token)
	if err != nil {
		t.Fatalf("AuthenticateMachine: %v", err)
	}
	// A second machine of the same user, and one of Bob's; an open import grant on the first.
	other := e.approveAndPoll(e.enroll(), "personal")
	otherActor, err := e.svc.AuthenticateMachine(ctx, other.Token)
	if err != nil {
		t.Fatalf("AuthenticateMachine (other): %v", err)
	}
	bob := e.f.CreateAndSetUp("bob", "bob@example.com", false)
	b := actor.Actor{Kind: actor.User, ID: bob.User.ID, OwnerID: bob.User.ID}
	if _, err := e.lib.CreateProfile(ctx, b, library.CreateProfileInput{Slug: "personal", Name: "Personal"}); err != nil {
		t.Fatalf("create Bob's profile: %v", err)
	}
	bobStarted, err := e.svc.RequestEnrollment(ctx, machines.EnrollInput{PublicKey: fakePublicKey(t), Platform: "darwin/arm64", Hostname: "bobs-mac"}, machines.Client{})
	if err != nil {
		t.Fatalf("Bob's RequestEnrollment: %v", err)
	}
	e.secrets = append(e.secrets, bobStarted.DeviceCode, bobStarted.UserCode, strings.ReplaceAll(bobStarted.UserCode, "-", ""))
	if _, err := e.svc.Claim(ctx, b, bobStarted.UserCode); err != nil {
		t.Fatalf("Bob's Claim: %v", err)
	}
	bobPending, err := e.svc.ListPending(ctx, b)
	if err != nil || len(bobPending) != 1 {
		t.Fatalf("Bob's ListPending = %d, %v", len(bobPending), err)
	}
	if _, err := e.svc.Approve(ctx, b, bobPending[0].ID, machines.ApproveInput{Profile: "personal"}); err != nil {
		t.Fatalf("Bob's Approve: %v", err)
	}
	e.f.Clock.Advance(6 * time.Second)
	bobEnrolled, err := e.svc.Poll(ctx, bobStarted.DeviceCode)
	if err != nil {
		t.Fatalf("Bob's Poll: %v", err)
	}
	bobActor, err := e.svc.AuthenticateMachine(ctx, bobEnrolled.Token)
	if err != nil {
		t.Fatalf("AuthenticateMachine (bob): %v", err)
	}
	_, grantTok := e.issued(mActor, "imported")
	// The grant is open and works before the self-revoke.
	if _, err := e.svc.AuthenticateGrantToken(ctx, grantTok); err != nil {
		t.Fatalf("AuthenticateGrantToken before RevokeSelf: %v", err)
	}

	// Only a machine actor may call it: a user, a grant token and the zero actor are refused, nothing revoked.
	err = e.svc.RevokeSelf(ctx, e.actor)
	wantKind(t, err, apperr.KindForbidden)
	grantActor, err := e.svc.AuthenticateGrantToken(ctx, grantTok)
	if err != nil {
		t.Fatalf("AuthenticateGrantToken: %v", err)
	}
	err = e.svc.RevokeSelf(ctx, grantActor)
	wantKind(t, err, apperr.KindForbidden)
	err = e.svc.RevokeSelf(ctx, actor.Actor{})
	wantKind(t, err, apperr.KindUnauthorized)
	if m, err := e.svc.Get(ctx, e.actor, enrolled.MachineID); err != nil || m.Status != "active" {
		t.Fatalf("machine after refused RevokeSelf calls = %+v, %v; want active", m, err)
	}
	if n := e.countEvents(ctx, "kind = $1", machines.EventMachineRevoked); n != 0 {
		t.Fatalf("%d machine.revoked events after refused calls, want 0", n)
	}

	grantsBefore := e.grantStatus(ctx, grantTok)
	if grantsBefore != "issued" {
		t.Fatalf("grant status before RevokeSelf = %q, want issued", grantsBefore)
	}
	// The machine revokes itself.
	if err := e.svc.RevokeSelf(ctx, mActor); err != nil {
		t.Fatalf("RevokeSelf: %v", err)
	}
	m, err := e.svc.Get(ctx, e.actor, enrolled.MachineID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if m.Status != "revoked" || m.RevokeReason != machines.ReasonUnenrolled || m.RevokedAt == nil || m.RevokeNote != "" {
		t.Errorf("self-revoked machine = %+v, want revoked, reason unenrolled, revoked_at set, no note", m)
	}
	// The open import grant ends with the machine: its row is revoked, and the one machine.revoked event says
	// how many grants it took with it (no separate grant.revoked events).
	if st := e.grantStatus(ctx, grantTok); st != "revoked" {
		t.Errorf("grant status after RevokeSelf = %q, want revoked", st)
	}
	var grantsRevoked int
	if err := e.f.Store.Pool.QueryRow(ctx, `SELECT (data->>'grants_revoked')::int FROM events WHERE kind = $1 AND subject_id = $2`,
		machines.EventMachineRevoked, enrolled.MachineID).Scan(&grantsRevoked); err != nil {
		t.Fatalf("grants_revoked in the machine.revoked event: %v", err)
	}
	if grantsRevoked != 1 {
		t.Errorf("machine.revoked event grants_revoked = %d, want 1", grantsRevoked)
	}
	// One machine.revoked event, with the machine as its actor and reason unenrolled.
	if n := e.countEvents(ctx, "kind = $1 AND subject_id = $2", machines.EventMachineRevoked, enrolled.MachineID); n != 1 {
		t.Errorf("machine.revoked events for the machine = %d, want 1", n)
	}
	var actorType, reason string
	if err := e.f.Store.Pool.QueryRow(ctx, `SELECT actor_type, data->>'reason' FROM events WHERE kind = $1 AND subject_id = $2`,
		machines.EventMachineRevoked, enrolled.MachineID).Scan(&actorType, &reason); err != nil {
		t.Fatal(err)
	}
	if actorType != "machine" || reason != machines.ReasonUnenrolled {
		t.Errorf("machine.revoked event = actor %q, reason %q; want machine, unenrolled", actorType, reason)
	}
	// Its token is refused at once, its open import grant too.
	if _, err := e.svc.AuthenticateMachine(ctx, enrolled.Token); !apperr.IsCode(err, machines.CodeMachineRevoked) {
		t.Errorf("AuthenticateMachine after RevokeSelf = %v, want machine_revoked", err)
	}
	if _, err := e.svc.AuthenticateGrantToken(ctx, grantTok); err == nil {
		t.Errorf("the open import grant still authenticates after the machine revoked itself")
	}
	// Calling it again changes nothing: still one event.
	if err := e.svc.RevokeSelf(ctx, mActor); err != nil {
		t.Errorf("RevokeSelf again = %v, want nil", err)
	}
	if n := e.countEvents(ctx, "kind = $1 AND subject_id = $2", machines.EventMachineRevoked, enrolled.MachineID); n != 1 {
		t.Errorf("machine.revoked events after a second RevokeSelf = %d, want 1", n)
	}
	// Another user's machine can't be touched: Bob's machine revokes only itself, and the user's other machine
	// stays active until its own self-revoke, which touches neither Bob's nor the first machine.
	if m, err := e.svc.Get(ctx, e.actor, other.MachineID); err != nil || m.Status != "active" {
		t.Errorf("the user's other machine = %+v, %v; want active", m, err)
	}
	if err := e.svc.RevokeSelf(ctx, bobActor); err != nil {
		t.Errorf("Bob's machine RevokeSelf = %v", err)
	}
	if m, err := e.svc.Get(ctx, b, bobEnrolled.MachineID); err != nil || m.Status != "revoked" || m.RevokeReason != machines.ReasonUnenrolled {
		t.Errorf("Bob's machine after its own RevokeSelf = %+v, %v; want revoked/unenrolled", m, err)
	}
	if m, err := e.svc.Get(ctx, e.actor, other.MachineID); err != nil || m.Status != "active" {
		t.Errorf("Alice's other machine after Bob's RevokeSelf = %+v, %v; want active", m, err)
	}
	if err := e.svc.RevokeSelf(ctx, otherActor); err != nil {
		t.Errorf("the other machine's RevokeSelf = %v", err)
	}
	if m, err := e.svc.Get(ctx, e.actor, other.MachineID); err != nil || m.Status != "revoked" || m.RevokeReason != machines.ReasonUnenrolled {
		t.Errorf("Alice's other machine after its own RevokeSelf = %+v, %v; want revoked/unenrolled", m, err)
	}
	if m, err := e.svc.Get(ctx, e.actor, enrolled.MachineID); err != nil || m.Status != "revoked" || m.RevokeReason != machines.ReasonUnenrolled {
		t.Errorf("the first machine after the other's RevokeSelf = %+v, %v; want revoked/unenrolled", m, err)
	}
	if n := e.countEvents(ctx, "kind = $1", machines.EventMachineRevoked); n != 3 {
		t.Errorf("machine.revoked events = %d, want 3", n)
	}
}

func TestInactivityRevokes(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	enrolled := e.approveAndPoll(e.enroll(), "personal")
	day := 24 * time.Hour

	// 89 days unused: still within InactiveAfter.
	e.f.Clock.Advance(89 * day)
	res, err := e.svc.Maintain(ctx)
	if err != nil {
		t.Fatalf("Maintain at day 89: %v", err)
	}
	if res.Revoked != 0 {
		t.Fatalf("Maintain at day 89 revoked %d, want 0", res.Revoked)
	}
	if m, err := e.svc.Get(ctx, e.actor, enrolled.MachineID); err != nil || m.Status != "active" {
		t.Fatalf("machine at day 89 = %+v, %v; want active", m, err)
	}

	// Using the token touches last_seen_at (more than touchEvery has passed).
	if _, err := e.svc.AuthenticateMachine(ctx, enrolled.Token); err != nil {
		t.Fatalf("AuthenticateMachine at day 89: %v", err)
	}

	// Another 89 days: 89 days since it was seen, so still active.
	e.f.Clock.Advance(89 * day)
	res, err = e.svc.Maintain(ctx)
	if err != nil {
		t.Fatalf("Maintain after touch: %v", err)
	}
	if res.Revoked != 0 {
		t.Fatalf("Maintain after touch revoked %d, want 0", res.Revoked)
	}
	if m, err := e.svc.Get(ctx, e.actor, enrolled.MachineID); err != nil || m.Status != "active" {
		t.Fatalf("machine before day 90 = %+v, %v; want active", m, err)
	}

	// Two more days: 91 days since it was last seen, so it gets revoked as inactive.
	e.f.Clock.Advance(2 * day)
	res, err = e.svc.Maintain(ctx)
	if err != nil {
		t.Fatalf("Maintain at day 91: %v", err)
	}
	if res.Revoked != 1 {
		t.Fatalf("Maintain at day 91 revoked %d, want 1", res.Revoked)
	}
	m, err := e.svc.Get(ctx, e.actor, enrolled.MachineID)
	if err != nil {
		t.Fatalf("Get after revocation: %v", err)
	}
	if m.Status != "revoked" || m.RevokeReason != "inactive" {
		t.Errorf("machine after inactivity = %+v, want revoked/inactive", m)
	}
	_, err = e.svc.AuthenticateMachine(ctx, enrolled.Token)
	wantKind(t, err, apperr.KindUnauthorized)
	wantCode(t, err, machines.CodeMachineRevoked)
	if n := e.countEvents(ctx, "kind = $1 AND actor_type = 'system' AND data->>'reason' = 'inactive'", machines.EventMachineRevoked); n != 1 {
		t.Errorf("inactive machine.revoked events = %d, want 1", n)
	}

	// Running it again changes nothing.
	res, err = e.svc.Maintain(ctx)
	if err != nil {
		t.Fatalf("second Maintain: %v", err)
	}
	if res.Revoked != 0 {
		t.Errorf("second Maintain revoked %d, want 0", res.Revoked)
	}
}

func TestMaintainExpiresAndDeletesRequests(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.enroll() // unclaimed; nobody polls it

	e.f.Clock.Advance(machines.EnrollmentLifetime + time.Minute)
	res, err := e.svc.Maintain(ctx)
	if err != nil {
		t.Fatalf("Maintain: %v", err)
	}
	if res.Expired != 1 {
		t.Errorf("Maintain expired %d requests, want 1", res.Expired)
	}
	if n := e.countEvents(ctx, "kind = $1", machines.EventEnrollmentExpired); n != 1 {
		t.Errorf("enrollment.expired events = %d, want 1", n)
	}

	e.f.Clock.Advance(31 * 24 * time.Hour)
	res, err = e.svc.Maintain(ctx)
	if err != nil {
		t.Fatalf("Maintain after 31 days: %v", err)
	}
	if res.Deleted < 1 {
		t.Errorf("Maintain deleted %d requests, want at least 1", res.Deleted)
	}
	var rows int
	if err := e.f.Store.Pool.QueryRow(ctx, "SELECT count(*) FROM enrollment_requests").Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Errorf("%d enrollment requests left after cleanup", rows)
	}
}

func TestReport(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	enrolled := e.approveAndPoll(e.enroll(), "personal")
	mActor, err := e.svc.AuthenticateMachine(ctx, enrolled.Token)
	if err != nil {
		t.Fatalf("AuthenticateMachine: %v", err)
	}

	doctor := machines.DoctorSummary{
		Drift:       []machines.ReportItem{{Target: "opencode", Kind: "skill", Path: "skills/demo/SKILL.md", KeyPath: "a.b", Message: "outdated"}},
		Conflicts:   []machines.ReportItem{{Target: "claude-code", Kind: "instruction", Path: "CLAUDE.md", Message: "local edit"}},
		Skipped:     []machines.ReportItem{{Target: "codex", Kind: "skill", Path: "x", Message: "skipped"}},
		Errors:      []machines.ReportItem{{Target: "agents", Kind: "skill", Path: "y", Message: "error"}},
		LocalSkills: []string{"local-one", "local-two"},
	}
	err = e.svc.Report(ctx, mActor, machines.ReportInput{
		AppliedRevision: 7, CLIVersion: "1.2.3", Doctor: doctor,
	})
	if err != nil {
		t.Fatalf("Report: %v", err)
	}
	me, err := e.svc.Me(ctx, mActor)
	if err != nil {
		t.Fatalf("Me: %v", err)
	}
	if me.LastDoctor.PlainTextSecrets != nil {
		t.Errorf("PlainTextSecrets = %d, want nil when a report didn't check", *me.LastDoctor.PlainTextSecrets)
	}
	if me.LastAppliedRevision == nil || *me.LastAppliedRevision != 7 {
		t.Errorf("LastAppliedRevision = %v, want 7", me.LastAppliedRevision)
	}
	if me.CLIVersion != "1.2.3" || me.LastReportAt == nil {
		t.Errorf("report metadata = cli %q, at %v", me.CLIVersion, me.LastReportAt)
	}
	if me.LastDoctor == nil {
		t.Fatal("LastDoctor is nil")
	}
	if len(me.LastDoctor.Drift) != 1 || me.LastDoctor.Drift[0] != doctor.Drift[0] {
		t.Errorf("LastDoctor.Drift = %+v, want %+v", me.LastDoctor.Drift, doctor.Drift)
	}
	if len(me.LastDoctor.Conflicts) != 1 || len(me.LastDoctor.Skipped) != 1 || len(me.LastDoctor.Errors) != 1 {
		t.Errorf("LastDoctor = %+v", me.LastDoctor)
	}
	if strings.Join(me.LastDoctor.LocalSkills, ",") != "local-one,local-two" {
		t.Errorf("LocalSkills = %v", me.LastDoctor.LocalSkills)
	}

	// A plain-text secret count round-trips; absent leaves it nil.
	n := 3
	doctor.PlainTextSecrets = &n
	err = e.svc.Report(ctx, mActor, machines.ReportInput{AppliedRevision: 7, CLIVersion: "1.2.3", Doctor: doctor})
	if err != nil {
		t.Fatalf("Report with plain_text_secrets: %v", err)
	}
	me, err = e.svc.Me(ctx, mActor)
	if err != nil {
		t.Fatalf("Me: %v", err)
	}
	if me.LastDoctor.PlainTextSecrets == nil || *me.LastDoctor.PlainTextSecrets != 3 {
		t.Errorf("PlainTextSecrets = %v, want 3", me.LastDoctor.PlainTextSecrets)
	}
	var payload string
	if err := e.f.Store.Pool.QueryRow(ctx, `SELECT data::text FROM events WHERE kind = $1 ORDER BY id DESC LIMIT 1`, machines.EventMachineReported).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(payload, `"plain_text_secrets": 3`) {
		t.Errorf("report event payload = %s, want the plain_text_secrets count", payload)
	}

	// Out of range values are invalid.
	for _, bad := range []int{-1, machines.MaxPlainTextSecrets + 1} {
		d := machines.DoctorSummary{PlainTextSecrets: &bad}
		err = e.svc.Report(ctx, mActor, machines.ReportInput{AppliedRevision: 8, Doctor: d})
		wantKind(t, err, apperr.KindInvalid)
	}

	// Too many drift items is invalid.
	tooMany := make([]machines.ReportItem, machines.MaxReportItems+1)
	for i := range tooMany {
		tooMany[i] = machines.ReportItem{Target: "opencode", Kind: "skill", Path: "s"}
	}
	err = e.svc.Report(ctx, mActor, machines.ReportInput{AppliedRevision: 8, Doctor: machines.DoctorSummary{Drift: tooMany}})
	wantKind(t, err, apperr.KindInvalid)

	// A user actor can't report.
	err = e.svc.Report(ctx, e.actor, machines.ReportInput{AppliedRevision: 8})
	wantKind(t, err, apperr.KindForbidden)

	// The rejected calls didn't change the stored report.
	me, err = e.svc.Me(ctx, mActor)
	if err != nil {
		t.Fatalf("Me: %v", err)
	}
	if *me.LastAppliedRevision != 7 {
		t.Errorf("AppliedRevision after rejected reports = %d, want 7", *me.LastAppliedRevision)
	}
}

func TestSecretsDontLeak(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.createProfile("other")

	// A full lifecycle: request, poll, claim, approve, pickup, report, revoke.
	started := e.enroll()
	if _, err := e.svc.Poll(ctx, started.DeviceCode); !errors.Is(err, machines.ErrPending) {
		t.Fatalf("poll = %v", err)
	}
	enrolled := e.approveAndPoll(started, "personal")
	mActor, err := e.svc.AuthenticateMachine(ctx, enrolled.Token)
	if err != nil {
		t.Fatalf("AuthenticateMachine: %v", err)
	}
	if err := e.svc.Report(ctx, mActor, machines.ReportInput{AppliedRevision: 1, CLIVersion: "1.0.0"}); err != nil {
		t.Fatalf("Report: %v", err)
	}
	if _, err := e.svc.Revoke(ctx, e.actor, enrolled.MachineID, "done"); err != nil {
		t.Fatalf("Revoke: %v", err)
	}

	// A denied request and an expired one too.
	denied := e.enroll()
	if _, err := e.svc.Claim(ctx, e.actor, denied.UserCode); err != nil {
		t.Fatalf("Claim denied: %v", err)
	}
	pending, err := e.svc.ListPending(ctx, e.actor)
	if err != nil || len(pending) != 1 {
		t.Fatalf("ListPending = %d, %v", len(pending), err)
	}
	if _, err := e.svc.Deny(ctx, e.actor, pending[0].ID); err != nil {
		t.Fatalf("Deny: %v", err)
	}
	if _, err := e.svc.Poll(ctx, denied.DeviceCode); !errors.Is(err, machines.ErrDenied) {
		t.Errorf("denied poll = %v, want ErrDenied", err)
	}
	expired := e.enroll()
	e.f.Clock.Advance(machines.EnrollmentLifetime + time.Second)
	if _, err := e.svc.Poll(ctx, expired.DeviceCode); !errors.Is(err, machines.ErrExpired) {
		t.Errorf("expired poll = %v, want ErrExpired", err)
	}

	if len(e.secrets) == 0 {
		t.Fatal("no secrets collected")
	}

	// No event's data carries any of them, and neither do the logs.
	rows, err := e.f.Store.Pool.Query(ctx, "SELECT coalesce(data::text, '') FROM events")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var all strings.Builder
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			t.Fatal(err)
		}
		all.WriteString(data)
		all.WriteByte('\n')
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if all.Len() == 0 {
		t.Fatal("no events written")
	}
	authtest.AssertNoLeak(t, "events.data", all.String(), e.secrets...)
	authtest.AssertNoLeak(t, "logs", e.f.Logs.String(), e.secrets...)

	// Nor do the stored rows of enrollment_requests or machines.
	var requestRows, machineRows string
	if err := e.f.Store.Pool.QueryRow(ctx, "SELECT coalesce(string_agg(t::text, E'\\n'), '') FROM enrollment_requests t").Scan(&requestRows); err != nil {
		t.Fatal(err)
	}
	if err := e.f.Store.Pool.QueryRow(ctx, "SELECT coalesce(string_agg(t::text, E'\\n'), '') FROM machines t").Scan(&machineRows); err != nil {
		t.Fatal(err)
	}
	if requestRows == "" || machineRows == "" {
		t.Fatalf("expected rows to check; requests %d chars, machines %d chars", len(requestRows), len(machineRows))
	}
	authtest.AssertNoLeak(t, "enrollment_requests rows", requestRows, e.secrets...)
	authtest.AssertNoLeak(t, "machines rows", machineRows, e.secrets...)
}

// newEnvWithConns is newEnv with room for more concurrent transactions.
func newEnvWithConns(t *testing.T, conns int) *env {
	t.Helper()
	f := authtest.NewWithConns(t, conns)
	lib := library.New(f.Store, events.NewRecorder(f.Clock), ids.V7{}, f.Clock)
	svc, err := machines.New(machines.Options{
		Store: f.Store, Events: events.NewRecorder(f.Clock), IDs: ids.V7{}, Clock: f.Clock, Random: rand.Reader,
	})
	if err != nil {
		t.Fatalf("machines.New: %v", err)
	}
	u := f.CreateAndSetUp("alice", "alice@example.com", true)
	a := actor.Actor{Kind: actor.User, ID: u.User.ID, OwnerID: u.User.ID}
	e := &env{t: t, f: f, lib: lib, svc: svc, user: u, actor: a}
	e.createProfile("personal")
	return e
}

func TestConcurrentPollsHandOutOneToken(t *testing.T) {
	e := newEnvWithConns(t, 20)
	ctx := context.Background()
	started := e.enroll()
	if _, err := e.svc.Claim(ctx, e.actor, started.UserCode); err != nil {
		t.Fatalf("Claim: %v", err)
	}
	pending, err := e.svc.ListPending(ctx, e.actor)
	if err != nil || len(pending) != 1 {
		t.Fatalf("ListPending = %d, %v; want 1", len(pending), err)
	}
	if _, err := e.svc.Approve(ctx, e.actor, pending[0].ID, machines.ApproveInput{Profile: "personal"}); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	e.f.Clock.Advance(6 * time.Second)

	const goroutines = 16
	type result struct {
		enrolled machines.Enrolled
		err      error
	}
	results := make([]result, goroutines)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range goroutines {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			enrolled, err := e.svc.Poll(ctx, started.DeviceCode)
			results[i] = result{enrolled: enrolled, err: err}
		}(i)
	}
	close(start)
	wg.Wait()

	successes := 0
	dist := map[string]int{}
	for i, res := range results {
		if res.err == nil {
			successes++
			dist["ok"]++
			if !strings.HasPrefix(res.enrolled.Token, machines.TokenPrefix) {
				t.Errorf("goroutine %d: token %q doesn't start with %q", i, res.enrolled.Token, machines.TokenPrefix)
			}
			e.secrets = append(e.secrets, res.enrolled.Token, strings.TrimPrefix(res.enrolled.Token, machines.TokenPrefix))
			continue
		}
		var sd *machines.SlowDownError
		if errors.As(res.err, &sd) {
			dist["slow_down"]++
			continue
		}
		if appErr, ok := apperr.As(res.err); ok {
			switch appErr.Code {
			case machines.CodeInvalidGrant, machines.CodeAuthorizationPending, machines.CodeSlowDown, "conflict_retry":
				dist[appErr.Code]++
				continue
			}
		}
		dist["unexpected"]++
		t.Errorf("goroutine %d: unexpected Poll error: %v", i, res.err)
	}
	t.Logf("poll outcomes: successes=%d distribution=%v", successes, dist)

	if successes != 1 {
		t.Errorf("successful polls = %d, want 1", successes)
	}
	var count int
	if err := e.f.Store.Pool.QueryRow(ctx, "SELECT count(*) FROM machines").Scan(&count); err != nil {
		t.Fatalf("count machines: %v", err)
	}
	if count != 1 {
		t.Errorf("machines rows = %d, want 1", count)
	}
	if n := e.countEvents(ctx, "kind = $1", machines.EventMachineEnrolled); n != 1 {
		t.Errorf("machine.enrolled events = %d, want 1", n)
	}
}

func TestConcurrentClaimsOneWinner(t *testing.T) {
	e := newEnvWithConns(t, 16)
	ctx := context.Background()

	const users = 8
	actors := make([]actor.Actor, users)
	for i := range users {
		u := e.f.CreateAndSetUp(fmt.Sprintf("user%d", i), fmt.Sprintf("user%d@example.com", i), false)
		actors[i] = actor.Actor{Kind: actor.User, ID: u.User.ID, OwnerID: u.User.ID}
	}
	started := e.enroll()

	results := make([]error, users)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range users {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, results[i] = e.svc.Claim(ctx, actors[i], started.UserCode)
		}(i)
	}
	close(start)
	wg.Wait()

	winner := -1
	successes := 0
	dist := map[string]int{}
	for i, err := range results {
		if err == nil {
			successes++
			winner = i
			dist["ok"]++
			continue
		}
		if apperr.IsKind(err, apperr.KindNotFound) {
			dist["not_found"]++
			continue
		}
		if apperr.IsCode(err, "conflict_retry") {
			dist["conflict_retry"]++
			continue
		}
		dist["unexpected"]++
		t.Errorf("claimer %d: unexpected Claim error: %v", i, err)
	}
	t.Logf("claim outcomes: winners=%d distribution=%v", successes, dist)

	if successes != 1 {
		t.Fatalf("successful claims = %d, want 1", successes)
	}
	var claimedBy uuid.UUID
	if err := e.f.Store.Pool.QueryRow(ctx, "SELECT claimed_by FROM enrollment_requests WHERE id = $1", started.ID).Scan(&claimedBy); err != nil {
		t.Fatalf("read claimed_by: %v", err)
	}
	if claimedBy != actors[winner].ID {
		t.Errorf("claimed_by = %s, want winner %s", claimedBy, actors[winner].ID)
	}
	if n := e.countEvents(ctx, "kind = $1", machines.EventEnrollmentClaimed); n != 1 {
		t.Errorf("enrollment.claimed events = %d, want 1", n)
	}
}

func TestConcurrentMaintainRevokesOnce(t *testing.T) {
	e := newEnvWithConns(t, 8)
	ctx := context.Background()
	enrolled := make([]machines.Enrolled, 3)
	for i := range enrolled {
		enrolled[i] = e.approveAndPoll(e.enroll(), "personal")
	}
	e.f.Clock.Advance(91 * 24 * time.Hour)

	const goroutines = 4
	results := make([]machines.MaintenanceResult, goroutines)
	errs := make([]error, goroutines)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range goroutines {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i], errs[i] = e.svc.Maintain(ctx)
		}(i)
	}
	close(start)
	wg.Wait()

	totalRevoked := 0
	dist := map[string]int{}
	for i, err := range errs {
		if err != nil {
			if apperr.IsCode(err, "conflict_retry") {
				dist["conflict_retry"]++
				continue
			}
			dist["unexpected"]++
			t.Errorf("Maintain %d: unexpected error: %v", i, err)
			continue
		}
		key := fmt.Sprintf("ok revoked=%d", results[i].Revoked)
		dist[key]++
		totalRevoked += results[i].Revoked
	}
	t.Logf("maintain outcomes: total_revoked=%d distribution=%v", totalRevoked, dist)

	if totalRevoked != 3 {
		t.Errorf("total revoked = %d, want 3", totalRevoked)
	}
	list, err := e.svc.List(ctx, e.actor)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 3 {
		t.Fatalf("List = %d machines, want 3", len(list))
	}
	for _, m := range list {
		if m.Status != "revoked" || m.RevokeReason != machines.ReasonInactive {
			t.Errorf("machine %s = status %q reason %q, want revoked/inactive", m.ID, m.Status, m.RevokeReason)
		}
	}
	if n := e.countEvents(ctx, "kind = $1 AND actor_type = 'system'", machines.EventMachineRevoked); n != 3 {
		t.Errorf("system machine.revoked events = %d, want 3", n)
	}
}

func TestPollRacesProfileDelete(t *testing.T) {
	e := newEnvWithConns(t, 8)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	outcomes := map[string]int{}

	for i := range 20 {
		slug := fmt.Sprintf("temp-%d", i)
		e.createProfile(slug)
		started := e.enroll()
		if _, err := e.svc.Claim(ctx, e.actor, started.UserCode); err != nil {
			t.Fatalf("iteration %d: Claim: %v", i, err)
		}
		pending, err := e.svc.ListPending(ctx, e.actor)
		if err != nil || len(pending) != 1 {
			t.Fatalf("iteration %d: ListPending = %d, %v; want 1", i, len(pending), err)
		}
		if _, err := e.svc.Approve(ctx, e.actor, pending[0].ID, machines.ApproveInput{Profile: slug}); err != nil {
			t.Fatalf("iteration %d: Approve: %v", i, err)
		}
		e.f.Clock.Advance(6 * time.Second)

		var pollRes machines.Enrolled
		var pollErr, deleteErr error
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			pollRes, pollErr = e.svc.Poll(ctx, started.DeviceCode)
		}()
		go func() {
			defer wg.Done()
			<-start
			// Stagger the delete so both orders happen: delete first, poll first, and in between.
			time.Sleep(time.Duration(i%5) * 500 * time.Microsecond)
			deleteErr = e.lib.DeleteProfile(ctx, e.actor, slug)
		}()
		close(start)
		wg.Wait()

		// If the first poll was still pending or asked for a retry, poll again after the interval.
		if pollErr != nil && (apperr.IsCode(pollErr, machines.CodeAuthorizationPending) || apperr.IsCode(pollErr, "conflict_retry")) {
			e.f.Clock.Advance(6 * time.Second)
			pollRes, pollErr = e.svc.Poll(ctx, started.DeviceCode)
		}

		pollSuccess := pollErr == nil
		pollDenied := apperr.IsCode(pollErr, machines.CodeAccessDenied)
		pollPending := apperr.IsCode(pollErr, machines.CodeAuthorizationPending)
		// Poll and DeleteProfile lock the profile first, so they never deadlock: conflict_retry is a failure here.
		pollOther := pollErr != nil && !pollDenied && !pollPending
		deleteOK := deleteErr == nil
		deleteInUse := apperr.IsCode(deleteErr, machines.CodeProfileInUse)
		deleteOther := deleteErr != nil && !deleteInUse

		pollLabel := "ok"
		if pollErr != nil {
			if appErr, ok := apperr.As(pollErr); ok {
				pollLabel = appErr.Code
			} else {
				pollLabel = pollErr.Error()
			}
		}
		deleteLabel := "ok"
		if deleteErr != nil {
			if appErr, ok := apperr.As(deleteErr); ok {
				deleteLabel = appErr.Code
			} else {
				deleteLabel = deleteErr.Error()
			}
		}

		if pollSuccess && !strings.HasPrefix(pollRes.Token, machines.TokenPrefix) {
			t.Errorf("iteration %d: Poll succeeded with token %q", i, pollRes.Token)
		}
		if pollSuccess {
			e.secrets = append(e.secrets, pollRes.Token, strings.TrimPrefix(pollRes.Token, machines.TokenPrefix))
		}
		if pollOther {
			t.Errorf("iteration %d: unexpected Poll error: %v", i, pollErr)
		}
		if deleteOther {
			t.Errorf("iteration %d: unexpected DeleteProfile error: %v", i, deleteErr)
		}

		var consistent bool
		var outcome string
		switch {
		case pollOther || deleteOther:
			consistent = false
			outcome = fmt.Sprintf("unexpected (poll=%s delete=%s)", pollLabel, deleteLabel)
		case pollSuccess:
			consistent = deleteInUse
			outcome = fmt.Sprintf("a: poll token, delete %s", deleteLabel)
		case deleteOK:
			// After the second poll, a deleted profile can only mean access_denied.
			consistent = pollDenied
			outcome = fmt.Sprintf("b: delete ok, poll %s", pollLabel)
		default:
			consistent = false
			outcome = fmt.Sprintf("inconsistent (poll=%s delete=%s)", pollLabel, deleteLabel)
		}
		if !consistent {
			t.Errorf("iteration %d: inconsistent outcome: poll err=%v (token=%q), delete err=%v", i, pollErr, pollRes.Token, deleteErr)
		}
		outcomes[outcome]++
	}
	t.Logf("poll/delete outcomes: %v", outcomes)

	var nullProfiles int
	if err := e.f.Store.Pool.QueryRow(ctx, "SELECT count(*) FROM machines WHERE status = 'active' AND profile_id IS NULL").Scan(&nullProfiles); err != nil {
		t.Fatalf("check active machines without profile: %v", err)
	}
	if nullProfiles != 0 {
		t.Errorf("active machines with NULL profile_id = %d, want 0", nullProfiles)
	}
}
