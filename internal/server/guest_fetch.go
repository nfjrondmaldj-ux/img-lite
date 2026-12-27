package server

import (
	"fmt"
	"img-lite/internal/model"
	"sync"
	"time"
)

// Attempts and persisted successes are independent ceilings, never added.
// Keep one bounded FIFO; pressure must not evict unexpired attempts.
type guestFetchLimiter struct {
	mu      sync.Mutex
	entries []guestAttempt
}
type guestAttempt struct {
	ip string
	at time.Time
}

const maxGuestAttempts = 65536

func (g *guestFetchLimiter) take(ip string, cfg model.SystemSettings) error {
	if cfg.GuestPerMinLimit <= 0 && cfg.GuestPerDayLimit <= 0 {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	window := time.Minute
	if cfg.GuestPerDayLimit > 0 {
		window = 24 * time.Hour
	}
	for len(g.entries) > 0 && now.Sub(g.entries[0].at) >= window {
		g.entries[0] = guestAttempt{}
		g.entries = g.entries[1:]
	}
	minute, day := 0, 0
	for i := len(g.entries) - 1; i >= 0; i-- {
		a := g.entries[i]
		if a.ip != ip {
			continue
		}
		day++
		if now.Sub(a.at) < time.Minute {
			minute++
		}
	}
	if cfg.GuestPerMinLimit > 0 && minute >= cfg.GuestPerMinLimit {
		return fmt.Errorf("游客转存频率过快，请稍后再试")
	}
	if cfg.GuestPerDayLimit > 0 && day >= cfg.GuestPerDayLimit {
		return fmt.Errorf("今日游客转存额度已用完")
	}
	if len(g.entries) >= maxGuestAttempts {
		return errImageBusy
	}
	g.entries = append(g.entries, guestAttempt{ip, now})
	return nil
}
