# Img-Lite

<p align="center">
  <strong>超轻量、零历史包袱、专为论坛发帖与多端协同打造的现代化自建图床</strong><br/>
  <sub>Go 1.27 单体静态编译 · Vue 3 + Tailwind CSS v4 深浅色界面 · SQLite / MySQL 在线热迁 · 原生兼容兰空 Lsky Pro v2 API</sub>
</p>

---

## ✨ 核心亮点

* **🪶 单二进制部署**：内嵌前端静态资源。处理大图时的峰值高于空载内存；不承诺 512 MB 环境能处理所有合规图片。
* **⚡ 论坛党专属发帖体验**：
  * 全局支持拖拽、多选及 **`Ctrl + V` 剪贴板粘贴秒传**，上传完**自动将 Markdown 或 BBCode (`[img]`) 写入剪贴板**；
  * 图库支持**按点选顺序批量复制** `Markdown`、`论坛 BBCode`、`HTML`、`直链` 及 `带缩略图点击放大代码`。
* **🖼️ 专业图片处理与真·无损原图分级权限**：
  * **自动转 WebP 压缩**：调用 Google 官方 `cwebp` 高速编码，体积平均缩减 65%～85%，并自动生成 `440px` 极速缩略图；
  * **动态图保护**：合规多帧 `GIF` 保留原始动画；暂不接受动画 `WebP` 和 `APNG`，不会静默压成单帧；
  * **静态图元数据处理**：读取 JPEG EXIF 方向并按需旋转，移除部分元数据。方向校正、加水印或转码可能触发重新编码；保留原文件的多帧 GIF 不清除元数据。上传敏感内容前请自行检查；
  * **分级原图权限**：游客强制压缩；后台支持设定「仅管理员 / 管理员+指定授权用户 / 全部注册用户」允许上传无损原图；
  * **中英文与图标水印**：内置文泉驿正黑中文字库与 PNG 透明图标水印，支持位置、字号/比例与不透明度调节。
* **☁️ 四大存储驱动 & 双模式外链**：
  * 原生支持 **本地磁盘 (`Local`)**、**S3 兼容对象存储 (`Cloudflare R2` / `AWS S3` / `MinIO` / `Backblaze B2` / `OSS` / `COS`)**、**SFTP 远程服务器**（支持密码或 SSH 私钥直连大盘鸡）、**WebDAV**（NAS / OpenList）；
  * 每个策略可选 **「统一走图床主域名代理输出 + CDN 强缓存」**（远端 SFTP/WebDAV 无需额外部署 Web 服务，换存储源历史帖子永不裂图）或 **「拼接自定义外部直链域名」**。
* **🤖 Telegram 机器人无缝绑定直传**：
  * 后台填入 `@BotFather` Token 一键热启停内置长轮询服务，**无需配置 Webhook**；
  * 用户在网页端生成一次性 `/bind` 口令绑定自己的 TG 账号；具备无损原图权限的用户可在网页端或向机器人发送 `/mode` 自由设定 **「默认转 WebP 压缩」** 或 **「默认保留无损原图」**（单次发图亦可用附言 `/raw` 或 `/webp` 临时覆盖），秒回点按即复制的论坛代码，并支持内联按钮选相册（`/albums`）、切换私有或从服务器彻底撤回删除。
* **🛡️ 完备的防刷、鉴黄鉴广告与注册风控**：
  * **图库四档审计视角**：管理员可一键切换 `我的图库 / 仅看游客（临时用户） / 全站图片 / 指定用户`，卡片直显上传者与游客 IP，支持按 IP 搜索及**一键封禁恶意 IP**；
  * **游客防刷与自动清盘**：独立限制游客单图体积、单 IP 每分钟/每日张数上限，支持设定「游客图片保留 N 天后自动删除底层文件」；
  * **双层内容审核**：带计算预算的本地二维码扫描（GIF 检查首帧）+ **云端 OpenAI 兼容多模态视觉审核接口**（可设仅审游客、管理员免审）；
  * **注册双防线**：内置零配置 SVG 图形验证码（或 Cloudflare Turnstile 无感验证）+ 可选 **SMTP 6 位邮箱验证码激活**与主流邮箱后缀白名单；
  * **相册公开/密码分享 & 防盗链**：支持生成公开或带密码及有效期的相册画廊链接（`/s/:code`），支持单图设为私有（未授权 `403`）与 Referer 防盗链黑白名单。
* **🔌 生态兼容与无忧运维**：
  * **原生兼容兰空 Lsky Pro v2 API (`/api/v1/*`)**：**PicList / PicGo / Typora / Obsidian** 现成 Lsky Pro 插件零修改即插即用，后台支持一键导出 **ShareX (`.sxcu`)** 配置文件；
  * **SQLite ➔ MySQL 一键在线热迁 & 快照备份**：默认零配置运行于 SQLite WAL 模式，后台支持一键在线无损事务热迁移至 MySQL（历史外链 100% 不变），以及一键导出 `.zip` 全站快照备份。

---

## 🏗️ 系统架构与目录结构

```text
img-lite/
├── main.go                     # 程序入口与内嵌前端静态资源挂载 (embed.FS)
├── Dockerfile                  # 三阶段构建 (Node 24 前端 -> Go 1.27 静态编译 -> Debian Slim + libwebp)
├── docker-compose.yml          # 开箱即用容器编排 (默认监听 127.0.0.1:8089)
├── internal/
│   ├── model/models.go         # 全局领域模型与系统配置项定义
│   ├── db/
│   │   ├── db.go               # SQLite / MySQL 双引擎初始化、增量迁移与在线事务热迁
│   │   └── queries.go          # 用户、邀请码、策略、相册、分享、图片多视角查询与 Token 管理
│   ├── imaging/processor.go    # EXIF 方向扶正、字节段级无损隐私切除、cwebp 转码、动图保护与水印
│   ├── storage/                # 四大存储驱动 (local.go / s3.go / sftp.go / webdav.go)
│   ├── security/               # SVG 图形验证码/Turnstile、SMTP 发信、本地二维码检测、AI 视觉审核
│   ├── tgbot/bot.go            # 内置长轮询 Telegram 机器人服务
│   └── server/                 # HTTP 路由、鉴权、图片防盗链投递、Lsky v2 兼容 API 与后台接口
└── web/                        # Vue 3 + Vite + Tailwind CSS v4 单页前端源码
```

---

## 从源码构建和测试

使用 Docker Compose 部署可跳过本节。手动构建使用 Go 1.27.5 和 Node.js 24.24.0（含 npm）。先构建前端，Go 会把 `web/dist` 嵌入二进制。请保留 `go.mod`、`go.sum` 和 `web/package-lock.json`，不要在日常构建中重新生成它们。

```bash
(cd web && npm ci && npm run build)
go mod download
go mod verify
go mod tidy -diff
go vet ./...
go test ./...
CGO_ENABLED=0 go build -mod=readonly -trimpath -o img-lite .
```

在 Linux 上安装 Python 3 和 `cwebp`（Debian/Ubuntu 的 `webp` 包）后，执行 `python3 tests/smoke.py ./img-lite`。测试只监听本机回环地址，在临时目录新建 SQLite 和样例图片，检查登录、Token、两种上传入口、原图、缩略图、访问权限和重启读取。可用 `python3 tests/smoke.py ./old ./img-lite ./old` 检查旧版写入、新版读取、旧版回读。不连接已有数据库或真实图库。

依赖检查：在 `web` 下运行 `npm audit`，在仓库根目录运行 `go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...`。更新依赖时一并提交清单和校验文件。CI 只构建和检查；发布由版本标签单独触发。

### v1.0.3 图片处理限制与升级回退

- 网页、Lsky/PicGo 兼容 API 和 Telegram 使用相同的图片预检：识别实际文件类型，宽、高各不超过 4096，最多 800 万像素，单次原图处理的内存估算上限为 320 MiB。后台可设置更低的文件体积上限；应用最多接受 100 MiB，外部平台或反代可能更低。估算不是对进程总内存的承诺。
- GIF 最多 100 帧，累计画布像素数（画布宽 × 高 × 帧数）最多 2400 万。合规多帧 GIF 保留原文件，缩略图取首帧。静态 JPEG、PNG、GIF、WebP 仍可上传。水印只接受不超过 8 MiB、宽高各不超过 1024 的静态 PNG。
- JPEG 最多 32 次扫描，宽 × 高 × 扫描次数不得超过 9600 万。部分高分辨率或扫描次数过多的渐进式 JPEG 需要先缩小尺寸或重新导出。
- 每个实例同时接纳至多 3 个上传表单请求（含水印）；在 HTTP 支持设置读取期限时，读取表单限时 60 秒。解码一次处理一张，最多两个等待者，最多等 2 秒。审核与存储另限 3 路，不占用解码名额。游客提交时的频率复核只在单实例内串行执行，不提供多实例全局限流。
- `cwebp` 每次调用最长 15 秒，请求提前取消时也会终止并清理中间文件。HTTP `413` 表示图片或表单超限、`503` 表示繁忙或超时、格式错误返回 `400`；限制拒绝不扣容量。超限请先缩小图片，繁忙时稍后重试。
- 新上传的图片使用更长的随机标识。自定义路径模板生成的文件名若未包含此标识，会自动追加标识，避免并发同名上传相互覆盖。数据库等待和写入可取消；一旦开始提交，请先核对图库再重试。提交结果不确定时保留文件供核查。未修改数据库结构、既有文件位置或旧链接。升级前停止写入，备份配置、数据库与图库（包括外部存储），保留 v1.0.2 程序或镜像，再在副本演练。回退时停止新版、换回 v1.0.2 后重启；若需恢复快照，先保留新版写入，再按同一时间点配套恢复数据库和图库。既有不合规水印请替换为合规 PNG。

## 🚀 快速部署（Docker Compose）

### 1. 启动容器

```bash
git clone https://github.com/nfjrondmaldj-ux/img-lite.git
cd img-lite
docker compose up -d --build
```

容器默认将服务绑定在宿主机本地回环 `127.0.0.1:8089`，所有数据库、缩略图缓存与本地上传图片均统一持久化在 `./data` 目录中（备份或迁移服务器只需打包 `./data` 文件夹）。

### 2. 配置反向代理（HTTPS）

#### 方式 A：使用 Caddy（最简配置）
```caddyfile
img.example.com {
    request_body {
        max_size 100MB
    }
    reverse_proxy 127.0.0.1:8089
}
```

#### 方式 B：使用 Nginx
```nginx
server {
    listen 80;
    listen [::]:80;
    server_name img.example.com;
    return 301 https://$host$request_uri;
}

server {
    listen 443 ssl;
    listen [::]:443 ssl;
    http2 on;
    server_name img.example.com;

    ssl_certificate     /etc/letsencrypt/live/img.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/img.example.com/privkey.pem;

    client_max_body_size 100M;

    location / {
        proxy_pass http://127.0.0.1:8089;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto https;
    }
}
```

### 3. 完成网页初始化
浏览器访问 `https://img.example.com`，在一次性初始化向导中设置站点名称与管理员账号密码（完成后安装向导接口会自动永久关闭）。

---

## 🔌 客户端与 Telegram 对接指南

### PicList / PicGo 对接
1. 登录图床顶部导航 **「API 与分享」** ➔ 点击 **「生成新 Token」**；
2. 在 PicList / PicGo 图床设置中选择 **兰空图床（Lsky Pro）**：
   * **Lsky Pro 版本**：`V2`
   * **Server 地址**：`https://img.example.com`（末尾不要加 `/`）
   * **Auth Token**：`Bearer 你的密钥`（包含 `Bearer ` 前缀）
   * **Strategy ID**：留空（使用默认存储策略）或填入对应策略编号

### ShareX 对接
在 **「API 与分享」** 生成新 Token 后，直接点击提示框右上角 **「一键下载 ShareX (.sxcu) 配置文件」**，双击下载的文件即可自动导入 ShareX 并设为默认截图上传器。

### Telegram 机器人对接
1. 在 Telegram 向 `@BotFather` 发送 `/newbot` 创建机器人，复制获得的 `Bot Token`；
2. 进入图床后台 **「系统管理 → Telegram 机器人」**，粘贴 Token、勾选「启用」并保存（状态显示 `🟢 运行中` 即可）；
3. 进入 **「API 与分享」**，点击 **「生成 TG 绑定口令」**，把生成的 `/bind BD-XXXXXXXX` 发送给你的机器人完成账号绑定；
4. 具备无损原图权限的用户可在网页端或向机器人发送 `/mode` 设置 **默认转 WebP 压缩** 或 **默认保留无损原图**（注：在电报内发送完全无损大图请在附件中选择「以文件发送」，避免电报客户端预先缩图），秒获点击即复制的全套论坛代码。

---

## 📡 API 接口速览（兼容 Lsky Pro v2）

所有 `/api/v1/*` 接口返回结构均与兰空 v2 保持一致（请求头携带 `Authorization: Bearer <token>` 与 `Accept: application/json`）：

| 方法 | 路径 | 说明 |
| :--- | :--- | :--- |
| `POST` | `/api/v1/tokens` | 使用账号邮箱与密码换取 Bearer Token |
| `DELETE` | `/api/v1/tokens` | 清空当前账号下签发的所有 API Token |
| `POST` | `/api/v1/upload` | 上传图片（表单字段 `file`，可选 `strategy_id`、`album_id`、`convert_webp`） |
| `GET` | `/api/v1/profile` | 获取当前用户资料与配额统计 |
| `GET` | `/api/v1/strategies` | 获取可用存储策略列表 |
| `GET` | `/api/v1/images` | 分页获取图库列表（支持 `page`、`album_id`、`keyword`） |
| `DELETE` | `/api/v1/images/{key}` | 按图片唯一 `key` 删除图片与底层存储文件 |
| `GET` | `/api/v1/albums` | 获取当前用户的相册列表 |
| `DELETE` | `/api/v1/albums/{id}` | 删除指定相册 |

---

## 📄 开源协议

本项目基于 [MIT License](./LICENSE) 开源。
