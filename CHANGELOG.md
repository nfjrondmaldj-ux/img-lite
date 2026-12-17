# 更新日志

## v1.0.2（2026-12-18）

- 源码构建、Docker 和 GitHub Actions 统一使用 Go 1.27.5、Node.js 24.24.0（维护期 LTS）。提交 `go.sum` 与 `web/package-lock.json`，前端使用 `npm ci`。日常构建不再自动整理依赖。
- 升级 `x/crypto`、`x/image`、`pkg/sftp` 和间接依赖 `edwards25519`，保留现有 SQLite、MySQL 驱动。使用 `net.JoinHostPort` 拼接 SMTP 地址，兼容带或不带方括号的 IPv6，解决新版 `go vet` 报错。
- 增加存储路径、SMTP 回环测试与临时 SQLite 回归测试。检查网页登录、兰空兼容 API、上传、历史链接、私有访问限制、WebP 缩略图和重启读写。
- 分支 CI 检查依赖、构建三个二进制目标和 Docker 镜像，不发布。升级无需迁移数据库、修改域名或重写历史图片链接。备份和回退步骤见 [README](README.md)。

### 兼容性基线

以下为 2026-12-18 从 `v1.0.1` 源码重新解析构建的结果，不是旧 Release 的原始依赖清单。旧版本没有提交锁文件。

- 工具链：Go 1.23.12、Node.js 22.24.0 → Go 1.27.5、Node.js 24.24.0。
- Go 直接依赖：`x/crypto` 0.31.0 → 0.62.0，`x/image` 0.23.0 → 0.49.0，`pkg/sftp` 1.13.7 → 1.13.13；`modernc.org/sqlite` 1.34.4 和 `go-sql-driver/mysql` 1.8.1 不变。
- 前端：Vite 6.4.6 → 7.3.8，`@vitejs/plugin-vue` 5.2.4 → 6.1.1；两次解析的 Vue 均为 3.5.47，Tailwind CSS 和 `@tailwindcss/vite` 均为 4.3.5，`lucide-vue-next` 均为 0.468.0。
- 本轮 `govulncheck` 模块检查发现 `edwards25519` 1.1.0 命中 GO-2026-4503，二进制符号检查未命中该调用，仍更新至 1.1.1。更新后的模块、包和 Linux AMD64 二进制检查均未命中，`npm audit` 未报告已知漏洞。扫描仅反映当时的公告库和检查范围，不覆盖应用自身的图片资源限制、代理信任或验证码逻辑。
