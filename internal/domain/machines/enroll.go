package machines

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"time"
	"uuid"

	"github.com/zeyrie/gokit/secret"

	"github.com/zeyrie/quiver/internal/actor"
	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/events"
	"github.com/zeyrie/quiver/internal/store"
	"github.com/zeyrie/quiver/internal/store/db"
	"github.com/zeyrie/quiver/internal/vault"
)

// EnrollInput is what the CLI sends to start enrolling.
type EnrollInput struct {
	PublicKey string // standard base64 of the raw X25519 public key
	Platform  string
	Hostname  string
	Label     string
	Profile   string // the profile the CLI suggests; the approver confirms or changes it
}

// Started is a new enrollment request with its two codes. Both are shown once and never stored in plain text.
type Started struct {
	ID         uuid.UUID
	DeviceCode string // the CLI's secret for polling
	UserCode   string // XXXX-XXXX, for the person
	ExpiresIn  time.Duration
	Interval   time.Duration
}

// maxCodeAttempts bounds retries when a new user code collides with a pending one (practically never).
const maxCodeAttempts = 5

// RequestEnrollment starts the device flow for an anonymous CLI. Rate limiting is the caller's job.
func (s *Service) RequestEnrollment(ctx context.Context, in EnrollInput, client Client) (Started, error) {
	key, err := parsePublicKey(in.PublicKey)
	if err != nil {
		return Started{}, err
	}
	platform, err := normalizePlatform(in.Platform)
	if err != nil {
		return Started{}, err
	}
	hostname, err := validText("hostname", in.Hostname, maxHostname, true)
	if err != nil {
		return Started{}, err
	}
	label, err := validText("label", in.Label, maxLabel, false)
	if err != nil {
		return Started{}, err
	}
	if err := validateProfileSlug("profile", in.Profile, false); err != nil {
		return Started{}, err
	}
	deviceCode, err := s.secrets.New()
	if err != nil {
		return Started{}, fmt.Errorf("machines: make device code: %w", err)
	}
	var started Started
	err = s.inTx(ctx, func(tx store.Tx) error {
		now := s.now()
		for range maxCodeAttempts {
			userCode, err := newUserCode(s.o.Random)
			if err != nil {
				return err
			}
			row, err := tx.Queries().InsertEnrollmentRequest(ctx, db.InsertEnrollmentRequestParams{
				ID: s.o.IDs.New(), DeviceCodeHash: secret.Hash(deviceCode), UserCodeHash: hashUserCode(userCode),
				PublicKey: key, Hostname: hostname, Platform: platform, RequestedLabel: label,
				RequestedProfile: in.Profile, RequestedIp: client.storedIP(), UserAgent: client.storedUserAgent(),
				PollInterval: seconds(PollInterval), ExpiresAt: now.Add(EnrollmentLifetime), Now: now,
			})
			if noRows(err) {
				continue // the user code is taken by a pending request
			}
			if err != nil {
				return apperr.Internal(fmt.Errorf("machines: insert enrollment request: %w", err))
			}
			started = Started{ID: row.ID, DeviceCode: deviceCode, UserCode: FormatUserCode(userCode),
				ExpiresIn: EnrollmentLifetime, Interval: PollInterval}
			return s.emit(ctx, tx, uuid.UUID{}, events.System, EventEnrollmentRequested, subjectEnrollment, row.ID,
				requestData(row))
		}
		return apperr.Internal(errors.New("machines: no free user code after several attempts"))
	})
	if err != nil {
		return Started{}, err
	}
	return started, nil
}

// requestData is what events say about a request: never its codes.
func requestData(r db.EnrollmentRequest) map[string]any {
	d := map[string]any{
		"hostname":          r.Hostname,
		"platform":          r.Platform,
		"requested_label":   r.RequestedLabel,
		"requested_profile": r.RequestedProfile,
		"fingerprint":       vault.Fingerprint(r.PublicKey),
	}
	if r.RequestedIp != nil {
		d["ip"] = r.RequestedIp.String()
	}
	return d
}

func seconds(d time.Duration) int32 { return int32(d / time.Second) } //nolint:gosec // small constants

// Poll outcomes other than success. The API turns each into its RFC 8628 answer.
var (
	ErrPending      = &apperr.Error{Kind: apperr.KindConflict, Code: CodeAuthorizationPending, Message: "the enrollment hasn't been approved yet; keep polling"}
	ErrExpired      = &apperr.Error{Kind: apperr.KindConflict, Code: CodeExpiredToken, Message: "the enrollment request expired; run quiver enroll again"}
	ErrDenied       = &apperr.Error{Kind: apperr.KindForbidden, Code: CodeAccessDenied, Message: "the enrollment request was denied"}
	ErrInvalidGrant = &apperr.Error{Kind: apperr.KindInvalid, Code: CodeInvalidGrant, Message: "unknown or already used device code"}
)

// SlowDownError asks the CLI to poll less often; Interval is the new interval.
type SlowDownError struct{ Interval time.Duration }

func (e *SlowDownError) Error() string {
	return "polling too fast; wait " + e.Interval.String() + " between polls"
}

// Enrolled is a machine that just got its token. The token is returned only this once.
type Enrolled struct {
	MachineID uuid.UUID
	Token     string
	Account   Account // whose machine it now is
}

// Poll is the CLI asking whether its request was approved. The first poll after approval creates the machine
// and returns its token; the device code is then used up and every later poll is ErrInvalidGrant, exactly like
// an unknown code.
func (s *Service) Poll(ctx context.Context, deviceCode string) (Enrolled, error) {
	if !devicePattern.MatchString(deviceCode) {
		return Enrolled{}, ErrInvalidGrant
	}
	var out Enrolled
	var outcome error
	err := s.inTx(ctx, func(tx store.Tx) error {
		q := tx.Queries()
		now := s.now()
		// Lock order: profile, then request, as DeleteProfile does (it locks the profile, and deleting it updates
		// approved requests). So an approved request's profile gets a key-share lock first: a delete then either
		// waits for this machine and answers profile_in_use, or finishes first and the request is denied below.
		peek, err := q.GetEnrollmentByDeviceCode(ctx, secret.Hash(deviceCode))
		if err != nil && !noRows(err) {
			return apperr.Internal(fmt.Errorf("machines: find enrollment request: %w", err))
		}
		var lockedProfile *uuid.UUID
		if err == nil && peek.Status == "approved" && peek.ClaimedBy != nil && peek.ApprovedProfileID != nil {
			id, err := q.KeyShareProfileByID(ctx, db.KeyShareProfileByIDParams{OwnerID: *peek.ClaimedBy, ID: *peek.ApprovedProfileID})
			switch {
			case err == nil:
				lockedProfile = &id
			case !noRows(err):
				return apperr.Internal(err)
			}
		}
		req, err := q.LockEnrollmentByDeviceCode(ctx, secret.Hash(deviceCode))
		if noRows(err) {
			outcome = ErrInvalidGrant
			return nil
		}
		if err != nil {
			return apperr.Internal(fmt.Errorf("machines: find enrollment request: %w", err))
		}
		switch req.Status {
		case "completed":
			outcome = ErrInvalidGrant
			return nil
		case "expired":
			outcome = ErrExpired
			return nil
		case "denied":
			outcome = ErrDenied
			return nil
		}
		if !now.Before(req.ExpiresAt) {
			outcome = ErrExpired
			return s.expire(ctx, tx, req, now)
		}
		interval := time.Duration(req.PollInterval) * time.Second
		if req.LastPolledAt != nil && now.Sub(*req.LastPolledAt) < interval-pollTolerance {
			interval = min(interval+SlowDownStep, maxPollInterval)
			outcome = &SlowDownError{Interval: interval}
			return q.RecordEnrollmentPoll(ctx, db.RecordEnrollmentPollParams{ID: req.ID, Now: now, PollInterval: seconds(interval)})
		}
		if req.Status == "pending" {
			outcome = ErrPending
			return q.RecordEnrollmentPoll(ctx, db.RecordEnrollmentPollParams{ID: req.ID, Now: now, PollInterval: req.PollInterval})
		}
		// Approved: make the machine and its token.
		if req.ClaimedBy == nil || req.ApprovedLabel == nil {
			return apperr.Internal(errors.New("machines: approved request without approver or label"))
		}
		if req.ApprovedProfileID == nil {
			// The approved profile was deleted before the CLI picked up its token.
			if _, err := q.DenyEnrollment(ctx, db.DenyEnrollmentParams{ID: req.ID, Now: now}); err != nil {
				return apperr.Internal(err)
			}
			outcome = ErrDenied
			data := requestData(req)
			data["reason"] = "profile_deleted"
			return s.emit(ctx, tx, *req.ClaimedBy, events.System, EventEnrollmentDenied, subjectEnrollment, req.ID, data)
		}
		if lockedProfile == nil || *lockedProfile != *req.ApprovedProfileID {
			// Approved between the two reads: the profile isn't locked yet. The CLI polls again shortly.
			outcome = ErrPending
			return nil
		}
		token, err := s.secrets.New()
		if err != nil {
			return fmt.Errorf("machines: make machine token: %w", err)
		}
		token = TokenPrefix + token
		m, err := q.InsertMachine(ctx, db.InsertMachineParams{
			ID: s.o.IDs.New(), OwnerID: *req.ClaimedBy, Label: *req.ApprovedLabel, Hostname: req.Hostname,
			Platform: req.Platform, ProfileID: *req.ApprovedProfileID, PublicKey: req.PublicKey,
			TokenHash: secret.Hash(token), EnrollmentID: req.ID, EnrolledIp: req.RequestedIp,
			ApprovedAt: derefTime(req.DecidedAt, now), Now: now,
		})
		if err != nil {
			return apperr.Internal(fmt.Errorf("machines: insert machine: %w", err))
		}
		if err := q.CompleteEnrollment(ctx, db.CompleteEnrollmentParams{ID: req.ID, MachineID: m.ID, Now: now}); err != nil {
			return apperr.Internal(err)
		}
		data := requestData(req)
		data["enrollment_id"] = req.ID.String()
		data["label"] = m.Label
		if err := s.emit(ctx, tx, m.OwnerID, events.Actor{Type: events.ActorMachine, ID: m.ID}, EventMachineEnrolled,
			subjectMachine, m.ID, data); err != nil {
			return err
		}
		names, err := q.GetAccountNames(ctx, m.OwnerID)
		if err != nil {
			return apperr.Internal(err)
		}
		out = Enrolled{MachineID: m.ID, Token: token, Account: Account{Username: names.Username, DisplayName: names.DisplayName}}
		return nil
	})
	if err != nil {
		return Enrolled{}, err
	}
	if outcome != nil {
		return Enrolled{}, outcome
	}
	return out, nil
}

func derefTime(t *time.Time, fallback time.Time) time.Time {
	if t == nil {
		return fallback
	}
	return *t
}

// expire marks a request expired and records it, once.
func (s *Service) expire(ctx context.Context, tx store.Tx, req db.EnrollmentRequest, now time.Time) error {
	if err := tx.Queries().ExpireEnrollment(ctx, db.ExpireEnrollmentParams{ID: req.ID, Now: now}); err != nil {
		return apperr.Internal(err)
	}
	var owner uuid.UUID
	if req.ClaimedBy != nil {
		owner = *req.ClaimedBy
	}
	return s.emit(ctx, tx, owner, events.System, EventEnrollmentExpired, subjectEnrollment, req.ID, requestData(req))
}

// Request is an enrollment request as its claiming user sees it.
type Request struct {
	ID               uuid.UUID
	Status           string // pending | approved | denied | expired | completed
	Hostname         string
	Platform         string
	RequestedLabel   string
	RequestedProfile string
	IP               netip.Addr // invalid if unknown
	Fingerprint      string
	CreatedAt        time.Time
	ExpiresAt        time.Time
	DecidedAt        *time.Time
	MachineID        *uuid.UUID
}

func requestFromRow(r db.EnrollmentRequest, now time.Time) Request {
	out := Request{
		ID: r.ID, Status: r.Status, Hostname: r.Hostname, Platform: r.Platform, RequestedLabel: r.RequestedLabel,
		RequestedProfile: r.RequestedProfile, Fingerprint: vault.Fingerprint(r.PublicKey), CreatedAt: r.CreatedAt,
		ExpiresAt: r.ExpiresAt, DecidedAt: r.DecidedAt, MachineID: r.MachineID,
	}
	if r.RequestedIp != nil {
		out.IP = *r.RequestedIp
	}
	if (out.Status == "pending" || out.Status == "approved") && !now.Before(r.ExpiresAt) {
		out.Status = "expired"
	}
	return out
}

func errNoPending() error {
	return apperr.NotFound("no enrollment request is waiting with this code; check it, or run quiver enroll again")
}

// Claim finds the pending request with userCode and binds it to the user, who alone may then see, approve or
// deny it. A request another user claimed already looks exactly like a wrong code. Rate limiting is the
// caller's job (the code is short).
func (s *Service) Claim(ctx context.Context, a actor.Actor, userCode string) (Request, error) {
	if err := requireUser(a); err != nil {
		return Request{}, err
	}
	code, ok := normalizeUserCode(userCode)
	if !ok {
		return Request{}, errNoPending()
	}
	var out Request
	err := s.inTx(ctx, func(tx store.Tx) error {
		q := tx.Queries()
		now := s.now()
		req, err := q.LockPendingEnrollmentByUserCode(ctx, db.LockPendingEnrollmentByUserCodeParams{UserCodeHash: hashUserCode(code), Now: now})
		if noRows(err) {
			return errNoPending()
		}
		if err != nil {
			return apperr.Internal(err)
		}
		switch {
		case req.ClaimedBy != nil && *req.ClaimedBy == a.ID:
		case req.ClaimedBy != nil:
			return errNoPending()
		default:
			if req, err = q.ClaimEnrollment(ctx, db.ClaimEnrollmentParams{ID: req.ID, UserID: a.ID, Now: now}); err != nil {
				return apperr.Internal(err)
			}
			if err := s.emit(ctx, tx, a.ID, eventActor(a), EventEnrollmentClaimed, subjectEnrollment, req.ID, requestData(req)); err != nil {
				return err
			}
		}
		out = requestFromRow(req, now)
		return nil
	})
	return out, err
}

// ListPending returns the user's claimed requests that wait for a decision, newest first.
func (s *Service) ListPending(ctx context.Context, a actor.Actor) ([]Request, error) {
	if err := requireUser(a); err != nil {
		return nil, err
	}
	now := s.now()
	rows, err := s.o.Store.Q.ListPendingEnrollments(ctx, db.ListPendingEnrollmentsParams{UserID: a.ID, Now: now})
	if err != nil {
		return nil, apperr.Internal(err)
	}
	out := make([]Request, len(rows))
	for i, r := range rows {
		out[i] = requestFromRow(r, now)
	}
	return out, nil
}

// GetRequest returns one of the user's claimed requests. Anyone else's is not found.
func (s *Service) GetRequest(ctx context.Context, a actor.Actor, id uuid.UUID) (Request, error) {
	if err := requireUser(a); err != nil {
		return Request{}, err
	}
	r, err := s.o.Store.Q.GetClaimedEnrollment(ctx, db.GetClaimedEnrollmentParams{ID: id, UserID: a.ID})
	if noRows(err) {
		return Request{}, apperr.NotFound("no such enrollment request")
	}
	if err != nil {
		return Request{}, apperr.Internal(err)
	}
	return requestFromRow(r, s.now()), nil
}

// ApproveInput is the approver's decision.
type ApproveInput struct {
	Label   string // empty: the requested label, or the hostname
	Profile string // slug of one of the approver's profiles; required
}

// Approve approves one of the user's claimed, pending requests on one of their profiles. The machine is created
// with its token when the CLI next polls. The API layer requires TOTP step-up before calling it.
func (s *Service) Approve(ctx context.Context, a actor.Actor, id uuid.UUID, in ApproveInput) (Request, error) {
	if err := requireUser(a); err != nil {
		return Request{}, err
	}
	if err := validateProfileSlug("profile", in.Profile, true); err != nil {
		return Request{}, err
	}
	label, err := validText("label", in.Label, maxLabel, false)
	if err != nil {
		return Request{}, err
	}
	var out Request
	err = s.inTx(ctx, func(tx store.Tx) error {
		q := tx.Queries()
		now := s.now()
		// The profile first (the order DeleteProfile uses), so it can't disappear before the request points at it.
		profile, err := q.KeyShareProfileBySlug(ctx, db.KeyShareProfileBySlugParams{OwnerID: a.ID, Slug: in.Profile})
		if noRows(err) {
			return apperr.Invalid("profile", "you have no profile with this slug")
		}
		if err != nil {
			return apperr.Internal(err)
		}
		req, err := s.lockDecidable(ctx, tx, a, id, now)
		if err != nil {
			return err
		}
		if label == "" {
			label = req.RequestedLabel
		}
		if label == "" {
			label = cleanText(req.Hostname, maxLabel)
		}
		expires := req.ExpiresAt
		if pickup := now.Add(PickupGrace); expires.Before(pickup) {
			expires = pickup
		}
		req, err = q.ApproveEnrollment(ctx, db.ApproveEnrollmentParams{
			ID: req.ID, Label: label, ProfileID: profile.ID, Now: now, ExpiresAt: expires,
		})
		if err != nil {
			return apperr.Internal(err)
		}
		data := requestData(req)
		data["label"] = label
		data["profile"] = profile.Slug
		if err := s.emit(ctx, tx, a.ID, eventActor(a), EventEnrollmentApproved, subjectEnrollment, req.ID, data); err != nil {
			return err
		}
		out = requestFromRow(req, now)
		return nil
	})
	return out, err
}

// Deny denies one of the user's claimed requests that is still pending.
func (s *Service) Deny(ctx context.Context, a actor.Actor, id uuid.UUID) (Request, error) {
	if err := requireUser(a); err != nil {
		return Request{}, err
	}
	var out Request
	err := s.inTx(ctx, func(tx store.Tx) error {
		now := s.now()
		req, err := s.lockDecidable(ctx, tx, a, id, now)
		if err != nil {
			return err
		}
		if req, err = tx.Queries().DenyEnrollment(ctx, db.DenyEnrollmentParams{ID: req.ID, Now: now}); err != nil {
			return apperr.Internal(err)
		}
		if err := s.emit(ctx, tx, a.ID, eventActor(a), EventEnrollmentDenied, subjectEnrollment, req.ID, requestData(req)); err != nil {
			return err
		}
		out = requestFromRow(req, now)
		return nil
	})
	return out, err
}

// lockDecidable locks one of the user's claimed requests that still waits for a decision.
func (s *Service) lockDecidable(ctx context.Context, tx store.Tx, a actor.Actor, id uuid.UUID, now time.Time) (db.EnrollmentRequest, error) {
	req, err := tx.Queries().LockClaimedEnrollment(ctx, db.LockClaimedEnrollmentParams{ID: id, UserID: a.ID})
	if noRows(err) {
		return db.EnrollmentRequest{}, apperr.NotFound("no such enrollment request")
	}
	if err != nil {
		return db.EnrollmentRequest{}, apperr.Internal(err)
	}
	if req.Status == "pending" && !now.Before(req.ExpiresAt) {
		return db.EnrollmentRequest{}, apperr.Conflict(CodeEnrollmentExpired, "this enrollment request expired; run quiver enroll again on the machine")
	}
	switch req.Status {
	case "pending":
		return req, nil
	case "expired":
		return db.EnrollmentRequest{}, apperr.Conflict(CodeEnrollmentExpired, "this enrollment request expired; run quiver enroll again on the machine")
	default:
		return db.EnrollmentRequest{}, apperr.Conflict("already_decided", "this enrollment request was already "+req.Status)
	}
}
