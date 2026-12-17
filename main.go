package main

import (
	"embed"
	"io/fs"
	"log"
	"net/http"
	"os"
	"time"

	"lsky-lite/internal/db"
	"lsky-lite/internal/server"
)

//go:embed all:web/dist
var embeddedWeb embed.FS

func main() {
	dataDir := os.Getenv("DATA_DIR")
	if dataDir == "" {
		dataDir = "/data"
	}
	listenAddr := os.Getenv("LISTEN_ADDR")
	if listenAddr == "" {
		listenAddr = ":80"
	}

	store, err := db.NewStore(dataDir)
	if err != nil {
		log.Fatalf("初始化存储引擎失败: %v", err)
	}
	defer store.Close()

	webSub, err := fs.Sub(embeddedWeb, "web/dist")
	if err != nil {
		log.Fatalf("加载内嵌前端资源失败: %v", err)
	}

	srv := server.New(store, webSub)
	httpSrv := &http.Server{
		Addr:              listenAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
		ReadTimeout:       180 * time.Second,
		WriteTimeout:      180 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	log.Printf("Lsky-Lite 已启动 | 监听=%s | 数据目录=%s | 数据库引擎=%s", listenAddr, dataDir, store.Driver())
	if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("HTTP 服务异常退出: %v", err)
	}
}
