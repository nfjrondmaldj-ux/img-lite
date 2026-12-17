package storage

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type LocalDriver struct {
	Root string
}

func (d *LocalDriver) fullPath(rel string) (string, error) {
	clean, err := CleanRelPath(rel)
	if err != nil {
		return "", err
	}
	absRoot, err := filepath.Abs(d.Root)
	if err != nil {
		return "", err
	}
	target := filepath.Join(absRoot, filepath.FromSlash(clean))
	if !strings.HasPrefix(target, absRoot+string(os.PathSeparator)) && target != absRoot {
		return "", fmt.Errorf("路径越界访问拒绝")
	}
	return target, nil
}

func (d *LocalDriver) Put(_ context.Context, relPath string, data []byte, _ string) error {
	fp, err := d.fullPath(relPath)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(fp), 0755); err != nil {
		return err
	}
	return os.WriteFile(fp, data, 0644)
}

func (d *LocalDriver) Get(_ context.Context, relPath string) (io.ReadCloser, error) {
	fp, err := d.fullPath(relPath)
	if err != nil {
		return nil, err
	}
	return os.Open(fp)
}

func (d *LocalDriver) Delete(_ context.Context, relPath string) error {
	fp, err := d.fullPath(relPath)
	if err != nil {
		return err
	}
	err = os.Remove(fp)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func (d *LocalDriver) Test(ctx context.Context) error {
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
