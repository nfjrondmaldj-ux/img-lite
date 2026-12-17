package server

import (
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"lsky-lite/internal/db"
	"lsky-lite/internal/imaging"
	"lsky-lite/internal/model"
	"lsky-lite/internal/security"
	"lsky-lite/internal/storage"
)

var safeNameRe = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

type UploadOverrides struct {
	StrategyID  int64
	AlbumID     int64
	Visibility  string // "public" or "private"
	ConvertWebP *bool
	Watermark   *bool
}

func CanUploadOriginal(u *model.User, cfg model.SystemSettings) bool {
	if u == nil {
		return false
	}
	if u.Role == "admin" {
		return true
	}
	switch cfg.OriginalUploadPolicy {
	case "all_users":
		return true
	case "admin_only":
		return false
	default: // "whitelist"
		return u.AllowOriginal
	}
}

func shouldModerate(scope string, u *model.User) bool {
	switch scope {
	case "guest":
		return u == nil
	case "non_admin":
		return u == nil || u.Role != "admin"
	default:
		return false
	}
}

func expandPathTemplate(tpl string, now time.Time, slug, md5Hex, originBase, ext string) string {
	if strings.TrimSpace(tpl) == "" {
		tpl = "{Y}/{m}/{d}/{uniq}"
	}
	cleanOrigin := safeNameRe.ReplaceAllString(originBase, "_")
	cleanOrigin = strings.Trim(cleanOrigin, "_")
	if cleanOrigin == "" {
		cleanOrigin = slug
	}
	if len(cleanOrigin) > 40 {
		cleanOrigin = cleanOrigin[:40]
	}

	repl := strings.NewReplacer(
		"{Y}", now.Format("2006"),
		"{y}", now.Format("06"),
		"{m}", now.Format("01"),
		"{d}", now.Format("02"),
		"{uniq}", slug,
		"{md5}", md5Hex[:16],
		"{origin}", cleanOrigin,
	)
	rel := repl.Replace(tpl)
	rel = strings.Trim(strings.ReplaceAll(rel, "\\", "/"), "/")
	if !strings.Contains(filepath.Base(rel), ".") {
		rel = rel + "." + ext
	}
	return rel
}

func (s *Server) PopulateImageLinksWithBase(base string, img *model.Image, strategyMap map[int64]model.Strategy) {
	var st model.Strategy
	if strategyMap != nil {
		st = strategyMap[img.StrategyID]
	} else if got, err := s.store.GetStrategy(img.StrategyID); err == nil && got != nil {
		st = *got
	}

	var imgURL string
	if st.URLMode == "direct" && st.CustomDomain != "" && img.Visibility == "public" {
		imgURL = strings.TrimRight(st.CustomDomain, "/") + "/" + strings.TrimLeft(img.StoredPath, "/")
	} else {
		imgURL = base + "/i/" + strings.TrimLeft(img.StoredPath, "/")
	}
	thumbURL := base + "/t/" + img.Key + ".webp"
	alt := strings.ReplaceAll(img.OriginName, `"`, "")

	img.Links = model.ImageLinks{
		URL:              imgURL,
		ThumbnailURL:     thumbURL,
		HTML:             fmt.Sprintf(`<img src="%s" alt="%s" />`, imgURL, alt),
		BBCode:           fmt.Sprintf(`[img]%s[/img]`, imgURL),
		Markdown:         fmt.Sprintf(`![%s](%s)`, alt, imgURL),
		MarkdownWithLink: fmt.Sprintf(`[![%s](%s)](%s)`, alt, thumbURL, imgURL),
		BBCodeWithThumb:  fmt.Sprintf(`[url=%s][img]%s[/img][/url]`, imgURL, thumbURL),
	}
}

func (s *Server) PopulateImageLinks(r *http.Request, img *model.Image, strategyMap map[int64]model.Strategy) {
	s.PopulateImageLinksWithBase(s.baseURL(r), img, strategyMap)
}

func (s *Server) HandleCoreUpload(ctx context.Context, r *http.Request, u *model.User, fh *multipart.FileHeader, ov UploadOverrides) (*model.Image, error) {
	cfg := s.store.GetSettings()
	ip := clientIP(r)
	if (u == nil || u.Role != "admin") && isIPBlocked(ip, cfg.BlockedIPs) {
		return nil, fmt.Errorf("当前 IP 已被管理员限制上传")
	}

	maxMB := cfg.MaxUploadSizeMB
	if u == nil {
		if !cfg.AllowGuestUpload {
			return nil, fmt.Errorf("未开启游客上传，请先登录")
		}
		if cfg.GuestMaxUploadMB > 0 {
			maxMB = cfg.GuestMaxUploadMB
		}
		nowUnix := time.Now().Unix()
		if cfg.GuestPerMinLimit > 0 && s.store.GuestUploadCountSince(ip, nowUnix-60) >= cfg.GuestPerMinLimit {
			return nil, fmt.Errorf("游客上传频率过快（每分钟最多 %d 张），请稍后再试", cfg.GuestPerMinLimit)
		}
		if cfg.GuestPerDayLimit > 0 && s.store.GuestUploadCountSince(ip, nowUnix-86400) >= cfg.GuestPerDayLimit {
			return nil, fmt.Errorf("您今日的游客上传额度已用完（每日最多 %d 张）", cfg.GuestPerDayLimit)
		}
	}

	if maxMB <= 0 {
		maxMB = 100
	}
	maxBytes := maxMB * 1024 * 1024
	if fh.Size > maxBytes {
		return nil, fmt.Errorf("图片体积超过上限 (%d MB)", maxMB)
	}

	f, err := fh.Open()
	if err != nil {
		return nil, err
	}
	defer f.Close()

	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1024))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > maxBytes {
		return nil, fmt.Errorf("图片体积超过上限 (%d MB)", maxMB)
	}

	return s.HandleBytesUpload(ctx, s.baseURL(r), ip, u, fh.Filename, raw, ov)
}

func (s *Server) HandleBytesUpload(ctx context.Context, base string, uploaderIP string, u *model.User, filename string, raw []byte, ov UploadOverrides) (*model.Image, error) {
	cfg := s.store.GetSettings()
	if u == nil && !cfg.AllowGuestUpload {
		return nil, fmt.Errorf("未开启游客上传，请先登录")
	}

	if u != nil && u.QuotaBytes > 0 && u.UsedBytes+int64(len(raw)) > u.QuotaBytes {
		return nil, fmt.Errorf("您的存储配额已满，请清理旧图或联系管理员扩容")
	}

	// 1. Local Zero-Memory QR Code Spam Blocker
	if shouldModerate(cfg.BlockQRCodeScope, u) {
		if security.ContainsQRCode(raw) {
			return nil, fmt.Errorf("检测到图片包含二维码，当前禁止上传带二维码的图片")
		}
	}

	isAdmin := u != nil && u.Role == "admin"

	// Resolve target storage strategy
	var st *model.Strategy
	var err error
	targetStrategyID := ov.StrategyID
	if targetStrategyID <= 0 && u != nil && u.DefaultStrategyID > 0 {
		targetStrategyID = u.DefaultStrategyID
	}
	if targetStrategyID > 0 {
		st, err = s.store.GetStrategy(targetStrategyID)
		if err != nil || (st.AdminOnly && !isAdmin) {
			st = nil
		}
	}
	if st == nil {
		st, err = s.store.GetDefaultStrategy(isAdmin)
		if err != nil {
			return nil, fmt.Errorf("未找到可用的存储策略: %w", err)
		}
	}

	albumID := ov.AlbumID
	if albumID > 0 {
		if u == nil {
			albumID = 0
		} else if al, err := s.store.GetAlbum(albumID); err != nil || al.UserID != u.ID {
			albumID = 0
		}
	}

	convertWebP := cfg.ConvertToWebP
	if !CanUploadOriginal(u, cfg) {
		convertWebP = true
	} else if ov.ConvertWebP != nil {
		convertWebP = *ov.ConvertWebP
	}
	wmEnabled := cfg.WatermarkEnabled
	if ov.Watermark != nil {
		wmEnabled = *ov.Watermark
	}

	procOpts := imaging.ProcessOptions{
		ConvertToWebP: convertWebP,
		Quality:       cfg.ImageQuality,
		Watermark: imaging.WatermarkSpec{
			Enabled:   wmEnabled,
			Type:      cfg.WatermarkType,
			Text:      cfg.WatermarkText,
			ImagePath: filepath.Join(s.store.DataDir(), "watermark.png"),
			Position:  cfg.WatermarkPosition,
			Opacity:   cfg.WatermarkOpacity,
			Size:      cfg.WatermarkSize,
			ColorHex:  cfg.WatermarkColor,
		},
	}

	proc, err := imaging.ProcessImage(raw, procOpts)
	if err != nil {
		return nil, err
	}

	// 2. Cloud Multimodal AI NSFW & Overlay-Ad Moderation (uses compact 440px WebP thumbnail!)
	if shouldModerate(cfg.AIModScope, u) {
		thumbMime := "image/webp"
		if proc.IsAnimated && proc.Extension == "gif" && len(proc.ThumbWebP) == len(raw) {
			thumbMime = "image/gif"
		}
		if err := security.CheckImageSafety(ctx, cfg, proc.ThumbWebP, thumbMime); err != nil {
			return nil, err
		}
	}

	if u != nil && u.QuotaBytes > 0 && u.UsedBytes+int64(len(proc.Data)) > u.QuotaBytes {
		return nil, fmt.Errorf("您的存储配额不足")
	}

	slug := db.RandomSlug(10)
	now := time.Now()
	originBase := strings.TrimSuffix(filepath.Base(filename), filepath.Ext(filename))
	relPath := expandPathTemplate(cfg.PathTemplate, now, slug, proc.MD5, originBase, proc.Extension)
	cleanRel, err := storage.CleanRelPath(relPath)
	if err != nil {
		cleanRel = fmt.Sprintf("%s/%s.%s", now.Format("2006/01/02"), slug, proc.Extension)
	}

	drv, err := storage.NewDriver(*st, s.store.DataDir())
	if err != nil {
		return nil, err
	}
	if err := drv.Put(ctx, cleanRel, proc.Data, proc.MimeType); err != nil {
		return nil, fmt.Errorf("写入存储策略 [%s] 失败: %w", st.Name, err)
	}

	thumbsDir := filepath.Join(s.store.DataDir(), "thumbs")
	_ = os.MkdirAll(thumbsDir, 0755)
	_ = os.WriteFile(filepath.Join(thumbsDir, slug+".webp"), proc.ThumbWebP, 0644)

	vis := ov.Visibility
	if vis != "private" {
		vis = "public"
	}
	var uid int64
	if u != nil {
		uid = u.ID
	}

	img := &model.Image{
		Key:             slug,
		UserID:          uid,
		AlbumID:         albumID,
		StrategyID:      st.ID,
		StrategyName:    st.Name,
		OriginName:      filepath.Base(filename),
		StoredPath:      cleanRel,
		MimeType:        proc.MimeType,
		Extension:       proc.Extension,
		Width:           proc.Width,
		Height:          proc.Height,
		SizeBytes:       int64(len(proc.Data)),
		OriginSizeBytes: int64(len(raw)),
		MD5:             proc.MD5,
		SHA1:            proc.SHA1,
		Visibility:      vis,
		UploaderIP:      uploaderIP,
		CreatedAt:       now.Unix(),
	}

	if err := s.store.InsertImage(img); err != nil {
		_ = drv.Delete(ctx, cleanRel)
		_ = os.Remove(filepath.Join(thumbsDir, slug+".webp"))
		return nil, fmt.Errorf("保存图片元数据失败: %w", err)
	}

	s.PopulateImageLinksWithBase(base, img, map[int64]model.Strategy{st.ID: *st})
	return img, nil
}

func (s *Server) DeleteImagesAndFiles(ctx context.Context, keys []string, u *model.User) (int, error) {
	targets, err := s.store.PopImagesForDelete(keys, u.ID, u.Role == "admin")
	if err != nil {
		return 0, err
	}
	strategies, _ := s.store.ListStrategies(true)
	stMap := make(map[int64]model.Strategy, len(strategies))
	for _, st := range strategies {
		stMap[st.ID] = st
	}
	thumbsDir := filepath.Join(s.store.DataDir(), "thumbs")
	for _, img := range targets {
		_ = os.Remove(filepath.Join(thumbsDir, img.Key+".webp"))
		if st, ok := stMap[img.StrategyID]; ok {
			if drv, err := storage.NewDriver(st, s.store.DataDir()); err == nil {
				_ = drv.Delete(ctx, img.StoredPath)
			}
		}
	}
	return len(targets), nil
}
