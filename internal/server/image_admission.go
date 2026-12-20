package server

import (
	"context"
	"errors"
	"mime/multipart"
	"net/http"
	"sync"
	"time"

	"img-lite/internal/model"
)

var errImageBusy = errors.New("图片处理服务繁忙，请稍后重试")

type imageAdmission struct {
	guestCommit sync.Mutex
	receiving   chan struct{}
	inflight    chan struct{}
	storing     chan struct{}
	active      chan struct{}
	admission   sync.Mutex
	states      sync.Map
	rejections  uploadRejections
}

func (s *Server) imageGate() *imageAdmission {
	s.uploadOnce.Do(func() {
		s.uploadGate = &imageAdmission{
			receiving: make(chan struct{}, 3),
			inflight:  make(chan struct{}, 3),
			active:    make(chan struct{}, 1),

			storing: make(chan struct{}, 3),
		}
	})
	return s.uploadGate
}

// Bound I/O independently: neither a slow request nor a stalled backend
// should occupy the only decoder or allow unlimited buffered images.
func tryImageIO(ctx context.Context, slots chan struct{}) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case slots <- struct{}{}:
		return func() { <-slots }, nil
	default:
		return nil, errImageBusy
	}
}

func (s *Server) admitImage(ctx context.Context) (func(), error) {
	cfg, err := s.store.ReadSettings()
	if err != nil {
		return nil, errImageBusy
	}
	return s.imageGate().acquire(ctx, imageResources(cfg), nil)
}

func (g *imageAdmission) acquire(ctx context.Context, c model.ImageResources, progress func(string)) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !validResources(c) {
		return nil, errImageBusy
	}
	// Keep one gate across live configuration changes. Existing waiters
	// keep their deadlines; a smaller queue takes effect on new requests.
	g.admission.Lock()
	if len(g.inflight) >= 1+c.QueueSize {
		g.admission.Unlock()
		return nil, errImageBusy
	}
	g.inflight <- struct{}{}
	g.admission.Unlock()
	if progress != nil {
		progress("waiting")
	}
	queueCtx, cancel := context.WithTimeout(ctx, time.Duration(c.WaitSeconds)*time.Second)
	defer cancel()
	select {
	case g.active <- struct{}{}:
		if queueCtx.Err() != nil {
			<-g.active
			<-g.inflight
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return nil, errImageBusy
		}
		if progress != nil {
			progress("processing")
		}
		return func() { <-g.active; <-g.inflight }, nil
	case <-queueCtx.Done():
		<-g.inflight
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return nil, errImageBusy
	}
}

func uploadByteLimit(cfg model.SystemSettings, u *model.User) int64 {
	mb := cfg.MaxUploadSizeMB
	if u == nil && cfg.GuestMaxUploadMB > 0 {
		mb = cfg.GuestMaxUploadMB
	}
	if mb <= 0 || mb > 100 {
		mb = 100
	}
	return mb << 20
}

func parseImageForm(w http.ResponseWriter, r *http.Request, maxBytes int64) error {
	return parseLimitedForm(w, r, maxBytes+(128<<10))
}

func parseLimitedForm(w http.ResponseWriter, r *http.Request, limit int64) error {
	if r.ContentLength > limit {
		return &http.MaxBytesError{Limit: limit}
	}
	deadline := time.Now().Add(time.Minute)
	if d, ok := r.Context().Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	// Some ResponseWriter wrappers do not support deadlines; the HTTP server
	// still enforces its connection read timeout in that case.
	controller := http.NewResponseController(w)
	if controller.SetReadDeadline(deadline) == nil {
		defer controller.SetReadDeadline(time.Time{})
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	if err := r.ParseMultipartForm(64 << 10); err != nil {
		var timeout interface{ Timeout() bool }
		if errors.As(err, &timeout) && timeout.Timeout() {
			return context.DeadlineExceeded
		}
		return err
	}
	return nil
}

func firstImageFile(r *http.Request) *multipart.FileHeader {
	if files := r.MultipartForm.File["file"]; len(files) > 0 {
		return files[0]
	}
	return nil
}
