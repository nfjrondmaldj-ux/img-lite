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
  * 每个策略可选 **「图床代理输出」**（远端 SFTP/WebDAV 无需额外部署 Web 服务，读取时重新检查权限）或 **「拼接自定义外部直链域名」**。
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

### v1.0.5 图片撤回与缓存

- 原图与缩略图不再长期缓存。公开内容复用前需向图床重新验证；私有内容、受保护的分享数据和拒绝响应不允许公共缓存。撤销分享不改变图片本身的公开状态。
- **升级前**备份配置、数据库和文件。清除旧版 `/i/`、`/t/` 缓存及强制长缓存规则，确保反代与 CDN 尊重源站响应头，不缓存分享与 API。已进入浏览器长期缓存的旧响应及他人下载的副本无法远程收回。回退旧版后再次核对缓存策略。
- 转私有、删除、游客过期清理、单独撤销分享时，应用尽力在数据目录 `cache-purge.jsonl` 记录待核对地址（按当前配置，未设主站时为路径，约 4 MiB 轮换一次、保留一份 `.1`）。记录含分享地址，请保护该文件，不要公开数据目录。它不是自动清理队列或成功证明；写入失败查服务日志，按历史主机、旧路径和缓存变体补查。
- 没有 CDN 时直接用匿名窗口核对原图和缩略图，若有反代缓存也须清理。使用 CDN 时按地址手动清理。**公开存储直链绕过图床权限**，改私有或删除不保证旧直链失效，须另行收回对象权限并清缓存。

### 图片处理限制与升级回退

- 网页、Lsky/PicGo 兼容 API 和 Telegram 使用相同的图片预检，识别实际文件类型。新装及升级默认最长边 4096、最多 800 万像素、单次估算预算 320 MiB。可在后台[图片处理与资源保护](docs/image-resources.md)切换至均衡档（6144、1600 万、576 MiB）或自定义。单文件最多 100 MiB，外部平台或反代可能更低。估算不是对进程总内存的承诺。
- GIF 最多 100 帧，累计画布像素数（画布宽 × 高 × 帧数）最多 2400 万。合规多帧 GIF 保留原文件，缩略图取首帧。静态 JPEG、PNG、GIF、WebP 仍可上传。水印只接受不超过 8 MiB、宽高各不超过 1024 的静态 PNG。
- JPEG 最多 32 次扫描，宽 × 高 × 扫描次数不得超过所选总像素上限的 12 倍（默认 9600 万）。部分高分辨率或扫描次数过多的渐进式 JPEG 需要先缩小尺寸或重新导出。
- 每个实例同时接纳至多 3 个上传表单请求（含水印）；在 HTTP 支持设置读取期限时，读取表单限时 60 秒。解码一次处理一张，可额外等待 0–2 张、等待时限 1–30 秒，默认 2 张、2 秒。审核与存储另限 3 路，不占用解码名额。游客提交时的频率复核只在单实例内串行执行，不提供多实例全局限流。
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

**从旧版升级请先在隔离候选实例配置并验证，不能先切生产流量。** 新版默认直连，忽略未经信任的转发头。漏配时同一代理后的访客可能共用上传和登录限额，封禁也可能误伤。先备份数据库、数据目录和反代配置，保留可回退版本；旧配置没有新增字段时默认不信任任何代理。对照后台「代理与域名」的实际连接对端选模式：

- **直连**：连接地址就是访客地址。Cloudflare 仅作 DNS 时也按真实路径选择，无需配置 Cloudflare 网段。NAT、VPN 用户只能识别到出口。
- **普通反代**：下面两个例子假设反代直接接收访客、独占可信回环地址，图床填 `127.0.0.1/32`，选择 `X-Real-IP`。Docker 端口映射的对端可能不同，先诊断、隔离回源通道，避免其他来源也通过同一受信出口直达应用。反代必须覆盖客户端提供的地址及协议头，不能透传。
- **Cloudflare 直回源**：仅在 Cloudflare 直接连接图床时用。核验[官方 IPv4/IPv6 网段](https://www.cloudflare.com/ips/)后读取 `CF-Connecting-IP`。内置列表离线可用，管理员可手动更新；下载或校验失败保留原表，成功后持久化在数据目录的 `cloudflare-ips.json`。停用或更换 CDN 后移除旧信任并重新验收。此功能不限制谁能访问源站。
- **Cloudflare → Nginx → 图床**：在接收 Cloudflare 的 Nginx 上用 realip 模块，为每个当前官方 IPv4/IPv6 网段分别设置 `set_real_ip_from`，设置 `real_ip_header CF-Connecting-IP;`，检查并持续维护网段，再按下例用 `$remote_addr` **覆盖** `X-Real-IP`。图床选普通反代、只信 Nginx。Caddy 同理，须先正确配置可信上游、校验客户端地址并覆盖输出；下面的单层示例本身不做这一步。图床更新列表不会同步外部代理。
- **自定义/多层**：单值头只接受可信上游重写后的一个地址。选 `X-Forwarded-For` 时边界代理清洗来头，各层追加实际上一跳；只登记受控的代理 IP 或 CIDR。由右向左遇到首个不可信地址停止。不可把访客所在网络加入可信名单。异常或不可信时回到连接地址并提示，不因此拒绝访问。`X-Forwarded-Proto` 只由可信上游覆盖为单个协议值。

**切换检查**：在候选实例填入规范站点基址（例如 `https://img.example.com`）并试算；试算不保存。确认后保存候选配置，通过真实入口使用两个独立、已知且不同的公网出口进行后台「切换验收」。记录第一份诊断，在 10 分钟内换到第二个出口核对。只读检查不扣量、不封禁。必须验证实际链路与备份，未通过则保留原实例、修正后重测。通过后才由运维切流，立即复查，异常回退。检查不替你操作反代或拦截外部切流工具；不要在生产做耗尽限额实验。

主站地址只接受 HTTP(S) 协议、主机和可选端口。未配置或旧配置无效时，只在 Host 与本地监听地址及端口匹配时推导绝对地址，否则后端返回相对路径；使用域名、Docker、PicGo 或 Telegram 请明确配置。无可用绝对地址时仍能生成 API Token，但不能导出 ShareX 配置。修改代理或域名需携带管理员设置接口返回的 `network_revision`；遇到 409 请刷新后重新核对。请在单实例上完成两次采样，期间不要重启服务。独立图片域名默认关闭，旧版保存的图片基址不会自动启用。需要时先配置主站地址，从主站保存「只读」，完成验证后再启用。详见[独立图片域名、反代与回退](docs/image-domain.md)。回退旧版后若重新保存设置，升级时须再次核验新增字段。

#### 方式 A：使用 Caddy（最简配置）
```caddyfile
img.example.com {
    request_body {
        max_size 100MB
    }
    reverse_proxy 127.0.0.1:8089 {
        header_up X-Real-IP {remote_host}
        header_up X-Forwarded-Proto {scheme}
    }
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
