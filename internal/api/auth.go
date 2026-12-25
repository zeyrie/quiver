package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"
	"uuid"

	"github.com/danielgtaylor/huma/v2"

	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/auth"
)

// authHandlers are the sign-in steps (docs/08-security.md#console-sign-in). The console's /auth/* pages call them.
type authHandlers struct {
	auth    *auth.Service
	limits  *Limits
	cookie  sessionCookie
	minTime time.Duration
	logger  *slog.Logger
}

// SignInState says where a browser is in signing in.
type SignInState struct {
	Stage string `json:"stage" enum:"none,totp,totp_setup,active" doc:"none: no sign-in in progress. totp: enter a TOTP or recovery code. totp_setup: set up TOTP. active: signed in"`
}

type stateOutput struct {
	SetCookie string `header:"Set-Cookie" doc:"The session cookie, when it changes"`
	Body      SignInState
}

type emailInput struct {
	Body struct {
		Email string `json:"email" maxLength:"254" example:"ann@example.com"`
	}
}

type tokenInput struct {
	Body struct {
		Token string `json:"token" maxLength:"200" doc:"The token from the link (after #token=)"`
	}
}

type codeInput struct {
	Body struct {
		Code string `json:"code" maxLength:"40" example:"123456" doc:"The code; spaces and dashes are ignored"`
	}
}

// TOTPEnrollment is a new TOTP secret to add to an authenticator app. It is shown once.
type TOTPEnrollment struct {
	URI    string `json:"otpauth_uri" doc:"otpauth:// URI with issuer Quiver and the email address as the account"`
	Secret string `json:"secret" doc:"The base32 secret, for typing it in by hand"`
	QRCode string `json:"qr_code" doc:"The URI as a QR code: a data:image/png;base64 URI"`
}

type enrollmentOutput struct {
	Body TOTPEnrollment
}

// SetupCompleted is a confirmed TOTP setup.
type SetupCompleted struct {
	Stage         string   `json:"stage" enum:"active"`
	RecoveryCodes []string `json:"recovery_codes" nullable:"false" doc:"Single-use codes for when the authenticator is lost. Shown only now: save them"`
}

type setupOutput struct {
	SetCookie string `header:"Set-Cookie"`
	Body      SetupCompleted
}

// StepUp is the session's last TOTP verification.
type StepUp struct {
	TOTPVerifiedAt time.Time `json:"totp_verified_at"`
	ValidUntil     time.Time `json:"valid_until" doc:"Sensitive actions need no other code until then"`
}

type stepUpOutput struct {
	Body StepUp
}

type signOutOutput struct {
	SetCookie string `header:"Set-Cookie"`
}

func (h authHandlers) register(api huma.API) {
	tags := []string{"Sign-in"}
	huma.Register(api, withAccess(huma.Operation{
		OperationID:   "request-magic-link",
		Method:        http.MethodPost,
		Path:          "/auth/magic-link",
		Summary:       "Email a sign-in link",
		Description:   "Emails a single-use sign-in link, valid for 15 minutes, if the address belongs to a user. The answer is the same either way, so it doesn't reveal who has an account.",
		Tags:          tags,
		DefaultStatus: http.StatusAccepted,
	}, AccessPublic), h.requestLink)
	huma.Register(api, withAccess(huma.Operation{
		OperationID: "confirm-magic-link",
		Method:      http.MethodPost,
		Path:        "/auth/magic-link/confirm",
		Summary:     "Use a sign-in, setup or login link",
		Description: "Uses the link up and sets the session cookie for the next step: totp, or totp_setup if the user has no TOTP yet. Opening the link only shows a button, so mail scanners can't use it up. Fails with sign_in_failed for any link that is wrong, expired or used.",
		Tags:        tags,
	}, AccessPublic), h.confirmLink)
	huma.Register(api, withAccess(huma.Operation{
		OperationID: "get-sign-in-state",
		Method:      http.MethodGet,
		Path:        "/auth/state",
		Summary:     "Where this browser is in signing in",
		Tags:        tags,
	}, AccessPublic), h.state)
	huma.Register(api, withAccess(huma.Operation{
		OperationID: "verify-totp",
		Method:      http.MethodPost,
		Path:        "/auth/totp",
		Summary:     "Finish signing in with a TOTP code",
		Description: "For a session at stage totp. Each code works once; 5 wrong codes lock TOTP for 15 minutes (totp_locked).",
		Tags:        tags,
	}, AccessSignInStep), h.verifyTOTP)
	huma.Register(api, withAccess(huma.Operation{
		OperationID: "use-recovery-code",
		Method:      http.MethodPost,
		Path:        "/auth/recovery-code",
		Summary:     "Use a recovery code instead of TOTP",
		Description: "For a session at stage totp. Uses the code up and moves to stage totp_setup: set up a new TOTP to finish signing in. Wrong codes count towards the TOTP lock.",
		Tags:        tags,
	}, AccessSignInStep), h.useRecoveryCode)
	huma.Register(api, withAccess(huma.Operation{
		OperationID: "begin-totp-setup",
		Method:      http.MethodPost,
		Path:        "/auth/totp/setup",
		Summary:     "Start setting up TOTP",
		Description: "For a session at stage totp_setup. Returns a new secret (again on every call) to add to an authenticator app.",
		Tags:        tags,
	}, AccessSignInStep), h.beginSetup)
	huma.Register(api, withAccess(huma.Operation{
		OperationID: "confirm-totp-setup",
		Method:      http.MethodPost,
		Path:        "/auth/totp/setup/confirm",
		Summary:     "Confirm TOTP setup with a first code",
		Description: "Makes the new secret the user's TOTP, replaces the recovery codes with 10 new ones (returned only now) and signs in.",
		Tags:        tags,
	}, AccessSignInStep), h.confirmSetup)
	huma.Register(api, withAccess(huma.Operation{
		OperationID: "step-up",
		Method:      http.MethodPost,
		Path:        "/auth/step-up",
		Summary:     "Confirm a sensitive action with a TOTP code",
		Description: "Sensitive actions answer 403 step_up_required unless a TOTP code was accepted for this session within the last 5 minutes. This accepts one.",
		Tags:        tags,
	}, AccessUser), h.stepUp)
	huma.Register(api, withAccess(huma.Operation{
		OperationID:   "sign-out",
		Method:        http.MethodPost,
		Path:          "/auth/sign-out",
		Summary:       "Sign out",
		Description:   "Ends this browser's session, at any stage, and clears the cookie.",
		Tags:          tags,
		DefaultStatus: http.StatusNoContent,
	}, AccessPublic), h.signOut)
}

// floor makes an answer take at least d, so how long work took doesn't tell whether an account exists.
func floor(ctx context.Context, d time.Duration) func() {
	start := time.Now()
	return func() {
		wait := d - time.Since(start)
		if wait <= 0 {
			return
		}
		t := time.NewTimer(wait)
		defer t.Stop()
		select {
		case <-t.C:
		case <-ctx.Done():
		}
	}
}

func (h authHandlers) requestLink(ctx context.Context, in *emailInput) (*struct{}, error) {
	req := requestFrom(ctx)
	if err := h.limits.linkFrom(req.client.IP); err != nil {
		return nil, fail(ctx, h.logger, err)
	}
	address, err := auth.NormalizeEmail(in.Body.Email)
	if err != nil {
		return nil, fail(ctx, h.logger, err)
	}
	if err := h.limits.linkFor(address); err != nil {
		return nil, fail(ctx, h.logger, err)
	}
	defer floor(ctx, h.minTime)()
	if err := h.auth.RequestMagicLink(ctx, address, req.client); err != nil {
		return nil, fail(ctx, h.logger, err)
	}
	return nil, nil
}

func (h authHandlers) confirmLink(ctx context.Context, in *tokenInput) (*stateOutput, error) {
	req := requestFrom(ctx)
	if err := h.limits.codeFrom(req.client.IP); err != nil {
		return nil, fail(ctx, h.logger, err)
	}
	started, err := h.auth.ConfirmLink(ctx, in.Body.Token, req.client)
	if err != nil {
		return nil, fail(ctx, h.logger, err)
	}
	return h.started(started), nil
}

func (h authHandlers) started(s auth.Started) *stateOutput {
	return &stateOutput{
		SetCookie: h.cookie.holding(s.Token, s.Session.ExpiresAt).String(),
		Body:      SignInState{Stage: string(s.Session.Stage)},
	}
}

func (h authHandlers) state(ctx context.Context, _ *struct{}) (*stateOutput, error) {
	sess, ok, err := h.auth.State(ctx, requestFrom(ctx).token)
	if err != nil {
		return nil, fail(ctx, h.logger, err)
	}
	if !ok {
		return &stateOutput{Body: SignInState{Stage: "none"}}, nil
	}
	return &stateOutput{Body: SignInState{Stage: string(sess.Stage)}}, nil
}

// step checks the per-network limit and that there is a session cookie.
func (h authHandlers) step(ctx context.Context) (string, error) {
	req := requestFrom(ctx)
	if err := h.limits.codeFrom(req.client.IP); err != nil {
		return "", err
	}
	if req.token == "" {
		return "", auth.ErrSignInRequired()
	}
	return req.token, nil
}

func (h authHandlers) verifyTOTP(ctx context.Context, in *codeInput) (*stateOutput, error) {
	token, err := h.step(ctx)
	if err != nil {
		return nil, fail(ctx, h.logger, err)
	}
	started, err := h.auth.VerifyTOTP(ctx, token, in.Body.Code)
	if err != nil {
		return nil, fail(ctx, h.logger, err)
	}
	return h.started(started), nil
}

func (h authHandlers) useRecoveryCode(ctx context.Context, in *codeInput) (*stateOutput, error) {
	token, err := h.step(ctx)
	if err != nil {
		return nil, fail(ctx, h.logger, err)
	}
	sess, err := h.auth.UseRecoveryCode(ctx, token, in.Body.Code)
	if err != nil {
		return nil, fail(ctx, h.logger, err)
	}
	return &stateOutput{
		SetCookie: h.cookie.holding(token, sess.ExpiresAt).String(),
		Body:      SignInState{Stage: string(sess.Stage)},
	}, nil
}

func (h authHandlers) beginSetup(ctx context.Context, _ *struct{}) (*enrollmentOutput, error) {
	token, err := h.step(ctx)
	if err != nil {
		return nil, fail(ctx, h.logger, err)
	}
	e, err := h.auth.BeginTOTPSetup(ctx, token)
	if err != nil {
		return nil, fail(ctx, h.logger, err)
	}
	return &enrollmentOutput{Body: TOTPEnrollment{URI: e.URI, Secret: e.Secret, QRCode: e.QRCode}}, nil
}

func (h authHandlers) confirmSetup(ctx context.Context, in *codeInput) (*setupOutput, error) {
	token, err := h.step(ctx)
	if err != nil {
		return nil, fail(ctx, h.logger, err)
	}
	result, err := h.auth.ConfirmTOTPSetup(ctx, token, in.Body.Code)
	if err != nil {
		return nil, fail(ctx, h.logger, err)
	}
	return &setupOutput{
		SetCookie: h.cookie.holding(result.Started.Token, result.Started.Session.ExpiresAt).String(),
		Body:      SetupCompleted{Stage: string(auth.StageActive), RecoveryCodes: result.RecoveryCodes},
	}, nil
}

func (h authHandlers) stepUp(ctx context.Context, in *codeInput) (*stepUpOutput, error) {
	token, err := h.step(ctx)
	if err != nil {
		return nil, fail(ctx, h.logger, err)
	}
	sess, err := h.auth.StepUp(ctx, token, in.Body.Code)
	if err != nil {
		return nil, fail(ctx, h.logger, err)
	}
	if sess.TOTPVerifiedAt == nil {
		return nil, fail(ctx, h.logger, apperr.Internal(errors.New("api: step-up recorded no time")))
	}
	at := *sess.TOTPVerifiedAt
	return &stepUpOutput{Body: StepUp{TOTPVerifiedAt: at, ValidUntil: at.Add(auth.StepUpWindow)}}, nil
}

func (h authHandlers) signOut(ctx context.Context, _ *struct{}) (*signOutOutput, error) {
	if err := h.auth.SignOut(ctx, requestFrom(ctx).token); err != nil {
		return nil, fail(ctx, h.logger, err)
	}
	return &signOutOutput{SetCookie: h.cookie.cleared().String()}, nil
}

// sessionHandlers are the signed-in user's own account and sessions.
type sessionHandlers struct {
	auth   *auth.Service
	cookie sessionCookie
	logger *slog.Logger
}

// Me is the signed-in user.
type Me struct {
	ID          uuid.UUID   `json:"id"`
	Username    string      `json:"username" example:"ann"`
	DisplayName string      `json:"display_name"`
	Email       string      `json:"email" example:"ann@example.com"`
	Role        string      `json:"role" enum:"owner,member" doc:"owner: server admin. member: regular user"`
	Session     SessionInfo `json:"session" doc:"The session this request used"`
}

// SessionInfo describes a session. It never includes the token.
type SessionInfo struct {
	ID             uuid.UUID  `json:"id"`
	Current        bool       `json:"current" doc:"This is the session the request used"`
	UserAgent      string     `json:"user_agent"`
	IP             string     `json:"ip,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	LastSeenAt     time.Time  `json:"last_seen_at" doc:"Accurate to about an hour"`
	ExpiresAt      time.Time  `json:"expires_at"`
	TOTPVerifiedAt *time.Time `json:"totp_verified_at,omitempty" doc:"Last TOTP code accepted for this session (sign-in or step-up)"`
}

func sessionInfo(s auth.Session, currentID uuid.UUID) SessionInfo {
	info := SessionInfo{
		ID: s.ID, Current: s.ID == currentID, UserAgent: s.UserAgent, CreatedAt: s.CreatedAt,
		LastSeenAt: s.LastSeenAt, ExpiresAt: s.ExpiresAt, TOTPVerifiedAt: s.TOTPVerifiedAt,
	}
	if s.IP.IsValid() {
		info.IP = s.IP.String()
	}
	return info
}

type meOutput struct {
	Body Me
}

// SessionList is the user's active sessions, newest first.
type SessionList struct {
	Sessions []SessionInfo `json:"sessions" nullable:"false"`
}

type sessionsOutput struct {
	Body SessionList
}

type sessionIDInput struct {
	ID uuid.UUID `path:"id"`
}

type revokeOutput struct {
	SetCookie string `header:"Set-Cookie" doc:"Clears the cookie when the current session was revoked"`
}

func (h sessionHandlers) register(api huma.API) {
	huma.Register(api, withAccess(huma.Operation{
		OperationID: "get-me",
		Method:      http.MethodGet,
		Path:        "/me",
		Summary:     "Who is signed in",
		Tags:        []string{"Account"},
	}, AccessUser), h.me)
	huma.Register(api, withAccess(huma.Operation{
		OperationID: "list-sessions",
		Method:      http.MethodGet,
		Path:        "/sessions",
		Summary:     "List your sessions",
		Description: "Your signed-in sessions, newest first. Only ever your own.",
		Tags:        []string{"Account"},
	}, AccessUser), h.list)
	huma.Register(api, withAccess(huma.Operation{
		OperationID:   "revoke-session",
		Method:        http.MethodDelete,
		Path:          "/sessions/{id}",
		Summary:       "Revoke one of your sessions",
		Description:   "Ends the session at once. Another user's session is not_found.",
		Tags:          []string{"Account"},
		DefaultStatus: http.StatusNoContent,
	}, AccessUser), h.revoke)
}

func (h sessionHandlers) me(ctx context.Context, _ *struct{}) (*meOutput, error) {
	ctx, who, cur := signedIn(ctx)
	user, err := h.auth.GetUser(ctx, who.ID)
	if err != nil {
		return nil, fail(ctx, h.logger, err)
	}
	return &meOutput{Body: Me{
		ID: user.ID, Username: user.Username, DisplayName: user.DisplayName, Email: user.Email, Role: string(user.Role),
		Session: sessionInfo(cur.Session, cur.Session.ID),
	}}, nil
}

func (h sessionHandlers) list(ctx context.Context, _ *struct{}) (*sessionsOutput, error) {
	ctx, who, cur := signedIn(ctx)
	sessions, err := h.auth.ListSessions(ctx, who)
	if err != nil {
		return nil, fail(ctx, h.logger, err)
	}
	out := SessionList{Sessions: make([]SessionInfo, len(sessions))}
	for i, s := range sessions {
		out.Sessions[i] = sessionInfo(s, cur.Session.ID)
	}
	return &sessionsOutput{Body: out}, nil
}

func (h sessionHandlers) revoke(ctx context.Context, in *sessionIDInput) (*revokeOutput, error) {
	ctx, who, cur := signedIn(ctx)
	if err := h.auth.RevokeSession(ctx, who, in.ID); err != nil {
		return nil, fail(ctx, h.logger, err)
	}
	if in.ID == cur.Session.ID {
		return &revokeOutput{SetCookie: h.cookie.cleared().String()}, nil
	}
	return &revokeOutput{}, nil
}

// requireStepUp refuses with step_up_required unless the request's session had a TOTP code accepted within
// auth.StepUpWindow. Operations for sensitive actions call it first (QVR-5 onwards).
func requireStepUp(ctx context.Context, a *auth.Service) error {
	ctx, _, _ = signedIn(ctx)
	return a.RequireStepUp(ctx)
}
