package server

import (
	"io"
	"mime"
	"net/http"
	"path"
	"strings"
)

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	// Image & Thumbnail delivery
	mux.HandleFunc("GET /i/", s.handleServeImage)
	mux.HandleFunc("HEAD /i/", s.handleServeImage)
	mux.HandleFunc("GET /t/", s.handleServeThumbnail)
	mux.HandleFunc("HEAD /t/", s.handleServeThumbnail)

	// Lsky Pro v2 Drop-in Compatible API (/api/v1/*)
	mux.HandleFunc("POST /api/v1/tokens", s.handleV1CreateToken)
	mux.HandleFunc("DELETE /api/v1/tokens", s.handleV1ClearTokens)
	mux.HandleFunc("POST /api/v1/upload", s.handleV1Upload)
	mux.HandleFunc("GET /api/v1/profile", s.handleV1Profile)
	mux.HandleFunc("GET /api/v1/strategies", s.handleV1Strategies)
	mux.HandleFunc("GET /api/v1/images", s.handleV1Images)
	mux.HandleFunc("DELETE /api/v1/images/{key}", s.handleV1DeleteImage)
	mux.HandleFunc("GET /api/v1/albums", s.handleV1Albums)
	mux.HandleFunc("DELETE /api/v1/albums/{id}", s.handleV1DeleteAlbum)

	// Public & Auth SPA API
	mux.HandleFunc("GET /api/app/bootstrap", s.handleBootstrap)
	mux.HandleFunc("GET /api/app/captcha", s.handleGetCaptcha)
	mux.HandleFunc("POST /api/app/setup", s.handleSetup)
	mux.HandleFunc("POST /api/app/login", s.handleLogin)
	mux.HandleFunc("POST /api/app/logout", s.handleLogout)
	mux.HandleFunc("POST /api/app/register/send-code", s.handleSendRegisterCode)
	mux.HandleFunc("POST /api/app/register", s.handleRegister)
	mux.HandleFunc("GET /api/public/shares/{code}", s.handlePublicGetShare)
	mux.HandleFunc("POST /api/public/shares/{code}/unlock", s.handlePublicUnlockShare)

	// Authenticated User SPA API
	mux.HandleFunc("POST /api/app/upload", s.handleAppUpload)
	mux.HandleFunc("POST /api/app/upload-url", s.handleAppUploadURL)
	mux.HandleFunc("GET /api/app/stats", s.handleStats)
	mux.HandleFunc("GET /api/app/images", s.handleListImages)
	mux.HandleFunc("PATCH /api/app/images/batch", s.handleBatchImages)
	mux.HandleFunc("POST /api/app/images/delete", s.handleDeleteImages)

	mux.HandleFunc("GET /api/app/albums", s.handleListAlbums)
	mux.HandleFunc("POST /api/app/albums", s.handleCreateAlbum)
	mux.HandleFunc("PUT /api/app/albums/{id}", s.handleUpdateAlbum)
	mux.HandleFunc("DELETE /api/app/albums/{id}", s.handleDeleteAlbum)

	mux.HandleFunc("GET /api/app/shares", s.handleListShares)
	mux.HandleFunc("POST /api/app/shares", s.handleCreateShare)
	mux.HandleFunc("DELETE /api/app/shares/{id}", s.handleDeleteShare)

	mux.HandleFunc("GET /api/app/tokens", s.handleListTokens)
	mux.HandleFunc("POST /api/app/tokens", s.handleCreateToken)
	mux.HandleFunc("DELETE /api/app/tokens/{id}", s.handleDeleteToken)
	mux.HandleFunc("POST /api/app/tg/bind-code", s.handleCreateTGBindCode)
	mux.HandleFunc("DELETE /api/app/tg/unbind", s.handleUnbindTG)

	mux.HandleFunc("PUT /api/app/profile/preferences", s.handleUpdatePreferences)
	mux.HandleFunc("PUT /api/app/profile/password", s.handleUpdatePassword)

	// Admin SPA API
	mux.HandleFunc("GET /api/app/admin/gallery-users", s.handleAdminGalleryUsers)
	mux.HandleFunc("POST /api/app/admin/block-ip", s.handleAdminBlockIP)
	mux.HandleFunc("GET /api/app/admin/settings", s.handleAdminGetSettings)
	mux.HandleFunc("GET /api/app/admin/image-resources", s.handleImageResources)
	mux.HandleFunc("PUT /api/app/admin/image-resources", s.handleImageResources)
	mux.HandleFunc("GET /api/app/upload-status/{id}", s.handleUploadStatus)
	mux.HandleFunc("GET /api/app/admin/proxy", s.handleProxyInfo)
	mux.HandleFunc("POST /api/app/admin/proxy/verify", s.handleProxyVerify)
	mux.HandleFunc("POST /api/app/admin/proxy/preview", s.handleProxyPreview)
	mux.HandleFunc("POST /api/app/admin/proxy/cloudflare", s.handleProxyUpdate)
	mux.HandleFunc("PUT /api/app/admin/settings", s.handleAdminSaveSettings)
	mux.HandleFunc("PUT /api/app/admin/tg/policy", s.handleTGAdminPolicy)
	mux.HandleFunc("POST /api/app/admin/tg/confirm", s.handleTGAdminConfirm)
	mux.HandleFunc("POST /api/app/admin/test-smtp", s.handleAdminTestSMTP)
	mux.HandleFunc("POST /api/app/admin/test-aimod", s.handleAdminTestAIMod)
	mux.HandleFunc("POST /api/app/admin/watermark-logo", s.handleAdminUploadWatermarkLogo)

	mux.HandleFunc("GET /api/app/admin/strategies", s.handleAdminListStrategies)
	mux.HandleFunc("POST /api/app/admin/strategies", s.handleAdminSaveStrategy)
	mux.HandleFunc("POST /api/app/admin/strategies/test", s.handleAdminTestStrategy)
	mux.HandleFunc("DELETE /api/app/admin/strategies/{id}", s.handleAdminDeleteStrategy)

	mux.HandleFunc("GET /api/app/admin/users", s.handleAdminListUsers)
	mux.HandleFunc("POST /api/app/admin/users", s.handleAdminCreateUser)
	mux.HandleFunc("PUT /api/app/admin/users/{id}", s.handleAdminUpdateUser)
	mux.HandleFunc("DELETE /api/app/admin/users/{id}", s.handleAdminDeleteUser)

	mux.HandleFunc("GET /api/app/admin/invites", s.handleAdminListInvites)
	mux.HandleFunc("POST /api/app/admin/invites", s.handleAdminCreateInvite)
	mux.HandleFunc("DELETE /api/app/admin/invites/{id}", s.handleAdminDeleteInvite)

	mux.HandleFunc("GET /api/app/admin/db-info", s.handleAdminDBInfo)
	mux.HandleFunc("POST /api/app/admin/migrate-mysql", s.handleAdminMigrateMySQL)
	mux.HandleFunc("GET /api/app/admin/backup", s.handleAdminBackup)

	// Embedded Vue 3 SPA & Static Assets
	mux.HandleFunc("GET /", s.handleSPA)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/public/shares/") || r.URL.Path == "/api/app/shares" ||
			strings.HasPrefix(r.URL.Path, "/api/app/shares/") || strings.HasPrefix(r.URL.Path, "/s/") {
			w.Header().Set("Cache-Control", "private, no-store")
		}
		cfg, err := s.store.ReadSettings()
		if err != nil {
			w.Header().Set("Cache-Control", "private, no-store")
			http.Error(w, "Service Unavailable", http.StatusServiceUnavailable)
			return
		}
		if s.routeImageHost(w, r, cfg) {
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/v1/") {
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Accept")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		mux.ServeHTTP(w, s.withNetwork(r, cfg))
	})
}

func (s *Server) handleSPA(w http.ResponseWriter, r *http.Request) {
	if s.webFS == nil {
		http.Error(w, "Frontend not built", http.StatusServiceUnavailable)
		return
	}
	reqPath := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	if reqPath == "" {
		reqPath = "index.html"
	}

	f, err := s.webFS.Open(reqPath)
	if err != nil {
		// Fallback to index.html for client-side routes (/s/:code, /setup, etc.)
		f, err = s.webFS.Open("index.html")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		reqPath = "index.html"
	}
	defer f.Close()

	if stat, err := f.Stat(); err == nil && stat.IsDir() {
		f.Close()
		f, err = s.webFS.Open("index.html")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		reqPath = "index.html"
	}

	ext := path.Ext(reqPath)
	ct := mime.TypeByExtension(ext)
	if ct == "" {
		switch ext {
		case ".js":
			ct = "application/javascript; charset=utf-8"
		case ".css":
			ct = "text/css; charset=utf-8"
		case ".svg":
			ct = "image/svg+xml"
		default:
			ct = "text/html; charset=utf-8"
		}
	}
	w.Header().Set("Content-Type", ct)
	if strings.HasPrefix(reqPath, "assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else if w.Header().Get("Cache-Control") == "" {
		w.Header().Set("Cache-Control", "no-cache")
	}
	_, _ = io.Copy(w, f)
}
