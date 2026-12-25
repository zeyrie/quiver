// Package doctor holds `quiver doctor`'s checks as pure functions of what is on disk (docs/05, "Doctor"):
// the secret scan of agent config files, duplicate and unmanaged skills, permissions, retire leftovers, and
// the check/finding types the command and its report use. It talks to no server and imports no machine code.
package doctor

import (
	"fmt"

	"github.com/zeyrie/quiver/internal/version"
)

// Status is the severity of a finding, and of a check: the worst of its findings. Info never raises a status.
type Status string

// Statuses.
const (
	StatusOK      Status = "ok"
	StatusInfo    Status = "info"
	StatusWarn    Status = "warn"
	StatusProblem Status = "problem"
)

// rank orders statuses for "worst of": ok < info < warn < problem for storage; for a check's status only warn
// and problem count (see Check.add).
func rank(s Status) int {
	switch s {
	case StatusWarn:
		return 2
	case StatusProblem:
		return 3
	}
	return 0
}

// Finding is one thing doctor found.
type Finding struct {
	Status   Status `json:"status"`
	Kind     string `json:"kind"`
	Target   string `json:"target,omitempty"`
	ItemKind string `json:"item_kind,omitempty"`
	Path     string `json:"path,omitempty"` // tilde path (~/…)
	KeyPath  string `json:"key_path,omitempty"`
	Message  string `json:"message"`
	Fix      string `json:"fix,omitempty"`
	Fixable  bool   `json:"fixable,omitempty"`
}

// Check is one named check and its findings.
type Check struct {
	Name     string    `json:"name"`
	Status   Status    `json:"status"`
	Summary  string    `json:"summary"`
	Findings []Finding `json:"findings"`
}

// Fixed is something `--fix` did.
type Fixed struct {
	Path    string `json:"path,omitempty"` // tilde path
	Message string `json:"message"`
}

// Check names (stable, in output order).
const (
	CheckServer          = "server"
	CheckManaged         = "managed"
	CheckDuplicateSkills = "duplicate_skills"
	CheckUnmanagedSkills = "unmanaged_skills"
	CheckCodexOverride   = "codex_override"
	CheckImport          = "import"
	CheckPermissions     = "permissions"
	CheckSecrets         = "secrets"
	CheckLock            = "lock"
)

// Finding kinds.
const (
	KindCLIVersionUnchecked = "cli_version_unchecked"
	KindDrift               = "drift"
	KindConflict            = "conflict"
	KindMissing             = "missing"
	KindAdopt               = "adopt"
	KindError               = "error"
	KindPending             = "pending"
	KindLeftAlone           = "left_alone"
	KindDuplicateID         = "duplicate_id"
	KindDifferentContent    = "different_content"
	KindLocalSkill          = "local_skill"
	KindCodexOverride       = "codex_override"
	KindStaleJournal        = "stale_journal"
	KindPendingSwitchOver   = "pending_switch_over"
	KindKeptRetirement      = "kept_retirement"
	KindRetireLeftover      = "retire_leftover"
	KindOriginals           = "originals"
	KindPermissions         = "permissions"
	KindPlainTextSecret     = "plain_text_secret" // #nosec G101 -- a finding kind, not a credential
	KindUnreadableConfig    = "unreadable_config"
	KindSyncRunning         = "sync_running"
	KindOffline             = "offline"
)

// newCheck returns a check with an empty, non-nil findings list (JSON `[]`, never null).
func newCheck(name, summary string) Check {
	return Check{Name: name, Status: StatusOK, Summary: summary, Findings: []Finding{}}
}

// add appends a finding and keeps the check's status the worst warn/problem among its findings.
func (c *Check) add(f Finding) {
	if c.Findings == nil {
		c.Findings = []Finding{}
	}
	c.Findings = append(c.Findings, f)
	if rank(f.Status) > rank(c.Status) {
		c.Status = f.Status
	}
}

// Plural formats n with its singular or plural phrase ("1 file", "2 files").
func Plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// Worst returns the worst status of a finding list (or a check's status): problem, else warn, else ok.
func Worst(checks []Check) Status {
	st := StatusOK
	for _, c := range checks {
		if rank(c.Status) > rank(st) {
			st = c.Status
		}
	}
	return st
}

// ServerCheck builds the server check: reachable, or offline against the cached manifest. The CLI-version
// note (info: the server announces no minimum version yet) is there in both cases.
func ServerCheck(reachable bool, offlineMsg string) Check {
	var c Check
	if reachable {
		c = newCheck(CheckServer, "reachable, machine token accepted")
	} else {
		c = newCheck(CheckServer, offlineMsg)
		c.add(Finding{Status: StatusWarn, Kind: KindOffline, Message: offlineMsg})
	}
	c.add(Finding{Status: StatusInfo, Kind: KindCLIVersionUnchecked,
		Message: "this CLI is " + version.Version + "; the server doesn't announce a minimum CLI version yet (QVR-14)"})
	return c
}

// LockCheck builds the lock check: a sync holds sync.lock now, or nobody does. The lock is an flock, so it
// goes away with its process: there's never a stale lock to remove.
func LockCheck(held bool) Check {
	c := newCheck(CheckLock, "no sync is running")
	if held {
		c.Summary = "a sync is running now"
		c.add(Finding{Status: StatusWarn, Kind: KindSyncRunning, Message: "a sync is running now; results may change"})
	}
	return c
}
