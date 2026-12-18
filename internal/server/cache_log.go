package server

import (
	"encoding/json"
	"img-lite/internal/model"
	"img-lite/internal/siteurl"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Best-effort operator journal, not an assertion that a CDN was purged.
var journalMu sync.Mutex

func (s *Server) notePurge(reason string, urls []string) {
	journalMu.Lock()
	defer journalMu.Unlock()
	if err := appendPurge(filepath.Join(s.store.DataDir(), "cache-purge.jsonl"), reason, urls); err != nil {
		log.Print("缓存清理日志写入失败，请手动核对缓存")
	}
}
func appendPurge(path, reason string, urls []string) error {
	if fi, err := os.Lstat(path); err == nil {
		if !fi.Mode().IsRegular() || fi.Mode().Perm()&0077 != 0 {
			return os.ErrPermission
		}
		if fi.Size() >= 4<<20 {
			if err := os.Rename(path, path+".1"); err != nil {
				return err
			}
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	err = json.NewEncoder(f).Encode(map[string]any{"time": time.Now().UTC(), "reason": reason, "urls": urls})
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}
func (s *Server) noteImages(reason string, imgs []model.Image) {
	if len(imgs) == 0 {
		return
	}
	cfg := s.store.GetSettings()
	base, _ := siteurl.Normalize(cfg.SiteURL)
	sts, _ := s.store.ListStrategies(true)
	direct := map[int64]string{}
	for _, st := range sts {
		if st.URLMode != "direct" {
			continue
		}
		u, err := url.Parse(st.CustomDomain)
		if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			continue
		}
		if _, err := siteurl.Normalize(u.Scheme + "://" + u.Host); err == nil {
			direct[st.ID] = strings.TrimRight(u.String(), "/")
		}
	}
	for _, img := range imgs {
		path := "/" + strings.TrimLeft(img.StoredPath, "/")
		urls := []string{base + "/i" + path, base + "/t/" + img.Key + ".webp"}
		if !domainOff(cfg.ImageDomainMode) && validOrigins(cfg) {
			urls = append(urls, cfg.ImageBaseURL+"/i"+path, cfg.ImageBaseURL+"/t/"+img.Key+".webp")
		}
		if prefix := direct[img.StrategyID]; prefix != "" {
			urls = append(urls, prefix+path)
		}
		s.notePurge(reason, urls)
	}
}
func (s *Server) batchImages(keys []string, u *model.User, album *int64, visibility *string) error {
	var targets []model.Image
	if visibility != nil && *visibility == "private" {
		var err error
		targets, err = s.store.ImagesForMutation(keys, u.ID, u.Role == "admin")
		if err != nil {
			return err
		}
	}
	if err := s.store.BatchUpdateImages(keys, u.ID, u.Role == "admin", album, visibility); err != nil {
		return err
	}
	s.noteImages("private", targets)
	return nil
}
