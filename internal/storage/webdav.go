package storage

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"lsky-lite/internal/model"
)

type WebDAVDriver struct {
	BaseURL  string
	User     string
	Password string
	RootDir  string
	client   *http.Client
}

func NewWebDAVDriver(cfg model.StrategyConfig) (*WebDAVDriver, error) {
	u := strings.TrimRight(strings.TrimSpace(cfg.WebDAVURL), "/")
	if u == "" {
		return nil, fmt.Errorf("WebDAV 地址不能为空")
	}
	if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		u = "https://" + u
	}
	return &WebDAVDriver{
		BaseURL:  u,
		User:     strings.TrimSpace(cfg.WebDAVUser),
		Password: cfg.WebDAVPassword,
		RootDir:  strings.Trim(strings.TrimSpace(cfg.WebDAVRoot), "/"),
		client:   &http.Client{Timeout: 60 * time.Second},
	}, nil
}

func (d *WebDAVDriver) fullRel(relPath string) (string, error) {
	clean, err := CleanRelPath(relPath)
	if err != nil {
		return "", err
	}
	if d.RootDir != "" {
		return path.Join(d.RootDir, clean), nil
	}
	return clean, nil
}

func (d *WebDAVDriver) buildURL(rel string) string {
	parts := strings.Split(strings.Trim(rel, "/"), "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return d.BaseURL + "/" + strings.Join(parts, "/")
}

func (d *WebDAVDriver) doReq(ctx context.Context, method, targetURL string, body io.Reader, length int64, contentType string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, targetURL, body)
	if err != nil {
		return nil, err
	}
	if length >= 0 {
		req.ContentLength = length
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if d.User != "" || d.Password != "" {
		req.SetBasicAuth(d.User, d.Password)
	}
	return d.client.Do(req)
}

func (d *WebDAVDriver) ensureDirs(ctx context.Context, relFile string) error {
	dir := path.Dir(relFile)
	if dir == "." || dir == "/" || dir == "" {
		return nil
	}
	segs := strings.Split(strings.Trim(dir, "/"), "/")
	cur := ""
	for _, s := range segs {
		if cur == "" {
			cur = s
		} else {
			cur = cur + "/" + s
		}
		resp, err := d.doReq(ctx, "MKCOL", d.buildURL(cur)+"/", nil, 0, "")
		if err != nil {
			return err
		}
		resp.Body.Close()
		// 201 Created or 405 Method Not Allowed (already exists) are both OK
	}
	return nil
}

func (d *WebDAVDriver) Put(ctx context.Context, relPath string, data []byte, contentType string) error {
	rel, err := d.fullRel(relPath)
	if err != nil {
		return err
	}
	if err := d.ensureDirs(ctx, rel); err != nil {
		return err
	}
	resp, err := d.doReq(ctx, http.MethodPut, d.buildURL(rel), bytes.NewReader(data), int64(len(data)), contentType)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("WebDAV PUT 失败 (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

func (d *WebDAVDriver) Get(ctx context.Context, relPath string) (io.ReadCloser, error) {
	rel, err := d.fullRel(relPath)
	if err != nil {
		return nil, err
	}
	resp, err := d.doReq(ctx, http.MethodGet, d.buildURL(rel), nil, -1, "")
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		resp.Body.Close()
		return nil, fmt.Errorf("WebDAV GET 失败 (HTTP %d)", resp.StatusCode)
	}
	return resp.Body, nil
}

func (d *WebDAVDriver) Delete(ctx context.Context, relPath string) error {
	rel, err := d.fullRel(relPath)
	if err != nil {
		return err
	}
	resp, err := d.doReq(ctx, http.MethodDelete, d.buildURL(rel), nil, 0, "")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode != http.StatusNotFound {
		return fmt.Errorf("WebDAV DELETE 失败 (HTTP %d)", resp.StatusCode)
	}
	return nil
}

func (d *WebDAVDriver) Test(ctx context.Context) error {
	probe := ".lsky_lite_probe"
	if err := d.Put(ctx, probe, []byte("ok"), "text/plain"); err != nil {
		return err
	}
	rc, err := d.Get(ctx, probe)
	if err != nil {
		return err
	}
	_ = rc.Close()
	return d.Delete(ctx, probe)
}
