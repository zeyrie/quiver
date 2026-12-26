package machines

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"time"
	"uuid"

	"github.com/zeyrie/gokit/secret"

	"github.com/zeyrie/quiver/internal/actor"
	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/store"
	"github.com/zeyrie/quiver/internal/store/db"
	"github.com/zeyrie/quiver/internal/vault"
)

// Machine is an enrolled machine, without its token.
type Machine struct {
	ID                  uuid.UUID
	OwnerID             uuid.UUID
	Label               string
	Hostname            string
	Platform            string
	CLIVersion          string
	Profile             string // slug; empty when a revoked machine's profile was deleted
	ProfileID           *uuid.UUID
	Fingerprint         string
	Status              string // active | revoked
	EnrolledIP          netip.Addr
	ApprovedAt          time.Time
	RevokedAt           *time.Time
	RevokeReason        string
	RevokeNote          string
	LastSeenAt          time.Time
	LastReportAt        *time.Time
	LastAppliedRevision *int64
	LastDoctor          *DoctorSummary
	VaultRequestedAt    *time.Time
	VaultGeneration     *int32
	CreatedAt           time.Time
}

func machineFromRow(m db.Machine, profileSlug *string) Machine {
	out := Machine{
		ID: m.ID, OwnerID: m.OwnerID, Label: m.Label, Hostname: m.Hostname, Platform: m.Platform,
		CLIVersion: m.CliVersion, ProfileID: m.ProfileID, Fingerprint: vault.Fingerprint(m.PublicKey), Status: m.Status,
		ApprovedAt: m.ApprovedAt, RevokedAt: m.RevokedAt, RevokeNote: m.RevokeNote, LastSeenAt: m.LastSeenAt,
		LastReportAt: m.LastReportAt, LastAppliedRevision: m.LastAppliedRevision,
		VaultRequestedAt: m.VaultRequestedAt, VaultGeneration: m.VaultGeneration, CreatedAt: m.CreatedAt,
	}
	if profileSlug != nil {
		out.Profile = *profileSlug
	}
	if m.RevokeReason != nil {
		out.RevokeReason = *m.RevokeReason
	}
	if m.EnrolledIp != nil {
		out.EnrolledIP = *m.EnrolledIp
	}
	if len(m.LastDoctor) > 0 {
		var d DoctorSummary
		if json.Unmarshal(m.LastDoctor, &d) == nil {
			out.LastDoctor = &d
		}
	}
	return out
}

func errRevoked() error {
	return &apperr.Error{Kind: apperr.KindUnauthorized, Code: CodeMachineRevoked,
		Message: "this machine's token is revoked or unknown; enroll the machine again"}
}

// AuthenticateMachine returns the actor of the machine a token belongs to. A token that isn't a machine token
// at all is unauthorized; one that has the shape but is revoked or unknown is machine_revoked (the same answer
// for both, so tokens can't be probed). Use is recorded at most every few minutes.
func (s *Service) AuthenticateMachine(ctx context.Context, token string) (actor.Actor, error) {
	if !LooksLikeMachineToken(token) {
		return actor.Actor{}, apperr.Unauthorized("this isn't a machine token")
	}
	m, err := s.o.Store.Q.GetMachineByTokenHash(ctx, secret.Hash(token))
	if noRows(err) {
		return actor.Actor{}, errRevoked()
	}
	if err != nil {
		return actor.Actor{}, apperr.Internal(fmt.Errorf("machines: authenticate: %w", err))
	}
	if m.Status != "active" {
		return actor.Actor{}, errRevoked()
	}
	now := s.now()
	if now.Sub(m.LastSeenAt) >= touchEvery {
		// The token is valid either way; a failed write only loses a timestamp.
		_ = s.o.Store.Q.TouchMachine(ctx, db.TouchMachineParams{ID: m.ID, Now: now, SeenBefore: now.Add(-touchEvery)})
	}
	return actor.Actor{Kind: actor.Machine, ID: m.ID, OwnerID: m.OwnerID}, nil
}

// Me returns the calling machine itself.
func (s *Service) Me(ctx context.Context, a actor.Actor) (Machine, error) {
	if err := requireMachine(a); err != nil {
		return Machine{}, err
	}
	return s.get(ctx, a.OwnerID, a.ID)
}

// Account names the user a machine belongs to, so the CLI can say which account it joined.
type Account struct {
	Username    string
	DisplayName string
}

// Account returns the calling machine's account.
func (s *Service) Account(ctx context.Context, a actor.Actor) (Account, error) {
	if err := requireMachine(a); err != nil {
		return Account{}, err
	}
	row, err := s.o.Store.Q.GetAccountNames(ctx, a.OwnerID)
	if err != nil {
		return Account{}, apperr.Internal(err)
	}
	return Account{Username: row.Username, DisplayName: row.DisplayName}, nil
}

func (s *Service) get(ctx context.Context, owner, id uuid.UUID) (Machine, error) {
	row, err := s.o.Store.Q.GetMachine(ctx, db.GetMachineParams{OwnerID: owner, ID: id})
	if noRows(err) {
		return Machine{}, apperr.NotFound("no such machine")
	}
	if err != nil {
		return Machine{}, apperr.Internal(err)
	}
	return machineFromRow(row.Machine, row.ProfileSlug), nil
}

// List returns the user's machines: active ones first, newest first.
func (s *Service) List(ctx context.Context, a actor.Actor) ([]Machine, error) {
	if err := requireUser(a); err != nil {
		return nil, err
	}
	rows, err := s.o.Store.Q.ListMachines(ctx, a.ID)
	if err != nil {
		return nil, apperr.Internal(err)
	}
	out := make([]Machine, len(rows))
	for i, r := range rows {
		out[i] = machineFromRow(r.Machine, r.ProfileSlug)
	}
	return out, nil
}

// Get returns one of the user's machines. Another user's is not found.
func (s *Service) Get(ctx context.Context, a actor.Actor, id uuid.UUID) (Machine, error) {
	if err := requireUser(a); err != nil {
		return Machine{}, err
	}
	return s.get(ctx, a.ID, id)
}

// UpdateInput changes a machine; nil fields stay.
type UpdateInput struct {
	Label   *string
	Profile *string // slug of one of the user's profiles; active machines only
}

// Update renames a machine or moves it to another profile. Besides the signed-in user, a grant token
// (grants.go) may move the machine that asked for it to the profile its grant names, and do nothing else.
func (s *Service) Update(ctx context.Context, a actor.Actor, id uuid.UUID, in UpdateInput) (Machine, error) {
	if a.Kind == actor.Token {
		if a.OwnerID == (uuid.UUID{}) || a.ID == (uuid.UUID{}) {
			return Machine{}, apperr.Unauthorized("sign in first")
		}
		if in.Label != nil {
			return Machine{}, apperr.Forbidden("", "an access token can't rename machines")
		}
		if !slices.Contains(a.Scopes, GrantScope) || a.GrantProfile == "" {
			return Machine{}, apperr.Forbidden("", "only a machine grant's token may move a machine")
		}
	} else if err := requireUser(a); err != nil {
		return Machine{}, err
	}
	owner := a.OwnerID
	var label string
	if in.Label != nil {
		var err error
		if label, err = validText("label", *in.Label, maxLabel, true); err != nil {
			return Machine{}, err
		}
	}
	if in.Profile != nil {
		if err := validateProfileSlug("profile", *in.Profile, true); err != nil {
			return Machine{}, err
		}
	}
	err := s.inTx(ctx, func(tx store.Tx) error {
		q := tx.Queries()
		now := s.now()
		if a.Kind == actor.Token {
			if err := s.grantForMove(ctx, q, a, id, in.Profile); err != nil {
				return err
			}
		}
		var profile db.Profile
		if in.Profile != nil {
			// The profile before the machine, like DeleteProfile, so it can't vanish under the machine.
			var err error
			profile, err = q.KeyShareProfileBySlug(ctx, db.KeyShareProfileBySlugParams{OwnerID: owner, Slug: *in.Profile})
			if noRows(err) {
				return apperr.Invalid("profile", "you have no profile with this slug")
			}
			if err != nil {
				return apperr.Internal(err)
			}
			if a.Kind == actor.Token && (profile.CreatedByMachine == nil || *profile.CreatedByMachine != id) {
				// Only to a profile a grant of this machine created (grantForMove has checked id is its machine).
				return apperr.Forbidden("", fmt.Sprintf("this access token may only move its machine to a profile an import from it created; %q wasn't", *in.Profile))
			}
		}
		m, err := q.LockMachine(ctx, db.LockMachineParams{OwnerID: owner, ID: id})
		if noRows(err) {
			return apperr.NotFound("no such machine")
		}
		if err != nil {
			return apperr.Internal(err)
		}
		if in.Label != nil && label != m.Label {
			if err := q.RenameMachine(ctx, db.RenameMachineParams{OwnerID: owner, ID: id, Label: label, Now: now}); err != nil {
				return apperr.Internal(err)
			}
			if err := s.emit(ctx, tx, owner, eventActor(a), EventMachineRenamed, subjectMachine, id,
				map[string]any{"from": m.Label, "to": label}); err != nil {
				return err
			}
		}
		if in.Profile != nil && (m.ProfileID == nil || *m.ProfileID != profile.ID) {
			if m.Status != "active" {
				return apperr.Conflict("machine_revoked", "a revoked machine can't change profile")
			}
			if err := q.SetMachineProfile(ctx, db.SetMachineProfileParams{OwnerID: owner, ID: id, ProfileID: profile.ID, Now: now}); err != nil {
				return apperr.Internal(err)
			}
			data := map[string]any{"to": profile.Slug}
			if m.ProfileID != nil {
				data["from_id"] = m.ProfileID.String()
			}
			if err := s.emit(ctx, tx, owner, eventActor(a), EventMachineProfile, subjectMachine, id, data); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return Machine{}, err
	}
	return s.get(ctx, owner, id)
}

const maxRevokeNote = 200

// Revoke revokes one of the user's machines: its token stops working at once. Revoking a revoked machine
// changes nothing. The API layer requires TOTP step-up before calling it.
func (s *Service) Revoke(ctx context.Context, a actor.Actor, id uuid.UUID, note string) (Machine, error) {
	if err := requireUser(a); err != nil {
		return Machine{}, err
	}
	note, err := validText("reason", note, maxRevokeNote, false)
	if err != nil {
		return Machine{}, err
	}
	err = s.inTx(ctx, func(tx store.Tx) error {
		m, err := tx.Queries().LockMachine(ctx, db.LockMachineParams{OwnerID: a.ID, ID: id})
		if noRows(err) {
			return apperr.NotFound("no such machine")
		}
		if err != nil {
			return apperr.Internal(err)
		}
		if m.Status != "active" {
			return nil
		}
		return s.revoke(ctx, tx, a, m, ReasonUser, note)
	})
	if err != nil {
		return Machine{}, err
	}
	return s.get(ctx, a.ID, id)
}

// RevokeSelf revokes the calling machine (quiver unenroll): its token stops working at once, as with Revoke
// from the console, with reason unenrolled and the machine as the event's actor. A machine already revoked
// changes nothing (its token can't get here anyway: AuthenticateMachine refuses it).
func (s *Service) RevokeSelf(ctx context.Context, a actor.Actor) error {
	if err := requireMachine(a); err != nil {
		return err
	}
	return s.inTx(ctx, func(tx store.Tx) error {
		m, err := tx.Queries().LockMachine(ctx, db.LockMachineParams{OwnerID: a.OwnerID, ID: a.ID})
		if noRows(err) {
			return apperr.NotFound("no such machine")
		}
		if err != nil {
			return apperr.Internal(err)
		}
		if m.Status != "active" {
			return nil
		}
		return s.revoke(ctx, tx, a, m, ReasonUnenrolled, "")
	})
}

// revoke revokes a locked, active machine inside tx and records it.
func (s *Service) revoke(ctx context.Context, tx store.Tx, a actor.Actor, m db.Machine, reason, note string) error {
	now := s.now()
	if err := tx.Queries().RevokeMachine(ctx, db.RevokeMachineParams{
		OwnerID: m.OwnerID, ID: m.ID, Now: now, Reason: reason, Note: note,
	}); err != nil {
		return apperr.Internal(err)
	}
	// A revoked machine keeps no open import grant: its token is refused anyway (the machine isn't active),
	// but the grant ends with the machine. One machine.revoked event carries the count, not one grant.revoked per
	// grant.
	grants, err := tx.Queries().RevokeOpenMachineGrants(ctx, db.RevokeOpenMachineGrantsParams{OwnerID: m.OwnerID, MachineID: m.ID, Now: now})
	if err != nil {
		return apperr.Internal(err)
	}
	// TODO(QVR-16): OnRevoke deletes the machine's vault seal and collects the secrets it downloaded
	// (secret_deliveries) and its vault generation, for the "rotate these" report the revoke answer returns.
	if s.o.OnRevoke != nil {
		revoked := machineFromRow(m, nil)
		revoked.Status, revoked.RevokedAt, revoked.RevokeReason, revoked.RevokeNote = "revoked", &now, reason, note
		if err := s.o.OnRevoke(ctx, tx, revoked); err != nil {
			return err
		}
	}
	data := map[string]any{"reason": reason, "label": m.Label, "hostname": m.Hostname}
	if note != "" {
		data["note"] = note
	}
	if reason == ReasonInactive {
		data["last_seen_at"] = m.LastSeenAt
	}
	if len(grants) > 0 {
		data["grants_revoked"] = len(grants)
	}
	return s.emit(ctx, tx, m.OwnerID, eventActor(a), EventMachineRevoked, subjectMachine, m.ID, data)
}
