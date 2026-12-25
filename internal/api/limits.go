package api

import (
	"fmt"
	"net/netip"
	"time"

	"github.com/zeyrie/gokit/clientip"
	"github.com/zeyrie/gokit/clock"
	"github.com/zeyrie/gokit/ratelimit"

	"github.com/zeyrie/quiver/internal/apperr"
)

// Limits slow down guessing and mail flooding on the sign-in endpoints. They are in memory, per process
// (ADR-001: one instance). Every user has their own: per email address for magic links, per client network for
// everything; TOTP has its own lock per user in the database (auth.MaxFailedCodes).
type Limits struct {
	linkPerIP    *ratelimit.Limiter
	linkPerEmail *ratelimit.Limiter
	codePerIP    *ratelimit.Limiter
	enrollPerIP  *ratelimit.Limiter
	pollPerIP    *ratelimit.Limiter
	claimPerIP   *ratelimit.Limiter
	claimPerUser *ratelimit.Limiter
}

// LimitSettings are the limits. DefaultLimits are used unless tests choose others; a zero Limit takes its default.
type LimitSettings struct {
	LinkPerIP    ratelimit.Limit // asking for magic links, per client network
	LinkPerEmail ratelimit.Limit // asking for magic links, per address
	CodePerIP    ratelimit.Limit // confirming links and entering codes, per client network
	EnrollPerIP  ratelimit.Limit // starting machine enrollments, per client network
	PollPerIP    ratelimit.Limit // enrollment polls, per client network (each request also has its own interval)
	ClaimPerIP   ratelimit.Limit // entering enrollment user codes in the console, per client network
	ClaimPerUser ratelimit.Limit // entering enrollment user codes in the console, per user
}

// DefaultLimits are generous for people and tight for scripts. User codes have about 2^34.6 values and live 10
// minutes, so the claim limits leave guessing one far out of reach.
var DefaultLimits = LimitSettings{
	LinkPerIP:    ratelimit.Limit{Events: 20, Per: time.Hour, Burst: 10},
	LinkPerEmail: ratelimit.Limit{Events: 5, Per: time.Hour, Burst: 3},
	CodePerIP:    ratelimit.Limit{Events: 60, Per: 15 * time.Minute, Burst: 20},
	EnrollPerIP:  ratelimit.Limit{Events: 10, Per: time.Hour, Burst: 5},
	PollPerIP:    ratelimit.Limit{Events: 120, Per: time.Minute, Burst: 60},
	ClaimPerIP:   ratelimit.Limit{Events: 30, Per: 15 * time.Minute, Burst: 10},
	ClaimPerUser: ratelimit.Limit{Events: 20, Per: 15 * time.Minute, Burst: 10},
}

// NewLimits returns limiters using c.
func NewLimits(s LimitSettings, c clock.Clock) (*Limits, error) {
	var err error
	limiter := func(l, fallback ratelimit.Limit) *ratelimit.Limiter {
		if l == (ratelimit.Limit{}) {
			l = fallback
		}
		lim, e := ratelimit.New(l, c)
		if e != nil && err == nil {
			err = fmt.Errorf("api: limits: %w", e)
		}
		return lim
	}
	d := DefaultLimits
	out := &Limits{
		linkPerIP:    limiter(s.LinkPerIP, d.LinkPerIP),
		linkPerEmail: limiter(s.LinkPerEmail, d.LinkPerEmail),
		codePerIP:    limiter(s.CodePerIP, d.CodePerIP),
		enrollPerIP:  limiter(s.EnrollPerIP, d.EnrollPerIP),
		pollPerIP:    limiter(s.PollPerIP, d.PollPerIP),
		claimPerIP:   limiter(s.ClaimPerIP, d.ClaimPerIP),
		claimPerUser: limiter(s.ClaimPerUser, d.ClaimPerUser),
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

func networkKey(ip netip.Addr) string {
	if !ip.IsValid() {
		return "unknown"
	}
	return clientip.Network(ip).String()
}

func allow(l *ratelimit.Limiter, key string) error {
	if ok, retryAfter := l.Allow(key); !ok {
		return apperr.RateLimited("too many attempts; wait a little and try again", retryAfter)
	}
	return nil
}

func (l *Limits) linkFrom(ip netip.Addr) error { return allow(l.linkPerIP, networkKey(ip)) }
func (l *Limits) linkFor(email string) error   { return allow(l.linkPerEmail, email) }
func (l *Limits) codeFrom(ip netip.Addr) error { return allow(l.codePerIP, networkKey(ip)) }

func (l *Limits) enrollFrom(ip netip.Addr) error { return allow(l.enrollPerIP, networkKey(ip)) }
func (l *Limits) pollFrom(ip netip.Addr) error   { return allow(l.pollPerIP, networkKey(ip)) }
func (l *Limits) claimFrom(ip netip.Addr) error  { return allow(l.claimPerIP, networkKey(ip)) }
func (l *Limits) claimBy(user string) error      { return allow(l.claimPerUser, user) }
