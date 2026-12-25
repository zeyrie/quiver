package api

import (
	"context"
	"net/http"
	"net/url"
	"time"
	"uuid"

	"github.com/danielgtaylor/huma/v2"

	"github.com/zeyrie/quiver/internal/actor"
	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/domain/machines"
)

// GrantPage is the console page that approves a machine grant (/auth/grant?code=…).
const GrantPage = "/auth/grant"

// GrantInfo is a machine grant as the machine and its owner see it. It never carries the code or the token.
type GrantInfo struct {
	ID        uuid.UUID   `json:"id"`
	MachineID uuid.UUID   `json:"machine_id"`
	Machine   GrantHolder `json:"machine" doc:"The machine that asked"`
	Purpose   string      `json:"purpose" enum:"import"`
	Profile   string      `json:"profile" doc:"The profile slug the machine may move itself to with the token (import creates it)"`
	Status    string      `json:"status" enum:"pending,approved,denied,issued,revoked,expired"`
	CreatedAt time.Time   `json:"created_at"`
	ExpiresAt time.Time   `json:"expires_at" doc:"When the request expires; once issued, when the token stops working"`
	DecidedAt *time.Time  `json:"decided_at"`
	IssuedAt  *time.Time  `json:"issued_at"`
}

// GrantHolder names the machine a grant is for.
type GrantHolder struct {
	Label    string `json:"label"`
	Hostname string `json:"hostname"`
	Platform string `json:"platform"`
}

func grantInfoOf(g machines.Grant) GrantInfo {
	return GrantInfo{
		ID: g.ID, MachineID: g.MachineID, Purpose: g.Purpose, Profile: g.Profile, Status: g.Status,
		Machine:   GrantHolder{Label: g.Machine.Label, Hostname: g.Machine.Hostname, Platform: g.Machine.Platform},
		CreatedAt: g.CreatedAt, ExpiresAt: g.ExpiresAt, DecidedAt: g.DecidedAt, IssuedAt: g.IssuedAt,
	}
}

// GrantStarted is a new grant request: the user code the person checks in the console, shown once.
type GrantStarted struct {
	Grant                   GrantInfo `json:"grant"`
	UserCode                string    `json:"user_code" example:"KXQM-BTRD" doc:"Code the person types or checks in the console"`
	VerificationURI         string    `json:"verification_uri" doc:"The console page that approves grants"`
	VerificationURIComplete string    `json:"verification_uri_complete" doc:"The same page with the user code filled in"`
	ExpiresIn               int       `json:"expires_in" doc:"Seconds until the request expires"`
	Interval                int       `json:"interval" doc:"Seconds to wait between pickups"`
}

// GrantToken is a grant's access token, returned once.
type GrantToken struct {
	Token     string   `json:"token" doc:"The access token (qv_pat_…). Keep it in memory only; it is never shown again"`
	ExpiresIn int      `json:"expires_in" doc:"Seconds until the token stops working"`
	Scopes    []string `json:"scopes" nullable:"false"`
}

func (h machineHandlers) registerGrants(api huma.API) {
	tags := []string{"Machine grants"}
	huma.Register(api, withAccess(huma.Operation{
		OperationID:   "request-machine-grant",
		Method:        http.MethodPost,
		Path:          "/machines/me/grants",
		Summary:       "Ask for a short-lived access token (machine token)",
		Description:   "For `quiver import`: a short-lived library:import token. It may read the library, add blobs, skills, skill versions and instruction fragments, create the named profile and replace its items, and move this machine to it; nothing else. The owner approves it in the console with TOTP step-up within 10 minutes, using the user code. The machine's earlier open grants end.",
		Tags:          tags,
		DefaultStatus: http.StatusCreated,
		Errors:        []int{http.StatusUnprocessableEntity},
	}, AccessMachine), h.requestGrant)
	huma.Register(api, withAccess(huma.Operation{
		OperationID: "pick-up-machine-grant",
		Method:      http.MethodPost,
		Path:        "/machines/me/grants/{id}/token",
		Summary:     "Pick up a grant's access token (machine token)",
		Description: "428 authorization_pending: ask again after `interval` seconds. 410 expired_token. 403 access_denied. 400 invalid_grant: already picked up or revoked. The first call after approval returns the token, only once; it works for an hour.",
		Tags:        tags,
		Errors:      []int{http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusGone, http.StatusPreconditionRequired},
	}, AccessMachine), h.pickUpGrant)
	huma.Register(api, withAccess(huma.Operation{
		OperationID:   "revoke-machine-grant",
		Method:        http.MethodDelete,
		Path:          "/machines/me/grants/{id}",
		Summary:       "End one of this machine's grants (machine token)",
		Description:   "The token stops working at once. Ending an ended grant changes nothing.",
		Tags:          tags,
		DefaultStatus: http.StatusNoContent,
		Errors:        []int{http.StatusNotFound},
	}, AccessMachine), h.revokeGrant)
	huma.Register(api, withAccess(huma.Operation{
		OperationID: "find-machine-grant",
		Method:      http.MethodPost,
		Path:        "/grants/find",
		Summary:     "Find a pending grant of one of your machines by its user code",
		Description: "A wrong, expired, decided or another user's code is 404.",
		Tags:        tags,
		Errors:      []int{http.StatusNotFound},
	}, AccessUser), h.findGrant)
	huma.Register(api, withAccess(huma.Operation{
		OperationID: "approve-machine-grant",
		Method:      http.MethodPost,
		Path:        "/grants/approve",
		Summary:     "Approve a pending grant by its user code",
		Description: "Needs TOTP step-up (403 step_up_required). The machine picks up its token on its next call.",
		Tags:        tags,
		Errors:      []int{http.StatusForbidden, http.StatusNotFound},
	}, AccessUser), h.approveGrant)
	huma.Register(api, withAccess(huma.Operation{
		OperationID: "deny-machine-grant",
		Method:      http.MethodPost,
		Path:        "/grants/deny",
		Summary:     "Deny a pending grant by its user code",
		Tags:        tags,
		Errors:      []int{http.StatusNotFound},
	}, AccessUser), h.denyGrant)
}

type requestGrantInput struct {
	Body struct {
		Purpose string `json:"purpose" enum:"import"`
		Profile string `json:"profile" maxLength:"64" doc:"Slug of the profile the machine will move itself to (it need not exist yet)"`
	}
}

type requestGrantOutput struct {
	Body GrantStarted
}

func (h machineHandlers) requestGrant(ctx context.Context, in *requestGrantInput) (*requestGrantOutput, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	started, err := h.svc.RequestGrant(ctx, a, machines.GrantInput{Purpose: in.Body.Purpose, Profile: in.Body.Profile})
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	page := *h.publicURL
	page.Path, page.RawQuery, page.Fragment = GrantPage, "", ""
	complete := page
	complete.RawQuery = url.Values{"code": {started.UserCode}}.Encode()
	return &requestGrantOutput{Body: GrantStarted{
		Grant: grantInfoOf(started.Grant), UserCode: started.UserCode, VerificationURI: page.String(),
		VerificationURIComplete: complete.String(), ExpiresIn: int(machines.GrantRequestLifetime / time.Second),
		Interval: int(machines.PollInterval / time.Second),
	}}, nil
}

type grantIDInput struct {
	ID uuid.UUID `path:"id"`
}

type grantTokenOutput struct {
	Body GrantToken
}

func (h machineHandlers) pickUpGrant(ctx context.Context, in *grantIDInput) (*grantTokenOutput, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	issued, err := h.svc.PickUpGrant(ctx, a, in.ID)
	if err != nil {
		if e, ok := apperr.As(err); ok && e.Kind != apperr.KindNotFound {
			return nil, h.pollProblem(ctx, err)
		}
		return nil, h.fail(ctx, err)
	}
	return &grantTokenOutput{Body: GrantToken{
		Token: issued.Token, ExpiresIn: int(issued.ExpiresIn / time.Second), Scopes: issued.Scopes,
	}}, nil
}

func (h machineHandlers) revokeGrant(ctx context.Context, in *grantIDInput) (*struct{}, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	if err := h.svc.RevokeGrant(ctx, a, in.ID); err != nil {
		return nil, h.fail(ctx, err)
	}
	return nil, nil
}

type grantCodeInput struct {
	Body struct {
		UserCode string `json:"user_code" maxLength:"32" example:"KXQM-BTRD" doc:"The code the CLI shows; case, spaces and dashes don't matter"`
	}
}

type grantOutput struct {
	Body struct {
		Grant GrantInfo `json:"grant"`
	}
}

func grantAnswer(g machines.Grant) *grantOutput {
	out := &grantOutput{}
	out.Body.Grant = grantInfoOf(g)
	return out
}

// codeLimits applies the claim rate limits, per client network and per user, to every console call that takes a
// grant's user code (find, approve, deny): each one could be used to guess codes (docs/08-security.md).
func (h machineHandlers) codeLimits(ctx context.Context, a actor.Actor) error {
	if err := h.limits.claimFrom(requestFrom(ctx).client.IP); err != nil {
		return h.fail(ctx, err)
	}
	if err := h.limits.claimBy(a.ID.String()); err != nil {
		return h.fail(ctx, err)
	}
	return nil
}

func (h machineHandlers) findGrant(ctx context.Context, in *grantCodeInput) (*grantOutput, error) {
	a, err := h.userActor(ctx)
	if err != nil {
		return nil, err
	}
	if err := h.codeLimits(ctx, a); err != nil {
		return nil, err
	}
	g, err := h.svc.FindGrant(ctx, a, in.Body.UserCode)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	return grantAnswer(g), nil
}

func (h machineHandlers) approveGrant(ctx context.Context, in *grantCodeInput) (*grantOutput, error) {
	a, err := h.userActor(ctx)
	if err != nil {
		return nil, err
	}
	if err := h.codeLimits(ctx, a); err != nil {
		return nil, err
	}
	if err := requireStepUp(ctx, h.auth); err != nil {
		return nil, h.fail(ctx, err)
	}
	g, err := h.svc.DecideGrant(ctx, a, in.Body.UserCode, true)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	return grantAnswer(g), nil
}

func (h machineHandlers) denyGrant(ctx context.Context, in *grantCodeInput) (*grantOutput, error) {
	a, err := h.userActor(ctx)
	if err != nil {
		return nil, err
	}
	if err := h.codeLimits(ctx, a); err != nil {
		return nil, err
	}
	g, err := h.svc.DecideGrant(ctx, a, in.Body.UserCode, false)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	return grantAnswer(g), nil
}
