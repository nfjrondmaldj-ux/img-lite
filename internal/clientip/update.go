package clientip

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// Update serializes writers. Readers use the old, immutable snapshot until both
// families are validated and the replacement file is committed.
func (s *Resolver) Update(ctx context.Context) error {
	if !s.update.TryLock() {
		return errors.New("Cloudflare 网段正在更新，请稍后重试")
	}
	defer s.update.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.file == "" {
		return errors.New("未指定 Cloudflare 网段存储目录")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	client := &http.Client{Transport: s.transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	v4, err := fetch(ctx, client, "https://www.cloudflare.com/ips-v4")
	if err != nil {
		return err
	}
	v6, err := fetch(ctx, client, "https://www.cloudflare.com/ips-v6")
	if err != nil {
		return err
	}
	r := ranges{V4: v4, V6: v6, UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	next, err := r.parse()
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := save(s.file, r); err != nil {
		return fmt.Errorf("保存 Cloudflare 网段失败: %w", err)
	}
	s.current.Store(next)
	return nil
}

func fetch(ctx context.Context, client *http.Client, url string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("Cloudflare 网段下载失败：HTTP %d", resp.StatusCode)
	}
	b, err := readLimited(resp.Body, maxFeed)
	return string(b), err
}

const maxFeed = 16 << 10

func readLimited(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if int64(len(b)) > limit {
		return nil, errors.New("Cloudflare 网段数据过大")
	}
	return b, err
}

func load(path string) (*snapshot, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := readLimited(f, 8*maxFeed)
	if err != nil {
		return nil, err
	}
	var r ranges
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	if _, err := time.Parse(time.RFC3339Nano, r.UpdatedAt); err != nil {
		return nil, err
	}
	return r.parse()
}

func save(path string, r ranges) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".cloudflare-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = json.NewEncoder(f).Encode(r); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}
