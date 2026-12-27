package server

import (
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"img-lite/internal/db"
	"img-lite/internal/imaging"
	"img-lite/internal/model"
	"img-lite/internal/security"
	"img-lite/internal/storage"
)

var safeNameRe = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

func imageUploadStatus(err error) int {
	var bodyLimit *http.MaxBytesError
	switch {
	case errors.Is(err, imaging.ErrImageLimit), errors.Is(err, multipart.ErrMessageTooLarge), errors.As(err, &bodyLimit):
		return http.StatusRequestEntityTooLarge
	case errors.Is(err, errImageBusy), errors.Is(err, context.DeadlineExceeded):
		return http.StatusServiceUnavailable
	case errors.Is(err, db.ErrOriginalPermissionChanged):
		return http.StatusForbidden
	default:
		return http.StatusBadRequest
	}
}

type UploadOverrides struct {
	fetched     bool          // Set only by the Web and Telegram URL handlers.
	tgAccount   *db.TGAccount // internal; required for Bot uploads
	progress    func(string)
	StrategyID  int64
	AlbumID     int64
	Visibility  string // "public" or "private"
	ConvertWebP *bool
	Watermark   *bool
}

func CanUploadOriginal(u *model.User, cfg model.SystemSettings) bool {
	return cfg.AllowsOriginal(u)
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
	s.populateLinks(base, activeImageOrigin(s.store.GetSettings()), img, strategyMap)
}

func (s *Server) populateLinks(base, media string, img *model.Image, strategyMap map[int64]model.Strategy) {
	var st model.Strategy
	if strategyMap != nil {
		st = strategyMap[img.StrategyID]
	} else if got, err := s.store.GetStrategy(img.StrategyID); err == nil && got != nil {
		st = *got
	}

	if img.Visibility == "public" && media != "" {
		base = media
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
	if r == nil {
		s.PopulateImageLinksWithBase(s.baseURL(nil), img, strategyMap)
		return
	}
	n := s.network(r)
	s.populateLinks(n.base, n.imageBase, img, strategyMap)
}

func (s *Server) checkGuestLimit(ip string, cfg model.SystemSettings) error {
	nowUnix := time.Now().Unix()
	if cfg.GuestPerMinLimit > 0 {
		n := s.store.GuestUploadCountSince(ip, nowUnix-60)
		if n < 0 {
			return errImageBusy
		}
		if n >= cfg.GuestPerMinLimit {
			return fmt.Errorf("游客上传频率过快（每分钟最多 %d 张），请稍后再试", cfg.GuestPerMinLimit)
		}
	}
	if cfg.GuestPerDayLimit > 0 {
		n := s.store.GuestUploadCountSince(ip, nowUnix-86400)
		if n < 0 {
			return errImageBusy
		}
		if n >= cfg.GuestPerDayLimit {
			return fmt.Errorf("您今日的游客上传额度已用完（每日最多 %d 张）", cfg.GuestPerDayLimit)
		}
	}
	return nil
}

func (s *Server) commitUpload(ctx context.Context, img *model.Image, original bool) error {
	return s.commitUploadSource(ctx, img, original, UploadOverrides{})
}

func (s *Server) commitUploadSource(ctx context.Context, img *model.Image, original bool, ov UploadOverrides) error {
	if img.UserID == 0 {
		// Recheck and insert under one short per-instance lock; never hold it across storage I/O.
		gate := s.imageGate()
		gate.guestCommit.Lock()
		defer gate.guestCommit.Unlock()
		cfg := s.store.GetSettings()
		if !cfg.AllowGuestUpload {
			return fmt.Errorf("未开启游客上传，请先登录")
		}
		if err := s.checkGuestLimit(img.UploaderIP, cfg); err != nil {
			return err
		}
		img.CreatedAt = time.Now().Unix()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if ov.fetched {
		return s.store.InsertFetchedImage(ctx, img, ov.tgAccount, original)
	}
	if ov.tgAccount != nil {
		return s.store.InsertTGImage(ctx, img, *ov.tgAccount, original)
	}
	return s.store.InsertUploadImage(ctx, img, original)
}

func (s *Server) handleCoreUpload(ctx context.Context, r *http.Request, u *model.User, fh *multipart.FileHeader, ov UploadOverrides) (*model.Image, error) {
	cfg := s.store.GetSettings()
	ip := s.network(r).client.IP
	if (u == nil || u.Role != "admin") && isIPBlocked(ip, cfg.BlockedIPs) {
		return nil, fmt.Errorf("当前 IP 已被管理员限制上传")
	}

	if u == nil {
		if !cfg.AllowGuestUpload {
			return nil, fmt.Errorf("未开启游客上传，请先登录")
		}
		if err := s.checkGuestLimit(ip, cfg); err != nil {
			return nil, err
		}
	}

	maxBytes := uploadByteLimit(cfg, u)
	if fh.Size > maxBytes {
		return nil, fmt.Errorf("%w：文件不得超过 %d MiB", imaging.ErrImageLimit, maxBytes>>20)
	}

	f, err := fh.Open()
	if err != nil {
		return nil, err
	}
	defer f.Close()

	return s.processUpload(ctx, s.baseURL(r), ip, u, fh.Filename, nil, f, fh.Size, ov)
}

func (s *Server) HandleBytesUpload(ctx context.Context, base string, uploaderIP string, u *model.User, filename string, raw []byte, ov UploadOverrides) (*model.Image, error) {
	img, err := s.processUpload(ctx, base, uploaderIP, u, filename, raw, nil, int64(len(raw)), ov)
	if err != nil {
		s.observeImageUploadFailure(err)
	}
	return img, err
}

func (s *Server) processUpload(ctx context.Context, base, uploaderIP string, u *model.User, filename string, raw []byte, file io.ReadSeeker, size int64, ov UploadOverrides) (*model.Image, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cfg, readErr := s.store.ReadSettings()
	if readErr != nil {
		return nil, errImageBusy
	}
	resources := imageResources(cfg)
	if !validResources(resources) {
		return nil, errImageBusy
	}
	if u == nil && !cfg.AllowGuestUpload {
		return nil, fmt.Errorf("未开启游客上传，请先登录")
	}
	if u == nil && ov.Visibility == "private" {
		return nil, fmt.Errorf("游客仅可上传公开图片，请登录后上传私有图片")
	}
	if maxBytes := uploadByteLimit(cfg, u); size > maxBytes {
		return nil, fmt.Errorf("%w：文件不得超过 %d MiB", imaging.ErrImageLimit, maxBytes>>20)
	}

	if u != nil {
		current, err := s.store.GetUserByID(u.ID)
		if err != nil {
			return nil, err
		}
		if current.Status != "active" {
			return nil, fmt.Errorf("账号不可用")
		}
		u = current
		if u.QuotaBytes > 0 && size > u.QuotaBytes-u.UsedBytes {
			return nil, fmt.Errorf("您的存储配额已满，请清理旧图或联系管理员扩容")
		}
	}

	var inspect func(image.Image) error
	if shouldModerate(cfg.BlockQRCodeScope, u) {
		inspect = func(decoded image.Image) error {
			found, err := security.ScanQRCode(decoded)
			if err != nil {
				return fmt.Errorf("%w：%w", imaging.ErrImageLimit, err)
			}
			if found {
				return fmt.Errorf("检测到图片包含二维码，当前禁止上传带二维码的图片")
			}
			return nil
		}
	}

	isAdmin := u != nil && u.Role == "admin"

	// Resolve target storage strategy
	var st *model.Strategy
	var err error
	targetStrategyID := ov.StrategyID
	if ov.fetched && targetStrategyID < 0 {
		return nil, errors.New("指定的存储策略不可用")
	}
	if targetStrategyID <= 0 && u != nil && u.DefaultStrategyID > 0 {
		targetStrategyID = u.DefaultStrategyID
	}
	if targetStrategyID > 0 {
		st, err = s.store.GetStrategy(targetStrategyID)
		if err != nil || (st.AdminOnly && !isAdmin) {
			if ov.fetched {
				return nil, errors.New("指定的存储策略不可用")
			}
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
	if !ov.fetched && albumID > 0 {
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

	limits := imageLimits(resources)
	// Reject impossible geometry before waiting. Multipart data over 64 KiB
	// stays on the existing temporary file until we hold the decoder slot.
	if file != nil {
		if err := imaging.ValidateHeader(file, int(size), limits); err != nil {
			return nil, err
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
	} else if err := imaging.ValidateUpload(raw, limits); err != nil {
		return nil, err
	}
	procOpts := imaging.ProcessOptions{
		Limits:        limits,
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

	proc, err := func() (*imaging.ProcessedResult, error) {
		release, err := s.imageGate().acquire(ctx, resources, ov.progress)
		if err != nil {
			return nil, err
		}
		defer release()
		if file != nil {
			raw = make([]byte, size)
			if _, err := io.ReadFull(file, raw); err != nil {
				return nil, err
			}
		}
		return imaging.ProcessImageContext(ctx, raw, procOpts, inspect)
	}()
	if err != nil {
		return nil, err
	}
	release, err := tryImageIO(ctx, s.imageGate().storing)
	if err != nil {
		return nil, err
	}

	defer release()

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

	if u != nil {
		current, err := s.store.GetUserByID(u.ID)
		if err != nil {
			return nil, err
		}
		if current.QuotaBytes > 0 && int64(max(len(proc.Data), len(raw))) > current.QuotaBytes-current.UsedBytes {
			return nil, fmt.Errorf("您的存储配额不足")
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	slug := db.RandomSlug(26)
	now := time.Now()
	originBase := strings.TrimSuffix(filepath.Base(filename), filepath.Ext(filename))
	relPath := expandPathTemplate(cfg.PathTemplate, now, slug, proc.MD5, originBase, proc.Extension)
	cleanRel, err := storage.CleanRelPath(relPath)
	if err != nil {
		cleanRel = fmt.Sprintf("%s/%s.%s", now.Format("2006/01/02"), slug, proc.Extension)
	}

	// Never let a constant template, original name or content hash select a
	// shared object: rollback is allowed to remove only this upload's bytes.
	if !strings.Contains(filepath.Base(cleanRel), slug) {
		suffix := filepath.Ext(cleanRel)
		cleanRel = strings.TrimSuffix(cleanRel, suffix) + "-" + slug + suffix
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

	if err := s.commitUploadSource(ctx, img, !convertWebP, ov); err != nil {
		if errors.Is(err, db.ErrImageCommitUnknown) {
			return nil, err
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_ = drv.Delete(cleanup, cleanRel)
		_ = os.Remove(filepath.Join(thumbsDir, slug+".webp"))
		return nil, fmt.Errorf("保存图片元数据失败: %w", err)
	}

	s.populateLinks(base, activeImageOrigin(cfg), img, map[int64]model.Strategy{st.ID: *st})
	return img, nil
}

func (s *Server) DeleteImagesAndFiles(ctx context.Context, keys []string, u *model.User) (int, error) {
	targets, err := s.store.PopImagesForDelete(keys, u.ID, u.Role == "admin")
	if err != nil {
		return 0, err
	}
	s.cleanupDeletedImages(ctx, targets)
	return len(targets), nil
}

func (s *Server) cleanupDeletedImages(ctx context.Context, targets []model.Image) {
	if len(targets) == 0 {
		return
	}
	s.noteImages("delete", targets)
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
}
