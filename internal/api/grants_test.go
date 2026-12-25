package api

import (
	"encoding/base64"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zeyrie/quiver/internal/auth"
	"github.com/zeyrie/quiver/internal/domain/machines"
)

type grantBody struct {
	Grant GrantInfo `json:"grant"`
}

// requestGrant asks for an import grant with the machine token, recording the user code for the leak checks.
func (e *machineEnv) requestGrant(machineToken, profile string) GrantStarted {
	e.t.Helper()
	gs := expect[GrantStarted](e.t, e.cli("POST", "/machines/me/grants", body(map[string]string{"purpose": "import", "profile": profile}), machineToken), 201)
	e.secrets = append(e.secrets, gs.UserCode, strings.ReplaceAll(gs.UserCode, "-", ""))
	return gs
}

// grantToken runs a grant through approval and pickup and returns its access token.
func (e *machineEnv) grantToken(b *browser, secret, machineToken, profile string) (GrantStarted, string) {
	e.t.Helper()
	gs := e.requestGrant(machineToken, profile)
	e.stepUp(b, secret)
	expect[grantBody](e.t, b.do("POST", "/grants/approve", body(map[string]string{"user_code": gs.UserCode})), 200)
	tok := expect[GrantToken](e.t, e.cli("POST", "/machines/me/grants/"+gs.Grant.ID.String()+"/token", "", machineToken), 200)
	e.secrets = append(e.secrets, tok.Token)
	return gs, tok.Token
}

func skillPush(slug string) string {
	return body(map[string]any{"slug": slug, "files": []map[string]string{
		{"path": "SKILL.md", "content_base64": base64.StdEncoding.EncodeToString([]byte(skillMD(slug, "imported")))},
	}})
}

// The whole grant flow over HTTP: request → pending → find → approve with step-up → the token once → library
// writes and the one allowed machine move → revoke → the token stops working.
func TestGrantFlowOverHTTP(t *testing.T) {
	e := machineAPI(t, roomyMachineLimits)
	b, secret := e.signedIn("ann", "ann@example.com", true)
	e.profile(b, "personal")
	mt := e.enrolled(b, "personal")
	other := e.enrolled(b, "personal")

	// A machine token alone can't write to the library.
	expectProblem(t, e.cli("POST", "/skills", skillPush("nope"), mt.Token), 403, "forbidden")

	gs := e.requestGrant(mt.Token, "imported")
	if gs.Grant.Status != "pending" || gs.Grant.Profile != "imported" || gs.Grant.Purpose != "import" || gs.Grant.MachineID != mt.MachineID ||
		gs.ExpiresIn != 600 || gs.Interval != 5 || len(gs.UserCode) != 9 ||
		gs.VerificationURI != "https://quiver.example.com/auth/grant" ||
		gs.VerificationURIComplete != "https://quiver.example.com/auth/grant?code="+gs.UserCode {
		t.Fatalf("grant started = %+v", gs)
	}
	expectProblem(t, e.cli("POST", "/machines/me/grants/"+gs.Grant.ID.String()+"/token", "", mt.Token), http.StatusPreconditionRequired, machines.CodeAuthorizationPending)
	// Another machine of the same owner can't pick it up or end it.
	expectProblem(t, e.cli("POST", "/machines/me/grants/"+gs.Grant.ID.String()+"/token", "", other.Token), 404, "not_found")
	expectProblem(t, e.cli("DELETE", "/machines/me/grants/"+gs.Grant.ID.String(), "", other.Token), 404, "not_found")

	// The person types the code (any case, no dash) and sees which machine asks for what.
	found := expect[grantBody](t, b.do("POST", "/grants/find", body(map[string]string{"user_code": strings.ToLower(strings.ReplaceAll(gs.UserCode, "-", ""))})), 200).Grant
	if found.ID != gs.Grant.ID || found.Machine.Hostname != "test-mac" || found.Profile != "imported" || found.Status != "pending" {
		t.Fatalf("found = %+v", found)
	}
	// Approving needs a fresh TOTP code.
	e.f.Clock.Advance(auth.StepUpWindow + time.Second)
	expectProblem(t, b.do("POST", "/grants/approve", body(map[string]string{"user_code": gs.UserCode})), 403, auth.CodeStepUpRequired)
	e.stepUp(b, secret)
	approved := expect[grantBody](t, b.do("POST", "/grants/approve", body(map[string]string{"user_code": gs.UserCode})), 200).Grant
	if approved.Status != "approved" || approved.DecidedAt == nil {
		t.Fatalf("approved = %+v", approved)
	}
	// Decided: the code finds nothing any more.
	expectProblem(t, b.do("POST", "/grants/deny", body(map[string]string{"user_code": gs.UserCode})), 404, "not_found")

	tok := expect[GrantToken](t, e.cli("POST", "/machines/me/grants/"+gs.Grant.ID.String()+"/token", "", mt.Token), 200)
	e.secrets = append(e.secrets, tok.Token)
	if !machines.LooksLikeGrantToken(tok.Token) || tok.ExpiresIn != 3600 || !slices.Equal(tok.Scopes, []string{"library:write"}) {
		t.Fatalf("token = %d chars, %+v", len(tok.Token), tok.Scopes)
	}
	// Once only.
	expectProblem(t, e.cli("POST", "/machines/me/grants/"+gs.Grant.ID.String()+"/token", "", mt.Token), 400, machines.CodeInvalidGrant)

	// The token reads and writes the library and creates profiles.
	expect[struct{}](t, e.cli("POST", "/skills", skillPush("imported-skill"), tok.Token), 201)
	expect[struct{}](t, e.cli("GET", "/skills", "", tok.Token), 200)
	expect[struct{}](t, e.cli("POST", "/instructions", body(map[string]any{"slug": "imp", "title": "Imp", "body": "x\n"}), tok.Token), 201)
	expect[struct{}](t, e.cli("POST", "/profiles", body(map[string]any{"slug": "imported", "name": "imported"}), tok.Token), 201)
	expect[struct{}](t, e.cli("POST", "/profiles", body(map[string]any{"slug": "elsewhere", "name": "elsewhere"}), tok.Token), 201)

	// It's no machine token and no session: machine endpoints and the rest of the console are refused.
	expectProblem(t, e.cli("GET", "/machines/me", "", tok.Token), 403, "forbidden")
	expectProblem(t, e.cli("GET", "/machines/me/manifest", "", tok.Token), 403, "forbidden")
	expectProblem(t, e.cli("POST", "/machines/me/grants", body(map[string]string{"purpose": "import", "profile": "x"}), tok.Token), 403, "forbidden")
	expectProblem(t, e.cli("GET", "/machines", "", tok.Token), 403, "forbidden")
	expectProblem(t, e.cli("POST", "/grants/approve", body(map[string]string{"user_code": gs.UserCode}), tok.Token), 403, "forbidden")
	expectProblem(t, e.cli("POST", "/machines/"+mt.MachineID.String()+"/revoke", "", tok.Token), 403, "forbidden")

	// It moves only its own machine, only to its grant's profile, and renames nothing.
	mid := mt.MachineID.String()
	expectProblem(t, e.cli("PATCH", "/machines/"+mid, body(map[string]string{"profile": "elsewhere"}), tok.Token), 403, "forbidden")
	expectProblem(t, e.cli("PATCH", "/machines/"+other.MachineID.String(), body(map[string]string{"profile": "imported"}), tok.Token), 403, "forbidden")
	expectProblem(t, e.cli("PATCH", "/machines/"+mid, body(map[string]string{"label": "x"}), tok.Token), 403, "forbidden")
	expectProblem(t, e.cli("PATCH", "/machines/"+mid, body(map[string]string{"label": "x", "profile": "imported"}), tok.Token), 403, "forbidden")
	moved := expect[machineBody](t, e.cli("PATCH", "/machines/"+mid, body(map[string]string{"profile": "imported"}), tok.Token), 200).Machine
	if moved.Profile == nil || *moved.Profile != "imported" {
		t.Fatalf("moved = %+v", moved)
	}
	m := expect[struct {
		Profile string `json:"profile"`
	}](t, e.cli("GET", "/machines/me/manifest", "", mt.Token), 200)
	if m.Profile != "imported" {
		t.Fatalf("manifest profile = %q", m.Profile)
	}

	// The machine ends the grant: the token is 401 token_expired (never machine_revoked, which wipes the CLI).
	if rec := e.cli("DELETE", "/machines/me/grants/"+gs.Grant.ID.String(), "", mt.Token); rec.Code != 204 {
		t.Fatalf("revoke = %d %s", rec.Code, rec.Body)
	}
	if rec := e.cli("DELETE", "/machines/me/grants/"+gs.Grant.ID.String(), "", mt.Token); rec.Code != 204 {
		t.Fatalf("revoke again = %d %s", rec.Code, rec.Body)
	}
	expectProblem(t, e.cli("GET", "/skills", "", tok.Token), 401, machines.CodeTokenExpired)
	expectProblem(t, e.cli("PATCH", "/machines/"+mid, body(map[string]string{"profile": "imported"}), tok.Token), 401, machines.CodeTokenExpired)

	for kind, want := range map[string]int{
		machines.EventGrantRequested: 1, machines.EventGrantApproved: 1, machines.EventGrantIssued: 1, machines.EventGrantRevoked: 1,
		machines.EventGrantDenied: 0, machines.EventMachineProfile: 1,
	} {
		if n := eventCount(t, e.f, kind); n != want {
			t.Errorf("%d %s events, want %d", n, kind, want)
		}
	}
	// Library changes made with the token are attributed to it.
	var actorKind string
	if err := e.f.Store.Pool.QueryRow(t.Context(), `SELECT actor_type FROM events WHERE kind = 'skill.created' AND data->>'slug' = 'imported-skill'`).Scan(&actorKind); err != nil {
		t.Fatal(err)
	}
	if actorKind != "token" {
		t.Errorf("skill.created actor = %q, want token", actorKind)
	}
}

func TestGrantDenyExpiryAndReplacement(t *testing.T) {
	e := machineAPI(t, roomyMachineLimits)
	b, secret := e.signedIn("ann", "ann@example.com", true)
	e.profile(b, "personal")
	mt := e.enrolled(b, "personal")

	// Denied: the pickup says so.
	gs := e.requestGrant(mt.Token, "imported")
	expect[grantBody](t, b.do("POST", "/grants/deny", body(map[string]string{"user_code": gs.UserCode})), 200)
	expectProblem(t, e.cli("POST", "/machines/me/grants/"+gs.Grant.ID.String()+"/token", "", mt.Token), 403, machines.CodeAccessDenied)

	// Expired before approval: 410, and the code no longer works in the console.
	gs = e.requestGrant(mt.Token, "imported")
	e.f.Clock.Advance(machines.GrantRequestLifetime)
	expectProblem(t, e.cli("POST", "/machines/me/grants/"+gs.Grant.ID.String()+"/token", "", mt.Token), 410, machines.CodeExpiredToken)
	e.stepUp(b, secret)
	expectProblem(t, b.do("POST", "/grants/approve", body(map[string]string{"user_code": gs.UserCode})), 404, "not_found")

	// A new request ends the open one: its code is gone and its pickup is invalid.
	first := e.requestGrant(mt.Token, "imported")
	second := e.requestGrant(mt.Token, "imported")
	expectProblem(t, b.do("POST", "/grants/find", body(map[string]string{"user_code": first.UserCode})), 404, "not_found")
	expectProblem(t, e.cli("POST", "/machines/me/grants/"+first.Grant.ID.String()+"/token", "", mt.Token), 400, machines.CodeInvalidGrant)
	expect[grantBody](t, b.do("POST", "/grants/find", body(map[string]string{"user_code": second.UserCode})), 200)

	// An issued token stops after an hour.
	_, tok := e.grantToken(b, secret, mt.Token, "imported")
	expect[struct{}](t, e.cli("GET", "/skills", "", tok), 200)
	e.f.Clock.Advance(machines.GrantTokenLifetime)
	expectProblem(t, e.cli("GET", "/skills", "", tok), 401, machines.CodeTokenExpired)

	// Revoking the machine ends its token too, still with token_expired.
	_, tok = e.grantToken(b, secret, mt.Token, "imported")
	e.stepUp(b, secret)
	expect[machineBody](t, b.do("POST", "/machines/"+mt.MachineID.String()+"/revoke", ""), 200)
	expectProblem(t, e.cli("GET", "/skills", "", tok), 401, machines.CodeTokenExpired)
	// A revoked machine can't ask for a new grant.
	expectProblem(t, e.cli("POST", "/machines/me/grants", body(map[string]string{"purpose": "import", "profile": "x"}), mt.Token), 401, machines.CodeMachineRevoked)
}

func TestGrantIsolationAndValidation(t *testing.T) {
	e := machineAPI(t, roomyMachineLimits)
	ann, annSecret := e.signedIn("ann", "ann@example.com", true)
	bob, bobSecret := e.signedIn("bob", "bob@example.com", false)
	e.profile(ann, "personal")
	e.profile(bob, "bobs")
	mt := e.enrolled(ann, "personal")
	gs := e.requestGrant(mt.Token, "imported")

	// Another user's code finds nothing and can't be decided.
	expectProblem(t, bob.do("POST", "/grants/find", body(map[string]string{"user_code": gs.UserCode})), 404, "not_found")
	e.stepUp(bob, bobSecret)
	expectProblem(t, bob.do("POST", "/grants/approve", body(map[string]string{"user_code": gs.UserCode})), 404, "not_found")
	expectProblem(t, bob.do("POST", "/grants/deny", body(map[string]string{"user_code": gs.UserCode})), 404, "not_found")
	expectProblem(t, ann.do("POST", "/grants/find", body(map[string]string{"user_code": "nonsense!"})), 404, "not_found")

	// A session can't use the machine's grant endpoints, and no token can use them without being a machine token.
	if rec := ann.do("POST", "/machines/me/grants", body(map[string]string{"purpose": "import", "profile": "x"})); rec.Code != 401 && rec.Code != 403 {
		t.Fatalf("session on a machine endpoint = %d", rec.Code)
	}
	// Bad input.
	if rec := e.cli("POST", "/machines/me/grants", body(map[string]string{"purpose": "upload", "profile": "x"}), mt.Token); rec.Code != 422 {
		t.Fatalf("bad purpose = %d %s", rec.Code, rec.Body)
	}
	if rec := e.cli("POST", "/machines/me/grants", body(map[string]string{"purpose": "import", "profile": "Not A Slug"}), mt.Token); rec.Code != 422 {
		t.Fatalf("bad profile = %d %s", rec.Code, rec.Body)
	}

	// Ann's token can't see or touch Bob's library, or move Bob's machine.
	bobMachine := e.enrolled(bob, "bobs")
	_, tok := e.grantToken(ann, annSecret, mt.Token, "imported")
	if rec := e.cli("GET", "/skills/bobs-skill", "", tok); rec.Code != 404 {
		t.Fatalf("bob's skill with ann's token = %d", rec.Code)
	}
	if rec := e.cli("PATCH", "/machines/"+bobMachine.MachineID.String(), body(map[string]string{"profile": "imported"}), tok); rec.Code != 403 && rec.Code != 404 {
		t.Fatalf("bob's machine with ann's token = %d", rec.Code)
	}
	// A made-up token of the right shape is the same 401 as an expired one.
	expectProblem(t, e.cli("GET", "/skills", "", machines.GrantTokenPrefix+strings.Repeat("A", 52)), 401, machines.CodeTokenExpired)
}
