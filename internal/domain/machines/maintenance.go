package machines

import (
	"context"
	"fmt"

	"github.com/zeyrie/quiver/internal/actor"
	"github.com/zeyrie/quiver/internal/store"
	"github.com/zeyrie/quiver/internal/store/db"
)

// maintenanceBatch bounds the rows one transaction of the daily job handles.
const maintenanceBatch = 200

// MaintenanceResult says what the daily job did.
type MaintenanceResult struct {
	Revoked int // machines unused for InactiveAfter
	Expired int // enrollment requests that ran out unnoticed
	Deleted int // finished enrollment requests older than keepFinishedEnrollments
	// DeletedGrants are grant rows older than keepFinishedGrants that ended (denied, revoked or expired).
	DeletedGrants int
}

// Maintain is the daily housekeeping job: it revokes machines unused for InactiveAfter (reason "inactive"),
// marks requests past their expiry as expired, and deletes old finished requests and grants. It is safe to run any number
// of times, and concurrently.
func (s *Service) Maintain(ctx context.Context) (MaintenanceResult, error) {
	var res MaintenanceResult
	system := actor.Actor{Kind: actor.System}
	for {
		n := 0
		err := s.inTx(ctx, func(tx store.Tx) error {
			rows, err := tx.Queries().LockInactiveMachines(ctx, db.LockInactiveMachinesParams{
				SeenBefore: s.now().Add(-InactiveAfter), MaxRows: maintenanceBatch,
			})
			if err != nil {
				return fmt.Errorf("machines: find inactive machines: %w", err)
			}
			for _, m := range rows {
				if err := s.revoke(ctx, tx, system, m, ReasonInactive, ""); err != nil {
					return err
				}
			}
			n = len(rows)
			return nil
		})
		if err != nil {
			return res, err
		}
		res.Revoked += n
		if n < maintenanceBatch {
			break
		}
	}
	for {
		n := 0
		err := s.inTx(ctx, func(tx store.Tx) error {
			now := s.now()
			rows, err := tx.Queries().LockExpiredEnrollments(ctx, db.LockExpiredEnrollmentsParams{Now: now, MaxRows: maintenanceBatch})
			if err != nil {
				return fmt.Errorf("machines: find expired enrollment requests: %w", err)
			}
			for _, r := range rows {
				if err := s.expire(ctx, tx, r, now); err != nil {
					return err
				}
			}
			n = len(rows)
			return nil
		})
		if err != nil {
			return res, err
		}
		res.Expired += n
		if n < maintenanceBatch {
			break
		}
	}
	deleted, err := s.o.Store.Q.DeleteOldEnrollments(ctx, s.now().Add(-keepFinishedEnrollments))
	if err != nil {
		return res, fmt.Errorf("machines: delete old enrollment requests: %w", err)
	}
	res.Deleted = int(deleted)
	grants, err := s.o.Store.Q.DeleteOldMachineGrants(ctx, s.now().Add(-keepFinishedGrants))
	if err != nil {
		return res, fmt.Errorf("machines: delete old grants: %w", err)
	}
	res.DeletedGrants = int(grants)
	return res, nil
}
