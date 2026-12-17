package storage

import (
	"context"
	"fmt"
	"io"
	"net"
	"path"
	"strings"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"lsky-lite/internal/model"
)

type SFTPDriver struct {
	Host       string
	Port       int
	User       string
	AuthType   string
	Password   string
	PrivateKey string
	Passphrase string
	RootDir    string
}

func NewSFTPDriver(cfg model.StrategyConfig) (*SFTPDriver, error) {
	host := strings.TrimSpace(cfg.SFTPHost)
	user := strings.TrimSpace(cfg.SFTPUser)
	if host == "" || user == "" {
		return nil, fmt.Errorf("SFTP 主机和用户名不能为空")
	}
	port := cfg.SFTPPort
	if port <= 0 {
		port = 22
	}
	root := strings.TrimSpace(cfg.SFTPRoot)
	if root == "" {
		root = "/var/uploads"
	}
	return &SFTPDriver{
		Host:       host,
		Port:       port,
		User:       user,
		AuthType:   cfg.SFTPAuthType,
		Password:   cfg.SFTPPassword,
		PrivateKey: cfg.SFTPPrivateKey,
		Passphrase: cfg.SFTPPassphrase,
		RootDir:    root,
	}, nil
}

func (d *SFTPDriver) dial(ctx context.Context) (*ssh.Client, *sftp.Client, error) {
	var authMethods []ssh.AuthMethod
	if d.AuthType == "key" || strings.TrimSpace(d.PrivateKey) != "" {
		var signer ssh.Signer
		var err error
		if d.Passphrase != "" {
			signer, err = ssh.ParsePrivateKeyWithPassphrase([]byte(d.PrivateKey), []byte(d.Passphrase))
		} else {
			signer, err = ssh.ParsePrivateKey([]byte(d.PrivateKey))
		}
		if err != nil {
			return nil, nil, fmt.Errorf("解析 SFTP 私钥失败: %w", err)
		}
		authMethods = append(authMethods, ssh.PublicKeys(signer))
	}
	if d.Password != "" {
		authMethods = append(authMethods, ssh.Password(d.Password))
	}
	if len(authMethods) == 0 {
		return nil, nil, fmt.Errorf("请配置 SFTP 密码或私钥")
	}

	sshCfg := &ssh.ClientConfig{
		User:            d.User,
		Auth:            authMethods,
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         15 * time.Second,
	}

	addr := fmt.Sprintf("%s:%d", d.Host, d.Port)
	var dialer net.Dialer
	dialer.Timeout = 15 * time.Second
	rawConn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, nil, err
	}
	c, chans, reqs, err := ssh.NewClientConn(rawConn, addr, sshCfg)
	if err != nil {
		rawConn.Close()
		return nil, nil, err
	}
	sshClient := ssh.NewClient(c, chans, reqs)
	sftpClient, err := sftp.NewClient(sshClient)
	if err != nil {
		sshClient.Close()
		return nil, nil, err
	}
	return sshClient, sftpClient, nil
}

func (d *SFTPDriver) remotePath(rel string) (string, error) {
	clean, err := CleanRelPath(rel)
	if err != nil {
		return "", err
	}
	return path.Join(d.RootDir, clean), nil
}

func (d *SFTPDriver) Put(ctx context.Context, relPath string, data []byte, _ string) error {
	rp, err := d.remotePath(relPath)
	if err != nil {
		return err
	}
	sshCli, sftpCli, err := d.dial(ctx)
	if err != nil {
		return err
	}
	defer sshCli.Close()
	defer sftpCli.Close()

	if err := sftpCli.MkdirAll(path.Dir(rp)); err != nil {
		return fmt.Errorf("创建远程目录失败: %w", err)
	}
	f, err := sftpCli.Create(rp)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

type sftpReadCloser struct {
	f       *sftp.File
	sftpCli *sftp.Client
	sshCli  *ssh.Client
}

func (r *sftpReadCloser) Read(p []byte) (int, error) {
	return r.f.Read(p)
}

func (r *sftpReadCloser) Close() error {
	err := r.f.Close()
	_ = r.sftpCli.Close()
	_ = r.sshCli.Close()
	return err
}

func (d *SFTPDriver) Get(ctx context.Context, relPath string) (io.ReadCloser, error) {
	rp, err := d.remotePath(relPath)
	if err != nil {
		return nil, err
	}
	sshCli, sftpCli, err := d.dial(ctx)
	if err != nil {
		return nil, err
	}
	f, err := sftpCli.Open(rp)
	if err != nil {
		sftpCli.Close()
		sshCli.Close()
		return nil, err
	}
	return &sftpReadCloser{f: f, sftpCli: sftpCli, sshCli: sshCli}, nil
}

func (d *SFTPDriver) Delete(ctx context.Context, relPath string) error {
	rp, err := d.remotePath(relPath)
	if err != nil {
		return err
	}
	sshCli, sftpCli, err := d.dial(ctx)
	if err != nil {
		return err
	}
	defer sshCli.Close()
	defer sftpCli.Close()

	err = sftpCli.Remove(rp)
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "not exist") {
		return nil
	}
	return err
}

func (d *SFTPDriver) Test(ctx context.Context) error {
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
