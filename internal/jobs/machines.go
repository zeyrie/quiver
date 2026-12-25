package jobs

import (
	"context"
	"log/slog"
	"time"

	"github.com/riverqueue/river"

	"github.com/zeyrie/quiver/internal/domain/machines"
)

// MachineMaintenanceArgs is the daily machine housekeeping job: it revokes machines unused for 90 days and tidies
// up enrollment requests (machines.Service.Maintain).
type MachineMaintenanceArgs struct{}

// Kind implements river.JobArgs.
func (MachineMaintenanceArgs) Kind() string { return "machine_maintenance" }

// MachineMaintenanceWorker works MachineMaintenanceArgs.
type MachineMaintenanceWorker struct {
	river.WorkerDefaults[MachineMaintenanceArgs]
	Machines *machines.Service
	Logger   *slog.Logger
}

// Work implements river.Worker. Maintain is idempotent, so a retry after a failure is safe.
func (w *MachineMaintenanceWorker) Work(ctx context.Context, _ *river.Job[MachineMaintenanceArgs]) error {
	res, err := w.Machines.Maintain(ctx)
	if err != nil {
		return err
	}
	w.Logger.InfoContext(ctx, "machine maintenance done",
		"revoked_inactive", res.Revoked, "expired_enrollments", res.Expired, "deleted_enrollments", res.Deleted)
	return nil
}

// machineMaintenanceEvery is how often the job runs.
const machineMaintenanceEvery = 24 * time.Hour

// AddMachineMaintenance registers the worker and schedules it daily, and once when the server starts.
func AddMachineMaintenance(ws *Workers, svc *machines.Service, logger *slog.Logger) error {
	if err := Add(ws, &MachineMaintenanceWorker{Machines: svc, Logger: logger}); err != nil {
		return err
	}
	ws.periodic = append(ws.periodic, river.NewPeriodicJob(
		river.PeriodicInterval(machineMaintenanceEvery),
		func() (river.JobArgs, *river.InsertOpts) { return MachineMaintenanceArgs{}, nil },
		&river.PeriodicJobOpts{ID: "machine_maintenance", RunOnStart: true},
	))
	return nil
}
