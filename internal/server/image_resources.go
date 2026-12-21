package server

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"img-lite/internal/imaging"
	"img-lite/internal/model"
)

var eco = model.ImageResources{Mode: "eco", MaxPixels: 8_000_000, MaxSide: 4096, MemoryMiB: 320, QueueSize: 2, WaitSeconds: 2}
var balanced = model.ImageResources{Mode: "balanced", MaxPixels: 16_000_000, MaxSide: 6144, MemoryMiB: 576, QueueSize: 2, WaitSeconds: 2}

func validResources(c model.ImageResources) bool {
	// Both absent is the v1.0.8 profile. Partial overrides are invalid.
	if (c.GIFFrames != 0 || c.GIFWork != 0) && (c.GIFFrames < 1 || c.GIFFrames > imaging.GIFFrameCeiling || c.GIFWork < 1 || c.GIFWork > imaging.GIFWorkCeiling) {
		return false
	}
	if c.QueueSize < 0 || c.QueueSize > 2 || c.WaitSeconds < 1 || c.WaitSeconds > 30 {
		return false
	}
	switch c.Mode {
	case "eco", "balanced":
		p := eco
		if c.Mode == "balanced" {
			p = balanced
		}
		return c.MaxPixels == p.MaxPixels && c.MaxSide == p.MaxSide && c.MemoryMiB == p.MemoryMiB
	case "custom":
		return c.MaxPixels > 0 && c.MaxPixels <= balanced.MaxPixels && c.MaxSide > 0 && c.MaxSide <= balanced.MaxSide && c.MemoryMiB >= 64 && c.MemoryMiB <= balanced.MemoryMiB
	}
	return false
}

func imageResources(cfg model.SystemSettings) model.ImageResources {
	if cfg.InvalidImageResources != nil {
		return model.ImageResources{}
	}
	if cfg.ImageResources == (model.ImageResources{}) {
		return eco
	}
	return cfg.ImageResources
}

func imageLimits(c model.ImageResources) imaging.Limits {
	l := imaging.DefaultLimits()
	if c.GIFFrames != 0 {
		l.MaxGIFFrames = c.GIFFrames
		l.MaxGIFWork = c.GIFWork
	}
	l.MaxSide = c.MaxSide
	l.MaxPixels = c.MaxPixels
	l.MaxMemory = uint64(c.MemoryMiB) << 20
	l.MaxJPEGWork = c.MaxPixels * 12
	return l
}

func resourceRevision(c model.ImageResources) string {
	b, _ := json.Marshal(c)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func (s *Server) handleImageResources(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	admin := s.requireAdmin(w, r)
	if admin == nil {
		return
	}
	var req struct {
		Config   model.ImageResources `json:"config"`
		Revision string               `json:"revision"`
	}
	if r.Method == http.MethodPut {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		dec.DisallowUnknownFields()
		req.Config.QueueSize = -1
		if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF || !validResources(req.Config) {
			writeAppErr(w, 400, "图片处理参数无效，请核对档位、资源上限及排队设置")
			return
		}
		s.settingsMu.Lock()
		defer s.settingsMu.Unlock()
	}
	cfg, snapshot, err := s.store.ReadSettingsForUpdate(r.Context())
	if err != nil {
		writeAppErr(w, 500, "无法读取站点配置")
		return
	}
	c := imageResources(cfg)
	revision := resourceRevision(c)
	if cfg.InvalidImageResources != nil {
		revision = fmt.Sprintf("%x", sha256.Sum256(cfg.InvalidImageResources))
	}
	if r.Method == http.MethodPut {
		if req.Revision != revision {
			writeAppErr(w, 409, "图片处理配置已变化，请刷新后重新核对")
			return
		}
		if c.GIFFrames > 0 && req.Config.GIFFrames == 0 && validResources(c) {
			writeAppErr(w, 400, "请刷新后核对 GIF 参数")
			return
		}
		c = req.Config
		cfg.ImageResources = c
		cfg.InvalidImageResources = nil
		if err := s.store.SaveSettingsAsAdmin(r.Context(), snapshot, cfg, admin.ID); err != nil {
			writeSettingsSaveError(w, err)
			return
		}
		revision = resourceRevision(c)
	}
	// Offer a repair draft without changing admission or the stored revision.
	invalid := !validResources(c)
	if invalid {
		c = eco
	}
	g := s.imageGate()
	active := len(g.active)
	writeAppOK(w, map[string]any{
		"gif_supported": true, "config": c, "revision": revision, "invalid": invalid, "profiles": []model.ImageResources{eco, balanced}, "max_custom": balanced,
		"active": active, "waiting": max(0, len(g.inflight)-active),
		"max_upload_size_mb": uploadByteLimit(cfg, admin) >> 20, "guest_max_upload_mb": uploadByteLimit(cfg, nil) >> 20,
	})
}
