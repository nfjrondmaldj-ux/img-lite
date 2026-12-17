package storage

import (
	"context"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"strings"

	"lsky-lite/internal/model"
)

type Driver interface {
	Put(ctx context.Context, relPath string, data []byte, contentType string) error
	Get(ctx context.Context, relPath string) (io.ReadCloser, error)
	Delete(ctx context.Context, relPath string) error
	Test(ctx context.Context) error
}

func CleanRelPath(p string) (string, error) {
	p = strings.ReplaceAll(p, "\\", "/")
	p = strings.TrimLeft(p, "/")
	cleaned := path.Clean(p)
	if cleaned == "." || cleaned == "/" || strings.HasPrefix(cleaned, "../") || strings.Contains(cleaned, "/../") {
		return "", fmt.Errorf("非法存储路径: %s", p)
	}
	return cleaned, nil
}

func NewDriver(st model.Strategy, dataDir string) (Driver, error) {
	switch st.Driver {
	case "local":
		root := strings.TrimSpace(st.Config.LocalRoot)
		if root == "" {
			root = filepath.Join(dataDir, "uploads")
		}
		return &LocalDriver{Root: root}, nil
	case "s3":
		return NewS3Driver(st.Config)
	case "sftp":
		return NewSFTPDriver(st.Config)
	case "webdav":
		return NewWebDAVDriver(st.Config)
	default:
		return nil, fmt.Errorf("未知存储驱动类型: %s", st.Driver)
	}
}
