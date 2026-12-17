package storage

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strings"
	"time"

	"lsky-lite/internal/model"
)

type S3Driver struct {
	Endpoint       string
	Region         string
	Bucket         string
	AccessKey      string
	SecretKey      string
	ForcePathStyle bool
	BasePrefix     string
	client         *http.Client
}

func NewS3Driver(cfg model.StrategyConfig) (*S3Driver, error) {
	ep := strings.TrimSpace(cfg.Endpoint)
	if ep == "" {
		return nil, fmt.Errorf("S3 Endpoint 不能为空")
	}
	if !strings.HasPrefix(ep, "http://") && !strings.HasPrefix(ep, "https://") {
		ep = "https://" + ep
	}
	ep = strings.TrimRight(ep, "/")
	bucket := strings.TrimSpace(cfg.Bucket)
	if bucket == "" {
		return nil, fmt.Errorf("S3 Bucket 不能为空")
	}
	ak := strings.TrimSpace(cfg.AccessKey)
	sk := strings.TrimSpace(cfg.SecretKey)
	if ak == "" || sk == "" {
		return nil, fmt.Errorf("S3 AccessKey / SecretKey 不能为空")
	}
	region := strings.TrimSpace(cfg.Region)
	if region == "" {
		region = "auto"
	}
	return &S3Driver{
		Endpoint:       ep,
		Region:         region,
		Bucket:         bucket,
		AccessKey:      ak,
		SecretKey:      sk,
		ForcePathStyle: cfg.ForcePathStyle,
		BasePrefix:     strings.Trim(strings.TrimSpace(cfg.BasePrefix), "/"),
		client:         &http.Client{Timeout: 60 * time.Second},
	}, nil
}

func (d *S3Driver) objectKey(relPath string) (string, error) {
	clean, err := CleanRelPath(relPath)
	if err != nil {
		return "", err
	}
	if d.BasePrefix != "" {
		return path.Join(d.BasePrefix, clean), nil
	}
	return clean, nil
}

func (d *S3Driver) buildURL(objKey string) (*url.URL, error) {
	u, err := url.Parse(d.Endpoint)
	if err != nil {
		return nil, err
	}
	escapedParts := strings.Split(objKey, "/")
	for i := range escapedParts {
		escapedParts[i] = url.PathEscape(escapedParts[i])
	}
	rawEscapedKey := strings.Join(escapedParts, "/")

	if d.ForcePathStyle {
		basePath := strings.TrimRight(u.Path, "/")
		u.Path = basePath + "/" + d.Bucket + "/" + objKey
		u.RawPath = basePath + "/" + url.PathEscape(d.Bucket) + "/" + rawEscapedKey
	} else {
		if !strings.HasPrefix(u.Host, d.Bucket+".") {
			u.Host = d.Bucket + "." + u.Host
		}
		basePath := strings.TrimRight(u.Path, "/")
		u.Path = basePath + "/" + objKey
		u.RawPath = basePath + "/" + rawEscapedKey
	}
	return u, nil
}

func hmacSHA256(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (d *S3Driver) signRequest(req *http.Request, payloadHash string) {
	now := time.Now().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")

	req.Header.Set("Host", req.URL.Host)
	req.Header.Set("x-amz-date", amzDate)
	req.Header.Set("x-amz-content-sha256", payloadHash)

	signedHeaders := []string{"host", "x-amz-content-sha256", "x-amz-date"}
	if req.Header.Get("Content-Type") != "" {
		signedHeaders = append(signedHeaders, "content-type")
	}
	sort.Strings(signedHeaders)

	var canonHeaders strings.Builder
	for _, h := range signedHeaders {
		var val string
		if h == "host" {
			val = req.URL.Host
		} else {
			val = strings.TrimSpace(req.Header.Get(h))
		}
		canonHeaders.WriteString(h + ":" + val + "\n")
	}

	canonURI := req.URL.EscapedPath()
	if canonURI == "" {
		canonURI = "/"
	}
	canonQuery := req.URL.Query().Encode()
	signedHeadersStr := strings.Join(signedHeaders, ";")

	canonReq := strings.Join([]string{
		req.Method,
		canonURI,
		canonQuery,
		canonHeaders.String(),
		signedHeadersStr,
		payloadHash,
	}, "\n")

	credScope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, d.Region)
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		credScope,
		sha256Hex([]byte(canonReq)),
	}, "\n")

	kDate := hmacSHA256([]byte("AWS4"+d.SecretKey), dateStamp)
	kRegion := hmacSHA256(kDate, d.Region)
	kService := hmacSHA256(kRegion, "s3")
	kSigning := hmacSHA256(kService, "aws4_request")
	signature := hex.EncodeToString(hmacSHA256(kSigning, stringToSign))

	authHeader := fmt.Sprintf(
		"AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		d.AccessKey, credScope, signedHeadersStr, signature,
	)
	req.Header.Set("Authorization", authHeader)
}

func (d *S3Driver) Put(ctx context.Context, relPath string, data []byte, contentType string) error {
	key, err := d.objectKey(relPath)
	if err != nil {
		return err
	}
	u, err := d.buildURL(key)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u.String(), bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.ContentLength = int64(len(data))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	d.signRequest(req, sha256Hex(data))

	resp, err := d.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("S3 PUT 失败 (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func (d *S3Driver) Get(ctx context.Context, relPath string) (io.ReadCloser, error) {
	key, err := d.objectKey(relPath)
	if err != nil {
		return nil, err
	}
	u, err := d.buildURL(key)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	d.signRequest(req, sha256Hex(nil))

	resp, err := d.client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		resp.Body.Close()
		return nil, fmt.Errorf("S3 GET 失败 (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return resp.Body, nil
}

func (d *S3Driver) Delete(ctx context.Context, relPath string) error {
	key, err := d.objectKey(relPath)
	if err != nil {
		return err
	}
	u, err := d.buildURL(key)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, u.String(), nil)
	if err != nil {
		return err
	}
	d.signRequest(req, sha256Hex(nil))

	resp, err := d.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode != http.StatusNotFound {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("S3 DELETE 失败 (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func (d *S3Driver) Test(ctx context.Context) error {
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
