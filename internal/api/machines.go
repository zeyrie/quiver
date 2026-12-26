package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"time"
	"uuid"

	"github.com/danielgtaylor/huma/v2"

	"github.com/zeyrie/quiver/internal/actor"
	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/auth"
	"github.com/zeyrie/quiver/internal/domain/library"
	"github.com/zeyrie/quiver/internal/domain/machines"
	"github.com/zeyrie/quiver/internal/manifest"
)

// machineHandlers are enrollment (docs/05-cli-and-sync.md#enrollment), machine management in the console, and the
// endpoints machines call with their token.
type machineHandlers struct {
	svc       *machines.Service
	library   *library.Service
	auth      *auth.Service
	limits    *Limits
	publicURL *url.URL
	logger    *slog.Logger
}

// maxReportBodyBytes bounds a sync report: a summary, stored on the machine row.
const maxReportBodyBytes = 512 << 10

// DevicePage is the console page that approves an enrollment (/auth/device?code=…).
const DevicePage = "/auth/device"

// EnrollStarted is the device authorization answer (RFC 8628 §3.2).
type EnrollStarted struct {
	DeviceCode              string `json:"device_code" doc:"Secret the CLI polls with. Shown once"`
	UserCode                string `json:"user_code" example:"KXQM-BTRD" doc:"Code the person checks or types in the console"`
	VerificationURI         string `json:"verification_uri" doc:"The console page that approves enrollments"`
	VerificationURIComplete string `json:"verification_uri_complete" doc:"The same page with the user code filled in"`
	ExpiresIn               int    `json:"expires_in" doc:"Seconds until the request expires"`
	Interval                int    `json:"interval" doc:"Seconds to wait between polls"`
}

// MachineToken is the answer of the first poll after approval. The token is returned only this once.
type MachineToken struct {
	MachineID uuid.UUID      `json:"machine_id"`
	Token     string         `json:"token" doc:"The machine token (qv_dev_…). Store it in the keychain; it is never shown again"`
	Account   MachineAccount `json:"account" doc:"The account the machine was enrolled into"`
}

// MachineAccount names the user a machine belongs to.
type MachineAccount struct {
	Username    string `json:"username"`
	DisplayName string `json:"display_name" doc:"Empty when not set"`
}

func accountOf(a machines.Account) MachineAccount {
	return MachineAccount{Username: a.Username, DisplayName: a.DisplayName}
}

// Enrollment is an enrollment request as the user who claimed it sees it.
type Enrollment struct {
	ID               uuid.UUID  `json:"id"`
	Status           string     `json:"status" enum:"pending,approved,denied,expired,completed"`
	Hostname         string     `json:"hostname"`
	Platform         string     `json:"platform" example:"darwin-arm64"`
	RequestedLabel   string     `json:"requested_label"`
	RequestedProfile string     `json:"requested_profile" doc:"Profile slug the CLI suggested; may be empty or not exist"`
	IP               *string    `json:"ip" doc:"Address the request came from, if known"`
	Fingerprint      string     `json:"fingerprint" example:"KQ7M-D2XR-9TBF-4WNA" doc:"Fingerprint of the machine's public key"`
	CreatedAt        time.Time  `json:"created_at"`
	ExpiresAt        time.Time  `json:"expires_at"`
	DecidedAt        *time.Time `json:"decided_at"`
	MachineID        *uuid.UUID `json:"machine_id" doc:"Set once the CLI picked up its token"`
}

func enrollmentOf(r machines.Request) Enrollment {
	e := Enrollment{
		ID: r.ID, Status: r.Status, Hostname: r.Hostname, Platform: r.Platform, RequestedLabel: r.RequestedLabel,
		RequestedProfile: r.RequestedProfile, Fingerprint: r.Fingerprint, CreatedAt: r.CreatedAt, ExpiresAt: r.ExpiresAt,
		DecidedAt: r.DecidedAt, MachineID: r.MachineID,
	}
	if r.IP.IsValid() {
		ip := r.IP.String()
		e.IP = &ip
	}
	return e
}

// ReportItem is one entry of a drift summary.
type ReportItem struct {
	Target  string `json:"target" maxLength:"64"`
	Kind    string `json:"kind" maxLength:"64"`
	Path    string `json:"path" maxLength:"1024" doc:"Shortened to ~/…"`
	KeyPath string `json:"key_path,omitempty" maxLength:"512"`
	Message string `json:"message,omitempty" maxLength:"1024"`
}

// DoctorReport is the drift summary of a sync.
type DoctorReport struct {
	Drift            []ReportItem `json:"drift" nullable:"false" doc:"Local edits kept"`
	Conflicts        []ReportItem `json:"conflicts" nullable:"false" doc:"Local edits backed up and replaced"`
	Skipped          []ReportItem `json:"skipped" nullable:"false" doc:"Existing files not adopted (needs confirmation)"`
	Errors           []ReportItem `json:"errors" nullable:"false"`
	PlainTextSecrets *int         `json:"plain_text_secrets" doc:"Plain-text secrets doctor found in agent config files (a count only); null when the latest report didn't check (a sync)"`
}

// doctorInput is the drift summary a machine sends; every list may be left out or null.
type doctorInput struct {
	Drift            []ReportItem `json:"drift,omitempty" maxItems:"200" doc:"Local edits kept"`
	Conflicts        []ReportItem `json:"conflicts,omitempty" maxItems:"200" doc:"Local edits backed up and replaced"`
	Skipped          []ReportItem `json:"skipped,omitempty" maxItems:"200" doc:"Existing files not adopted (needs confirmation)"`
	Errors           []ReportItem `json:"errors,omitempty" maxItems:"200"`
	PlainTextSecrets *int         `json:"plain_text_secrets,omitempty" minimum:"0" maximum:"1000000" doc:"Plain-text secrets doctor found in agent config files (a count only; never locations or values)"`
}

// MachineInfo is an enrolled machine.
type MachineInfo struct {
	ID                  uuid.UUID     `json:"id"`
	Label               string        `json:"label"`
	Hostname            string        `json:"hostname"`
	Platform            string        `json:"platform"`
	Profile             *string       `json:"profile" doc:"Slug of the machine's profile; null only for a revoked machine whose profile was deleted"`
	Status              string        `json:"status" enum:"active,revoked"`
	Fingerprint         string        `json:"fingerprint"`
	CLIVersion          string        `json:"cli_version" doc:"From the latest report"`
	EnrolledIP          *string       `json:"enrolled_ip"`
	ApprovedAt          time.Time     `json:"approved_at"`
	RevokedAt           *time.Time    `json:"revoked_at"`
	RevokeReason        *string       `json:"revoke_reason" enum:"user,inactive,unenrolled"`
	RevokeNote          string        `json:"revoke_note"`
	LastSeenAt          time.Time     `json:"last_seen_at" doc:"Accurate to a few minutes"`
	LastReportAt        *time.Time    `json:"last_report_at"`
	LastAppliedRevision *int64        `json:"last_applied_revision"`
	Doctor              *DoctorReport `json:"doctor" doc:"Drift summary of the latest report"`
	LocalSkills         []string      `json:"local_skills" nullable:"false" doc:"Unmanaged skills found on the machine (latest report)"`
	VaultRequestedAt    *time.Time    `json:"vault_requested_at"`
	VaultGeneration     *int32        `json:"vault_generation"`
	CreatedAt           time.Time     `json:"created_at"`
}

func reportItemsOf(items []machines.ReportItem) []ReportItem {
	out := make([]ReportItem, len(items))
	for i, it := range items {
		out[i] = ReportItem(it)
	}
	return out
}

func machineInfoOf(m machines.Machine) MachineInfo {
	out := MachineInfo{
		ID: m.ID, Label: m.Label, Hostname: m.Hostname, Platform: m.Platform, Status: m.Status,
		Fingerprint: m.Fingerprint, CLIVersion: m.CLIVersion, ApprovedAt: m.ApprovedAt, RevokedAt: m.RevokedAt,
		RevokeNote: m.RevokeNote, LastSeenAt: m.LastSeenAt, LastReportAt: m.LastReportAt,
		LastAppliedRevision: m.LastAppliedRevision, LocalSkills: []string{}, VaultRequestedAt: m.VaultRequestedAt,
		VaultGeneration: m.VaultGeneration, CreatedAt: m.CreatedAt,
	}
	if m.Profile != "" {
		p := m.Profile
		out.Profile = &p
	}
	if m.EnrolledIP.IsValid() {
		ip := m.EnrolledIP.String()
		out.EnrolledIP = &ip
	}
	if m.RevokeReason != "" {
		r := m.RevokeReason
		out.RevokeReason = &r
	}
	if d := m.LastDoctor; d != nil {
		out.Doctor = &DoctorReport{
			Drift: reportItemsOf(d.Drift), Conflicts: reportItemsOf(d.Conflicts),
			Skipped: reportItemsOf(d.Skipped), Errors: reportItemsOf(d.Errors),
			PlainTextSecrets: d.PlainTextSecrets,
		}
		if d.LocalSkills != nil {
			out.LocalSkills = d.LocalSkills
		}
	}
	return out
}

func (h machineHandlers) fail(ctx context.Context, err error) error { return fail(ctx, h.logger, err) }

func (h machineHandlers) register(api huma.API) {
	enroll := []string{"Enrollment"}
	huma.Register(api, withAccess(huma.Operation{
		OperationID: "enroll",
		Method:      http.MethodPost,
		Path:        "/enroll",
		Summary:     "Start enrolling a machine (CLI)",
		Description: "Device authorization (RFC 8628 style). Returns a device code for polling and a user code the person approves in the console within 10 minutes. Rate-limited per client network.",
		Tags:        enroll,
		Errors:      []int{http.StatusUnprocessableEntity, http.StatusTooManyRequests},
	}, AccessPublic), h.enroll)
	huma.Register(api, withAccess(huma.Operation{
		OperationID: "enroll-poll",
		Method:      http.MethodPost,
		Path:        "/enroll/poll",
		Summary:     "Poll an enrollment (CLI)",
		Description: "428 authorization_pending: keep polling. 429 slow_down: poll 5 s less often. 410 expired_token. 403 access_denied. 400 invalid_grant: unknown or already used device code. The first poll after approval returns the machine token, only once.",
		Tags:        enroll,
		Errors: []int{http.StatusBadRequest, http.StatusForbidden, http.StatusGone, http.StatusPreconditionRequired,
			http.StatusTooManyRequests},
	}, AccessPublic), h.poll)
	huma.Register(api, withAccess(huma.Operation{
		OperationID: "claim-enrollment",
		Method:      http.MethodPost,
		Path:        "/enrollments/claim",
		Summary:     "Find an enrollment request by its user code",
		Description: "Binds the pending request with this user code to the caller, who alone may then see, approve or deny it. A wrong, expired or someone else's code is 404. Rate-limited per user and per client network.",
		Tags:        enroll,
		Errors:      []int{http.StatusNotFound, http.StatusTooManyRequests},
	}, AccessUser), h.claim)
	huma.Register(api, withAccess(huma.Operation{
		OperationID: "list-enrollments",
		Method:      http.MethodGet,
		Path:        "/enrollments",
		Summary:     "List your enrollment requests that wait for a decision",
		Tags:        enroll,
	}, AccessUser), h.listEnrollments)
	huma.Register(api, withAccess(huma.Operation{
		OperationID: "get-enrollment",
		Method:      http.MethodGet,
		Path:        "/enrollments/{id}",
		Summary:     "Get one of your enrollment requests",
		Tags:        enroll,
		Errors:      []int{http.StatusNotFound},
	}, AccessUser), h.getEnrollment)
	huma.Register(api, withAccess(huma.Operation{
		OperationID: "approve-enrollment",
		Method:      http.MethodPost,
		Path:        "/enrollments/{id}/approve",
		Summary:     "Approve an enrollment request",
		Description: "Needs TOTP step-up (403 step_up_required). The machine is created on the chosen profile, one of yours, when the CLI next polls.",
		Tags:        enroll,
		Errors:      []int{http.StatusForbidden, http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity},
	}, AccessUser), h.approve)
	huma.Register(api, withAccess(huma.Operation{
		OperationID: "deny-enrollment",
		Method:      http.MethodPost,
		Path:        "/enrollments/{id}/deny",
		Summary:     "Deny an enrollment request",
		Tags:        enroll,
		Errors:      []int{http.StatusNotFound, http.StatusConflict},
	}, AccessUser), h.deny)

	tags := []string{"Machines"}
	huma.Register(api, withAccess(huma.Operation{
		OperationID: "list-machines",
		Method:      http.MethodGet,
		Path:        "/machines",
		Summary:     "List your machines",
		Description: "Active machines first, then revoked ones; newest first.",
		Tags:        tags,
	}, AccessUser), h.listMachines)
	huma.Register(api, withAccess(huma.Operation{
		OperationID: "get-machine-self",
		Method:      http.MethodGet,
		Path:        "/machines/me",
		Summary:     "The calling machine (machine token)",
		Tags:        tags,
	}, AccessMachine), h.me)
	huma.Register(api, withAccess(huma.Operation{
		OperationID: "get-machine-manifest",
		Method:      http.MethodGet,
		Path:        "/machines/me/manifest",
		Summary:     "The calling machine's manifest (machine token)",
		Description: "The resolved manifest of the machine's profile. The ETag is the profile revision; If-None-Match with it answers 304.",
		Tags:        tags,
	}, AccessMachine), h.manifest)
	huma.Register(api, withAccess(huma.Operation{
		OperationID:   "report-machine-sync",
		Method:        http.MethodPost,
		Path:          "/machines/me/report",
		Summary:       "Report a sync (machine token)",
		Description:   "Stores the applied revision, CLI version and drift summary on the machine. `quiver doctor` sends the same report with its checks; `doctor.plain_text_secrets` is how many plain-text secrets it found in agent config files (a count only, never locations or values; null from a sync). At most 200 items per list and 500 local skills.",
		Tags:          tags,
		DefaultStatus: http.StatusNoContent,
		MaxBodyBytes:  maxReportBodyBytes,
		Errors:        []int{http.StatusUnprocessableEntity, http.StatusRequestEntityTooLarge},
	}, AccessMachine), h.report)
	huma.Register(api, withAccess(huma.Operation{
		OperationID:   "revoke-machine-self",
		Method:        http.MethodDelete,
		Path:          "/machines/me",
		Summary:       "Revoke the calling machine (machine token)",
		Description:   "`quiver unenroll` calls this before it deletes its credentials. The machine's token stops working at once (later requests answer 401 machine_revoked), as if revoked in the console; the event `machine.revoked` has reason `unenrolled`. No step-up: only the machine's own token can do this, and only to itself.",
		Tags:          tags,
		DefaultStatus: http.StatusNoContent,
	}, AccessMachine), h.revokeSelf)
	huma.Register(api, withAccess(huma.Operation{
		OperationID: "get-machine",
		Method:      http.MethodGet,
		Path:        "/machines/{id}",
		Summary:     "Get one of your machines",
		Tags:        tags,
		Errors:      []int{http.StatusNotFound},
	}, AccessUser), h.getMachine)
	huma.Register(api, withAccess(huma.Operation{
		OperationID: "update-machine",
		Method:      http.MethodPatch,
		Path:        "/machines/{id}",
		Summary:     "Rename a machine or move it to another profile",
		Description: "A signed-in user may rename any of their machines or move it to another of their profiles. A machine grant's access token (qv_pat_…) may only move the machine that asked for the grant to the profile the grant names.",
		Tags:        tags,
		Errors:      []int{http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity},
	}, AccessUserOrToken), h.updateMachine)
	huma.Register(api, withAccess(huma.Operation{
		OperationID: "revoke-machine",
		Method:      http.MethodPost,
		Path:        "/machines/{id}/revoke",
		Summary:     "Revoke a machine",
		Description: "Needs TOTP step-up (403 step_up_required). The machine's token stops working at once. Revoking a revoked machine changes nothing.",
		Tags:        tags,
		Errors:      []int{http.StatusForbidden, http.StatusNotFound},
	}, AccessUser), h.revoke)
	h.registerGrants(api)
}

func (h machineHandlers) userActor(ctx context.Context) (actor.Actor, error) {
	return requireActor(ctx)
}

// --- enrollment (CLI) ---

type enrollInput struct {
	Body struct {
		PublicKey string `json:"public_key" maxLength:"64" doc:"Standard base64 of the machine's raw 32-byte X25519 public key"`
		Platform  string `json:"platform" maxLength:"64" example:"darwin/arm64"`
		Hostname  string `json:"hostname" maxLength:"253"`
		Label     string `json:"label,omitempty" maxLength:"64" doc:"Suggested name for the machine"`
		Profile   string `json:"profile,omitempty" maxLength:"64" doc:"Suggested profile slug; the approver confirms or changes it"`
	}
}

type enrollOutput struct {
	Body EnrollStarted
}

func (h machineHandlers) enroll(ctx context.Context, in *enrollInput) (*enrollOutput, error) {
	req := requestFrom(ctx)
	if err := h.limits.enrollFrom(req.client.IP); err != nil {
		return nil, h.fail(ctx, err)
	}
	started, err := h.svc.RequestEnrollment(ctx, machines.EnrollInput{
		PublicKey: in.Body.PublicKey, Platform: in.Body.Platform, Hostname: in.Body.Hostname,
		Label: in.Body.Label, Profile: in.Body.Profile,
	}, machines.Client{IP: req.client.IP, UserAgent: req.client.UserAgent})
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	page := *h.publicURL
	page.Path, page.RawQuery, page.Fragment = DevicePage, "", ""
	complete := page
	complete.RawQuery = url.Values{"code": {started.UserCode}}.Encode()
	return &enrollOutput{Body: EnrollStarted{
		DeviceCode: started.DeviceCode, UserCode: started.UserCode, VerificationURI: page.String(),
		VerificationURIComplete: complete.String(), ExpiresIn: int(started.ExpiresIn / time.Second),
		Interval: int(started.Interval / time.Second),
	}}, nil
}

type pollInput struct {
	Body struct {
		DeviceCode string `json:"device_code" maxLength:"100"`
	}
}

type pollOutput struct {
	Body MachineToken
}

func (h machineHandlers) poll(ctx context.Context, in *pollInput) (*pollOutput, error) {
	if err := h.limits.pollFrom(requestFrom(ctx).client.IP); err != nil {
		return nil, h.fail(ctx, err)
	}
	enrolled, err := h.svc.Poll(ctx, in.Body.DeviceCode)
	if err != nil {
		return nil, h.pollProblem(ctx, err)
	}
	return &pollOutput{Body: MachineToken{MachineID: enrolled.MachineID, Token: enrolled.Token, Account: accountOf(enrolled.Account)}}, nil
}

// pollProblem gives each poll outcome its status (docs/05-cli-and-sync.md#enrollment).
func (h machineHandlers) pollProblem(ctx context.Context, err error) error {
	if sd, ok := errors.AsType[*machines.SlowDownError](err); ok {
		p := newProblem(ctx, http.StatusTooManyRequests, machines.CodeSlowDown, sd.Error())
		return huma.ErrorWithHeaders(p, http.Header{"Retry-After": {strconv.Itoa(int(sd.Interval / time.Second))}})
	}
	e, ok := apperr.As(err)
	if !ok {
		return h.fail(ctx, err)
	}
	switch e.Code {
	case machines.CodeAuthorizationPending:
		return newProblem(ctx, http.StatusPreconditionRequired, e.Code, e.Message)
	case machines.CodeExpiredToken:
		return newProblem(ctx, http.StatusGone, e.Code, e.Message)
	case machines.CodeAccessDenied:
		return newProblem(ctx, http.StatusForbidden, e.Code, e.Message)
	case machines.CodeInvalidGrant:
		return newProblem(ctx, http.StatusBadRequest, e.Code, e.Message)
	}
	return h.fail(ctx, err)
}

// --- enrollment (console) ---

type claimInput struct {
	Body struct {
		UserCode string `json:"user_code" maxLength:"32" example:"KXQM-BTRD" doc:"The code the CLI shows; case, spaces and dashes don't matter"`
	}
}

type enrollmentRequestOutput struct {
	Body struct {
		Enrollment Enrollment `json:"enrollment"`
	}
}

func enrollmentAnswer(r machines.Request) *enrollmentRequestOutput {
	out := &enrollmentRequestOutput{}
	out.Body.Enrollment = enrollmentOf(r)
	return out
}

func (h machineHandlers) claim(ctx context.Context, in *claimInput) (*enrollmentRequestOutput, error) {
	a, err := h.userActor(ctx)
	if err != nil {
		return nil, err
	}
	if err := h.limits.claimFrom(requestFrom(ctx).client.IP); err != nil {
		return nil, h.fail(ctx, err)
	}
	if err := h.limits.claimBy(a.ID.String()); err != nil {
		return nil, h.fail(ctx, err)
	}
	r, err := h.svc.Claim(ctx, a, in.Body.UserCode)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	return enrollmentAnswer(r), nil
}

type listEnrollmentsOutput struct {
	Body struct {
		Enrollments []Enrollment `json:"enrollments" nullable:"false"`
	}
}

func (h machineHandlers) listEnrollments(ctx context.Context, _ *struct{}) (*listEnrollmentsOutput, error) {
	a, err := h.userActor(ctx)
	if err != nil {
		return nil, err
	}
	rs, err := h.svc.ListPending(ctx, a)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	out := &listEnrollmentsOutput{}
	out.Body.Enrollments = make([]Enrollment, len(rs))
	for i, r := range rs {
		out.Body.Enrollments[i] = enrollmentOf(r)
	}
	return out, nil
}

type idInput struct {
	ID uuid.UUID `path:"id"`
}

func (h machineHandlers) getEnrollment(ctx context.Context, in *idInput) (*enrollmentRequestOutput, error) {
	a, err := h.userActor(ctx)
	if err != nil {
		return nil, err
	}
	r, err := h.svc.GetRequest(ctx, a, in.ID)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	return enrollmentAnswer(r), nil
}

type approveInput struct {
	ID   uuid.UUID `path:"id"`
	Body struct {
		Profile string `json:"profile" maxLength:"64" doc:"Slug of one of your profiles"`
		Label   string `json:"label,omitempty" maxLength:"64" doc:"Name for the machine; default: the requested label, or the hostname"`
	}
}

func (h machineHandlers) approve(ctx context.Context, in *approveInput) (*enrollmentRequestOutput, error) {
	a, err := h.userActor(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireStepUp(ctx, h.auth); err != nil {
		return nil, h.fail(ctx, err)
	}
	r, err := h.svc.Approve(ctx, a, in.ID, machines.ApproveInput{Label: in.Body.Label, Profile: in.Body.Profile})
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	return enrollmentAnswer(r), nil
}

func (h machineHandlers) deny(ctx context.Context, in *idInput) (*enrollmentRequestOutput, error) {
	a, err := h.userActor(ctx)
	if err != nil {
		return nil, err
	}
	r, err := h.svc.Deny(ctx, a, in.ID)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	return enrollmentAnswer(r), nil
}

// --- machines (console) ---

type listMachinesOutput struct {
	Body struct {
		Machines []MachineInfo `json:"machines" nullable:"false"`
	}
}

func (h machineHandlers) listMachines(ctx context.Context, _ *struct{}) (*listMachinesOutput, error) {
	a, err := h.userActor(ctx)
	if err != nil {
		return nil, err
	}
	ms, err := h.svc.List(ctx, a)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	out := &listMachinesOutput{}
	out.Body.Machines = make([]MachineInfo, len(ms))
	for i, m := range ms {
		out.Body.Machines[i] = machineInfoOf(m)
	}
	return out, nil
}

type machineOutput struct {
	Body struct {
		Machine MachineInfo `json:"machine"`
	}
}

func machineAnswer(m machines.Machine) *machineOutput {
	out := &machineOutput{}
	out.Body.Machine = machineInfoOf(m)
	return out
}

func (h machineHandlers) getMachine(ctx context.Context, in *idInput) (*machineOutput, error) {
	a, err := h.userActor(ctx)
	if err != nil {
		return nil, err
	}
	m, err := h.svc.Get(ctx, a, in.ID)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	return machineAnswer(m), nil
}

type updateMachineInput struct {
	ID   uuid.UUID `path:"id"`
	Body struct {
		Label   *string `json:"label,omitempty" maxLength:"64" doc:"New name"`
		Profile *string `json:"profile,omitempty" maxLength:"64" doc:"Slug of another of your profiles"`
	}
}

func (h machineHandlers) updateMachine(ctx context.Context, in *updateMachineInput) (*machineOutput, error) {
	a, err := h.userActor(ctx)
	if err != nil {
		return nil, err
	}
	m, err := h.svc.Update(ctx, a, in.ID, machines.UpdateInput{Label: in.Body.Label, Profile: in.Body.Profile})
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	return machineAnswer(m), nil
}

type revokeInput struct {
	ID   uuid.UUID `path:"id"`
	Body *struct {
		Reason string `json:"reason,omitempty" maxLength:"200" doc:"Why, for the audit log (e.g. lost, sold)"`
	}
}

func (h machineHandlers) revoke(ctx context.Context, in *revokeInput) (*machineOutput, error) {
	a, err := h.userActor(ctx)
	if err != nil {
		return nil, err
	}
	if err := requireStepUp(ctx, h.auth); err != nil {
		return nil, h.fail(ctx, err)
	}
	reason := ""
	if in.Body != nil {
		reason = in.Body.Reason
	}
	m, err := h.svc.Revoke(ctx, a, in.ID, reason)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	return machineAnswer(m), nil
}

// --- machine endpoints (machine token) ---

type machineSelfOutput struct {
	Body struct {
		Machine MachineInfo    `json:"machine"`
		Account MachineAccount `json:"account" doc:"The account the machine belongs to"`
	}
}

func (h machineHandlers) me(ctx context.Context, _ *struct{}) (*machineSelfOutput, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	m, err := h.svc.Me(ctx, a)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	acct, err := h.svc.Account(ctx, a)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	out := &machineSelfOutput{}
	out.Body.Machine, out.Body.Account = machineInfoOf(m), accountOf(acct)
	return out, nil
}

type manifestInput struct {
	IfNoneMatch string `header:"If-None-Match" doc:"The ETag of the manifest the machine has; a match answers 304"`
}

type manifestOutput struct {
	Status int
	ETag   string `header:"ETag" doc:"The profile revision, quoted"`
	Body   *manifest.Manifest
}

func revisionETag(rev int64) string { return `"` + strconv.FormatInt(rev, 10) + `"` }

func (h machineHandlers) manifest(ctx context.Context, in *manifestInput) (*manifestOutput, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	if in.IfNoneMatch != "" {
		rev, err := h.library.MachineManifestRevision(ctx, a)
		if err != nil {
			return nil, h.fail(ctx, err)
		}
		if etag := revisionETag(rev); etagMatches(in.IfNoneMatch, etag) {
			return &manifestOutput{Status: http.StatusNotModified, ETag: etag}, nil
		}
	}
	m, err := h.library.MachineManifest(ctx, a)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	return &manifestOutput{Status: http.StatusOK, ETag: revisionETag(m.Revision), Body: &m}, nil
}

type reportInput struct {
	Body struct {
		AppliedRevision int64       `json:"applied_revision" minimum:"0"`
		CLIVersion      string      `json:"cli_version" maxLength:"64"`
		Doctor          doctorInput `json:"doctor" required:"false"`
		LocalSkills     []string    `json:"local_skills" maxItems:"500" required:"false" doc:"Unmanaged skills found on the machine"`
	}
}

func reportItemsIn(items []ReportItem) []machines.ReportItem {
	out := make([]machines.ReportItem, len(items))
	for i, it := range items {
		out[i] = machines.ReportItem(it)
	}
	return out
}

func (h machineHandlers) report(ctx context.Context, in *reportInput) (*struct{}, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	d := in.Body.Doctor
	if err := h.svc.Report(ctx, a, machines.ReportInput{
		AppliedRevision: in.Body.AppliedRevision,
		CLIVersion:      in.Body.CLIVersion,
		Doctor: machines.DoctorSummary{
			Drift: reportItemsIn(d.Drift), Conflicts: reportItemsIn(d.Conflicts), Skipped: reportItemsIn(d.Skipped),
			Errors: reportItemsIn(d.Errors), LocalSkills: in.Body.LocalSkills, PlainTextSecrets: d.PlainTextSecrets,
		},
	}); err != nil {
		return nil, h.fail(ctx, err)
	}
	return nil, nil
}

func (h machineHandlers) revokeSelf(ctx context.Context, _ *struct{}) (*struct{}, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	if err := h.svc.RevokeSelf(ctx, a); err != nil {
		return nil, h.fail(ctx, err)
	}
	return nil, nil
}
