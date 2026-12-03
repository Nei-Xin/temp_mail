# Temp Mail 临时邮箱服务

Temp Mail 是一个即开即用的临时邮箱系统，集成了 SMTP 收件服务、MX 直连 / 中继发件能力、SSE 实时推送、Telegram 异步转发以及现代极简双主题 Web 控制台与 REST API。

![浅色模式界面](image/image.png)

<details>
<summary>深色模式界面预览</summary>

![深色模式界面](image/image-dark.png)

</details>

## 功能亮点

- **现代化双栏工作台**：支持浅色 / 深色双主题一键切换、首次打开自动激活邮箱、历史邮箱快速切换、二维码生成与桌面通知。
- **实时接收与高效收码**：基于 SSE (`EventSource`) 毫秒级推送新邮件（自动回退轮询）；列表与详情页均自动提取并高亮验证码，支持一键复制与转发来源标注。
- **安全且高保真的邮件阅读**：HTML 正文运行在严格隔离沙箱（`<iframe sandbox="">` + 大小写不敏感 CSP）中，默认阻止外链追踪图片并支持按需放行，支持原色信纸与暗色护眼模式切换、内联 `cid:` 图片、附件下载与 `EML` 原文查看/下载。
- **收发完整闭环**：
  - **收件**：支持多收件人、`+` 别名归一化、大小写规范化、嵌套 MIME、多字符集（UTF-8 / ISO-8859-1 / Windows-1252 / GBK / GB18030 / Big5）、`inline` 正文识别与可选入站 STARTTLS。
  - **发件**：开箱支持网页写信与回复（支持纯文本 / HTML、收件人标签输入、本域直投短路），外部投递同时支持 **MX 直连** 与 **SMTP 中继（Relay）** 两种模式，内置 RFC `quoted-printable` 编码与防头注入校验。
- **内存可控与优雅退出**：纯内存存储按 `MESSAGE_TTL` 自动过期清理，内置条数/容量上限保护防止 OOM。

## 架构概览

- `cmd/temp-mail/main.go`：加载环境变量配置、装配存储/SMTP/Telegram/HTTP 服务并处理优雅退出
- `internal/httpapi`：Go 1.22 原生路由、SSE 事件流、`go:embed` 内嵌双主题前端与安全 HTML 渲染
- `internal/smtpserver`：基于 `go-smtp` 的入站 SMTP 收信服务（多收件人、超时控制、在途请求等待）
- `internal/smtpclient`：出站发信客户端（本域直投、SMTP Relay、Direct MX + STARTTLS 容错）
- `internal/mailutil`：地址规范化、RFC 2047/MIME 递归解析、多字符集解码、验证码与转发头识别
- `internal/storage`：带容量上限保护、严格过期校验与 SSE 事件发布的并发安全内存存储
- `internal/telegram`：带并发安全关闭、`429/5xx` 重试及附件推送的 Telegram 异步转发器

## 快速开始

### 使用 Docker Compose（推荐）

复制环境变量模板并按需修改：

```bash
cp .env.example .env
```

启动服务：

```bash
docker compose up -d --build
```

启动后访问 `http://服务器IP:8080` 即可使用 Web 界面。

### 使用 Go 直接运行

```bash
DOMAIN=example.com MESSAGE_TTL=30m go run ./cmd/temp-mail
```

## DNS 记录配置

假设您的域名为 `example.com`，服务器 IP 为 `1.2.3.4`，需添加以下 DNS 记录：

| 类型 | 主机记录 | 记录值 | 说明 |
| ---- | -------- | ------ | ---- |
| A    | @        | `1.2.3.4` | 将域名指向服务器 IP |
| MX   | @        | `example.com`（优先级 10） | 指定邮件服务器，用于接收邮件 |
| TXT  | @        | `v=spf1 a mx ~all` | SPF 记录，声明允许该服务器发送邮件 |
| TXT  | _dmarc   | `v=DMARC1; p=none; rua=mailto:admin@example.com` | DMARC 策略（可选，建议配置） |

## 环境变量

| 变量名 | 默认值 | 说明 |
| ------ | ------ | ---- |
| `HTTP_ADDR` | `:8080` | HTTP Web 与 API 监听地址 |
| `SMTP_ADDR` | `:2525` | SMTP 服务监听地址（Docker 镜像默认 `:25`） |
| `DOMAIN` | `tmp.local` | 临时邮箱使用的域名（需与 MX 记录一致） |
| `MESSAGE_TTL` | `30m` | 邮件保留时长（Go `time.ParseDuration` 格式，如 `10m`、`1h`） |
| `TZ` | `UTC` | 时区（Docker 镜像默认 `Asia/Shanghai`） |
| `MAX_MESSAGES` | `5000` | 内存存储最大保留邮件总条数（`0` 为不限） |
| `MAX_STORE_MB` | `256` | 内存存储最大字节估算上限（MB） |
| `TG_BOT_TOKEN` | - | Telegram Bot Token（需与 `TG_CHAT_ID` 成对配置） |
| `TG_CHAT_ID` | - | Telegram 目标用户、群组或频道 ID |
| `SMTP_TLS_CERT` | - | 可选：入站 SMTP STARTTLS 证书文件路径 |
| `SMTP_TLS_KEY` | - | 可选：入站 SMTP STARTTLS 私钥文件路径 |
| `RELAY_HOST` | - | 可选：出站 SMTP 中继服务器主机名 |
| `RELAY_PORT` | `587` / `465` | 可选：出站 SMTP 中继端口 |
| `RELAY_USER` | - | 可选：中继服务器认证用户名 |
| `RELAY_PASS` | - | 可选：中继服务器认证密码 |
| `RELAY_TLS` | `false` | 可选：是否对中继服务器使用隐式 TLS（如 465 端口） |
| `RELAY_INSECURE_SKIP_VERIFY` | `false` | 可选：是否跳过中继 TLS 证书校验（仅限内网自签场景） |

## HTTP API

| 方法与路径 | 说明 |
| ---------- | ---- |
| `GET /healthz` | 健康检查，返回 `{"status":"ok"}` |
| `GET /api/config` | 返回当前域名、`ttlSeconds` 与 `relayEnabled` 状态 |
| `POST /api/address?local=custom` | 创建或激活邮箱（`local` 可选，不传则随机生成；也支持 JSON body） |
| `GET /api/messages/{local}` | 查询邮箱邮件列表（包含 `verificationCode`、`hasHtml`、`attachmentCount`、`forwardedFrom` 等） |
| `DELETE /api/messages/{local}` | 清空指定邮箱内的所有邮件 |
| `GET /api/messages/{local}/{id}` | 获取单封邮件摘要；`?format=detail` 返回完整解析正文与附件列表；`?format=raw` 返回 `message/rfc822` 原文 |
| `DELETE /api/messages/{local}/{id}` | 删除单封邮件 |
| `GET /api/messages/{local}/{id}/attachments/{index}` | 下载第 `index` 个附件 |
| `GET /api/events/{local}` | SSE 实时邮件事件流（`message` / `delete` / `clear`） |
| `POST /api/send` | 发送邮件，支持 `from`、`to`、`subject`、`body`、`html`、`replyTo`、`inReplyTo`、`references` |

## 开发与测试

运行全量竞态检测测试与静态检查：

```bash
go test -v -race -count=1 ./...
go vet ./...
```

## GitHub Actions 自动构建镜像

仓库已内置 [docker-publish.yml](.github/workflows/docker-publish.yml) 工作流，支持自动测试并构建推送 `linux/amd64` 与 `linux/arm64` 多架构 Docker 镜像至 Docker Hub：

- **必填 Repository Secrets**（GitHub 仓库 `Settings -> Secrets and variables -> Actions -> Secrets`）：
  - `DOCKERHUB_USERNAME`：Docker Hub 用户名
  - `DOCKERHUB_TOKEN`：Docker Hub Access Token（建议在 Docker Hub Account Settings 中创建读写权限 Token）
- **可选 Repository Variable**（`Variables`）：
  - `DOCKERHUB_REPO`：目标镜像仓库名称，默认为 `temp-mail`（最终镜像为 `<DOCKERHUB_USERNAME>/<DOCKERHUB_REPO>`）
- **触发规则与镜像标签**：
  - 推送到 `main` 分支、推送 `v*.*.*` 版本标签或手动触发 `workflow_dispatch` 时，在 Go 测试通过后自动构建并推送多架构镜像，生成 `latest`（默认分支）、`main`、`sha-<commit>` 及语义化版本标签。
  - 向 `main` 提交 Pull Request 时仅运行测试与 `linux/amd64` 镜像构建校验，不执行推送（无需读取 Secrets）。

## 注意事项

- 邮件仅存储在内存中，服务重启即清空，适合临时验证与测试场景。
- 默认服务不直接提供 HTTPS，如公网通过域名暴露 Web 界面，建议在 Nginx / Caddy 等反向代理层配置 TLS（需对 `/api/events/` 关闭代理缓冲）。
- 若云主机封锁了出站 25 端口或对公网直连发信拦截较严，推荐通过 `RELAY_*` 变量对接第三方 SMTP 中继服务。
