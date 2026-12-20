package server

import (
	"context"
	"net/http"
	"sync"
	"time"

	"img-lite/internal/tgbot"
)

type rejectionMinute struct {
	minute int64
	limits uint64
	busy   uint64
}

// Process-local, fixed memory, and no identifying data or error text.
type uploadRejections struct {
	mu      sync.Mutex
	minutes [60]rejectionMinute
}

func (r *uploadRejections) record(now time.Time, status int) {
	if status != http.StatusRequestEntityTooLarge && status != http.StatusServiceUnavailable {
		return
	}
	minute := now.Unix() / 60
	r.mu.Lock()
	defer r.mu.Unlock()
	n := int64(len(r.minutes))
	b := &r.minutes[((minute%n)+n)%n]
	if b.minute != minute {
		*b = rejectionMinute{minute: minute}
	}
	if status == http.StatusRequestEntityTooLarge {
		b.limits++
	} else {
		b.busy++
	}
}

func (r *uploadRejections) recent(now time.Time) (limits, busy uint64) {
	minute := now.Unix() / 60
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, b := range r.minutes {
		if b.minute <= minute && b.minute > minute-int64(len(r.minutes)) {
			limits += b.limits
			busy += b.busy
		}
	}
	return
}

func (s *Server) observeImageUploadFailure(err error) int {
	status := imageUploadStatus(err)
	s.imageGate().rejections.record(time.Now(), status)
	return status
}

func (s *Server) telegramUploadStatus(ctx context.Context) (tgbot.AdminUploadStatus, error) {
	cfg, err := s.store.ReadSettingsContext(ctx)
	if err != nil {
		return tgbot.AdminUploadStatus{}, err
	}
	var out tgbot.AdminUploadStatus
	if c := imageResources(cfg); validResources(c) {
		out.Mode = c.Mode
	}
	g := s.imageGate()
	out.Active = len(g.active)
	out.Waiting = max(0, len(g.inflight)-out.Active)
	out.RejectedLimits, out.RejectedBusy = g.rejections.recent(time.Now())
	return out, nil
}
