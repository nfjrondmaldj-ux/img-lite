package server

import (
	"encoding/json"
	"math"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"img-lite/internal/db"
	"img-lite/internal/model"
)

func writeV1OK(w http.ResponseWriter, msg string, data any) {
	if msg == "" {
		msg = "success"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  true,
		"message": msg,
		"data":    data,
	})
}

func writeV1Err(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{
		"status":  false,
		"message": msg,
		"data":    map[string]any{},
	})
}

func formatV1Image(img model.Image) map[string]any {
	perm := 1
	if img.Visibility == "private" {
		perm = 0
	}
	t := time.Unix(img.CreatedAt, 0)
	return map[string]any{
		"key":         img.Key,
		"name":        filepath.Base(img.StoredPath),
		"pathname":    img.StoredPath,
		"origin_name": img.OriginName,
		"size":        math.Round(float64(img.SizeBytes)/1024.0*100) / 100, // KB per Lsky Pro v2 spec
		"mimetype":    img.MimeType,
		"extension":   img.Extension,
		"md5":         img.MD5,
		"sha1":        img.SHA1,
		"width":       img.Width,
		"height":      img.Height,
		"permission":  perm,
		"links": map[string]any{
			"url":                img.Links.URL,
			"html":               img.Links.HTML,
			"bbcode":             img.Links.BBCode,
			"markdown":           img.Links.Markdown,
			"markdown_with_link": img.Links.MarkdownWithLink,
			"thumbnail_url":      img.Links.ThumbnailURL,
		},
		"human_date": t.Format("2006-01-02 15:04:05"),
		"date":       t.Format("2006-01-02 15:04:05"),
	}
}

// POST /api/v1/tokens
func (s *Server) handleV1CreateToken(w http.ResponseWriter, r *http.Request) {
	ip := s.network(r).client.IP
	if !s.checkLoginRateLimit(ip) {
		writeV1Err(w, http.StatusTooManyRequests, "登录尝试过于频繁，请 10 分钟后再试")
		return
	}

	var login, password string
	ct := r.Header.Get("Content-Type")
	if strings.Contains(ct, "application/json") {
		var body struct {
			Email    string `json:"email"`
			Username string `json:"username"`
			Password string `json:"password"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		login = body.Email
		if login == "" {
			login = body.Username
		}
		password = body.Password
	} else {
		_ = r.ParseMultipartForm(4 << 20)
		login = r.FormValue("email")
		if login == "" {
			login = r.FormValue("username")
		}
		password = r.FormValue("password")
	}

	u, err := s.store.GetUserByLogin(login)
	if err != nil || u.Status != "active" || bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)) != nil {
		s.recordLoginFailure(ip)
		writeV1Err(w, http.StatusUnauthorized, "账号或密码错误")
		return
	}
	s.clearLoginFailures(ip)

	rawTok, _, err := s.store.CreateAPIToken(u.ID, "API 登录签发 ("+time.Now().Format("01-02 15:04")+")")
	if err != nil {
		writeV1Err(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeV1OK(w, "success", map[string]any{
		"token": rawTok,
	})
}

// DELETE /api/v1/tokens
func (s *Server) handleV1ClearTokens(w http.ResponseWriter, r *http.Request) {
	u := s.currentUser(r)
	if u == nil {
		writeV1Err(w, http.StatusUnauthorized, "未授权")
		return
	}
	tokens, _ := s.store.ListAPITokens(u.ID)
	for _, t := range tokens {
		_ = s.store.DeleteAPIToken(t.ID, u.ID)
	}
	writeV1OK(w, "success", map[string]any{})
}

// POST /api/v1/upload
func (s *Server) handleV1Upload(w http.ResponseWriter, r *http.Request) {
	u, anonymous := s.uploadIdentity(r)
	cfg := s.store.GetSettings()
	if u == nil && (!anonymous || !cfg.AllowGuestUpload) {
		writeV1Err(w, http.StatusUnauthorized, "请提供有效的 Bearer Token")
		return
	}

	release, err := tryImageIO(r.Context(), s.imageGate().receiving)
	if err != nil {
		writeV1Err(w, s.observeImageUploadFailure(err), err.Error())
		return
	}
	defer release()
	if err := parseImageForm(w, r, uploadByteLimit(cfg, u)); err != nil {
		writeV1Err(w, s.observeImageUploadFailure(err), "上传表单无效或文件过大")
		return
	}
	defer r.MultipartForm.RemoveAll()
	if err := s.verifyGuestUpload(r, cfg, u); err != nil {
		writeV1Err(w, http.StatusBadRequest, err.Error())
		return
	}
	fh := firstImageFile(r)
	if fh == nil {
		writeV1Err(w, http.StatusBadRequest, "缺少图片字段 file")
		return
	}

	stID, _ := strconv.ParseInt(r.FormValue("strategy_id"), 10, 64)
	alID, _ := strconv.ParseInt(r.FormValue("album_id"), 10, 64)

	// Note: PicList/PicGo lsky-uploader sends permission=0/1 expecting external forum links to remain accessible.
	// Only enforce strict HTTP-403 private visibility when visibility=private is explicitly requested.
	vis := "public"
	if strings.EqualFold(r.FormValue("visibility"), "private") {
		vis = "private"
	}
	var webpPtr *bool
	if v := r.FormValue("convert_webp"); v == "true" || v == "false" {
		b := v == "true"
		webpPtr = &b
	}

	img, err := s.handleCoreUpload(r.Context(), r, u, fh, UploadOverrides{
		StrategyID:  stID,
		AlbumID:     alID,
		Visibility:  vis,
		ConvertWebP: webpPtr,
	})
	if err != nil {
		writeV1Err(w, s.observeImageUploadFailure(err), err.Error())
		return
	}
	writeV1OK(w, "上传成功", formatV1Image(*img))
}

// GET /api/v1/profile
func (s *Server) handleV1Profile(w http.ResponseWriter, r *http.Request) {
	u := s.currentUser(r)
	if u == nil {
		writeV1Err(w, http.StatusUnauthorized, "未授权")
		return
	}
	st := s.store.GetStats(u)
	writeV1OK(w, "success", map[string]any{
		"username":   u.Username,
		"name":       u.Username,
		"email":      u.Email,
		"capacity":   float64(u.QuotaBytes) / 1024.0,
		"size":       float64(u.UsedBytes) / 1024.0,
		"url":        s.baseURL(r),
		"image_num":  st.UserImages,
		"album_num":  st.UserAlbums,
		"registered": time.Unix(u.CreatedAt, 0).Format("2006-01-02 15:04:05"),
	})
}

// GET /api/v1/strategies
func (s *Server) handleV1Strategies(w http.ResponseWriter, r *http.Request) {
	u := s.currentUser(r)
	isAdmin := u != nil && u.Role == "admin"
	list, err := s.store.ListStrategies(isAdmin)
	if err != nil {
		writeV1Err(w, http.StatusInternalServerError, err.Error())
		return
	}
	items := make([]map[string]any, 0, len(list))
	for _, st := range list {
		items = append(items, map[string]any{
			"id":   st.ID,
			"name": st.Name,
		})
	}
	writeV1OK(w, "success", map[string]any{
		"strategies": items,
	})
}

// GET /api/v1/images
func (s *Server) handleV1Images(w http.ResponseWriter, r *http.Request) {
	u := s.currentUser(r)
	if u == nil {
		writeV1Err(w, http.StatusUnauthorized, "未授权")
		return
	}
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	if page <= 0 {
		page = 1
	}
	perPage := 40
	alID, _ := strconv.ParseInt(q.Get("album_id"), 10, 64)
	kw := q.Get("keyword")

	imgs, total, err := s.store.ListImages(db.ImageFilter{
		UserID:  u.ID,
		AlbumID: alID,
		Keyword: kw,
		Page:    page,
		PerPage: perPage,
	})
	if err != nil {
		writeV1Err(w, http.StatusInternalServerError, err.Error())
		return
	}

	strategies, _ := s.store.ListStrategies(true)
	stMap := map[int64]model.Strategy{}
	for _, st := range strategies {
		stMap[st.ID] = st
	}

	formatted := make([]map[string]any, 0, len(imgs))
	for i := range imgs {
		s.PopulateImageLinks(r, &imgs[i], stMap)
		formatted = append(formatted, formatV1Image(imgs[i]))
	}
	lastPage := int((total + int64(perPage) - 1) / int64(perPage))
	if lastPage < 1 {
		lastPage = 1
	}
	writeV1OK(w, "success", map[string]any{
		"current_page": page,
		"last_page":    lastPage,
		"per_page":     perPage,
		"total":        total,
		"data":         formatted,
	})
}

// DELETE /api/v1/images/{key}
func (s *Server) handleV1DeleteImage(w http.ResponseWriter, r *http.Request) {
	u := s.currentUser(r)
	if u == nil {
		writeV1Err(w, http.StatusUnauthorized, "未授权")
		return
	}
	key := r.PathValue("key")
	if key == "" {
		writeV1Err(w, http.StatusBadRequest, "缺少图片 key")
		return
	}
	n, err := s.DeleteImagesAndFiles(r.Context(), []string{key}, u)
	if err != nil {
		writeV1Err(w, http.StatusInternalServerError, err.Error())
		return
	}
	if n == 0 {
		writeV1Err(w, http.StatusNotFound, "图片不存在或无权删除")
		return
	}
	writeV1OK(w, "删除成功", map[string]any{})
}

// GET /api/v1/albums
func (s *Server) handleV1Albums(w http.ResponseWriter, r *http.Request) {
	u := s.currentUser(r)
	if u == nil {
		writeV1Err(w, http.StatusUnauthorized, "未授权")
		return
	}
	albums, err := s.store.ListAlbums(u.ID)
	if err != nil {
		writeV1Err(w, http.StatusInternalServerError, err.Error())
		return
	}
	items := make([]map[string]any, 0, len(albums))
	for _, a := range albums {
		items = append(items, map[string]any{
			"id":        a.ID,
			"name":      a.Name,
			"intro":     a.Description,
			"image_num": a.ImageCount,
		})
	}
	writeV1OK(w, "success", map[string]any{
		"current_page": 1,
		"last_page":    1,
		"per_page":     len(items),
		"total":        len(items),
		"data":         items,
	})
}

// DELETE /api/v1/albums/{id}
func (s *Server) handleV1DeleteAlbum(w http.ResponseWriter, r *http.Request) {
	u := s.currentUser(r)
	if u == nil {
		writeV1Err(w, http.StatusUnauthorized, "未授权")
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err := s.store.DeleteAlbum(id, u.ID, u.Role == "admin"); err != nil {
		writeV1Err(w, http.StatusBadRequest, err.Error())
		return
	}
	writeV1OK(w, "删除成功", map[string]any{})
}
