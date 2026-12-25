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
}

// LimitSettings are the limits. DefaultLimits are used unless tests choose others.
type LimitSettings struct {
	LinkPerIP    ratelimit.Limit // asking for magic links, per client network
	LinkPerEmail ratelimit.Limit // asking for magic links, per address
	CodePerIP    ratelimit.Limit // confirming links and entering codes, per client network
}

// DefaultLimits are generous for people and tight for scripts.
var DefaultLimits = LimitSettings{
	LinkPerIP:    ratelimit.Limit{Events: 20, Per: time.Hour, Burst: 10},
	LinkPerEmail: ratelimit.Limit{Events: 5, Per: time.Hour, Burst: 3},
	CodePerIP:    ratelimit.Limit{Events: 60, Per: 15 * time.Minute, Burst: 20},
}

// NewLimits returns limiters using c.
func NewLimits(s LimitSettings, c clock.Clock) (*Limits, error) {
	linkPerIP, err := ratelimit.New(s.LinkPerIP, c)
	if err != nil {
		return nil, fmt.Errorf("api: limits: %w", err)
	}
	linkPerEmail, err := ratelimit.New(s.LinkPerEmail, c)
	if err != nil {
		return nil, fmt.Errorf("api: limits: %w", err)
	}
	codePerIP, err := ratelimit.New(s.CodePerIP, c)
	if err != nil {
		return nil, fmt.Errorf("api: limits: %w", err)
	}
	return &Limits{linkPerIP: linkPerIP, linkPerEmail: linkPerEmail, codePerIP: codePerIP}, nil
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
