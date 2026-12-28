# 文件入口详细设计

## 定位与路由

文件入口监听 `file_listen`，对外映射一个独立域名（示例 `files.example.com`）。它处理 GitHub raw、GitHub Release 资产、GitHub/GitLab/Codeberg/Gitea 网页到 raw 的改写，以及规则允许的通用 HTTP(S) 文件；**拒绝 `ghcr.io`**，GHCR 只经 Registry 入口。

| 方法 | 路径 | 行为 |
|---|---|---|
| GET / HEAD | `/healthz` | 200，纯文本 `ok\n`；不检查外部依赖 |
| GET | `/robots.txt` | 200，`User-agent: *` / `Disallow: /` |
| GET / HEAD | `/<token>/<upstream-url>` | 文件反代主路径 |
| GET / HEAD | `/<token>/gh/repo/<owner>/<repo>[@<version>]/<path>` | GitHub 仓库文件版本路由 |
| GET / HEAD | `/<token>/gh/rel/<owner>/<repo>[@<tag 或 latest>]/<asset>` | GitHub Release 附件路由 |
| 其他方法 | 上述非 `/v2/` 路径 | 405 + `Allow: GET, HEAD` |
| 任意 | `/v2/...` | 404；Registry 路由不在该端口注册 |
| 任意 | 其他路径 | 401 或 404，按 token/路径解析结果 |

文件入口与 Registry 入口是两个独立监听端口。文件入口收到 `/v2/...` 时直接 404，不转发、不回退到另一个入口。

## 规范 URL

```text
https://files.example.com/<token>/https://<upstream-host>/<path>?<query>
```

示例：

```text
https://files.example.com/dp-.../https://raw.githubusercontent.com/golang/go/master/README.md
https://files.example.com/dp-.../https://github.com/golang/go/blob/master/README.md
https://files.example.com/dp-.../https://github.com/cli/cli/releases/download/v2.108.0/gh_2.108.0_linux_amd64.tar.gz
https://files.example.com/dp-.../gh/repo/jquery/jquery@3.6.4/dist/jquery.min.js
https://files.example.com/dp-.../gh/repo/jquery/jquery@latest/dist/jquery.min.js
https://files.example.com/dp-.../gh/rel/cli/cli@latest/<asset>
https://files.example.com/dp-.../gh/rel/cli/cli@v2.108.0/gh_2.108.0_linux_amd64.tar.gz
```

- token 是首个路径段；其后是上游 URL、`gh/repo/` 仓库文件路径或 `gh/rel/` Release 附件路径。
- query 原样透传；fragment 浏览器不会发送，不支持。
- 文件入口不提供 `/v2/` 或通用的 `/<owner>/<repo>` 短路径；`gh/` 下只有 `repo` 与 `rel` 两个内置能力命名空间。

## Token 提取与鉴权

1. 取请求转义路径，去掉一个前导 `/`，按第一个 `/` 切出 token 与剩余部分。
2. token 为空、超长、含非法字符或不在快照中 → 401。
3. token 禁用、过期 → 401。
4. 鉴权失败不解析上游 URL、不获取配额、不访问上游。
5. token 字符串不写日志；日志只写 token `name`。

保留路径（`/healthz`、`/robots.txt`）在 token 解析之前匹配；token 格式本身也排除了这些短值。

## 上游 URL 解析

### 接受的形式

token 之后接受：

| 形式 | 解释 |
|---|---|
| `https://host/path?query` | 完整 URL |
| `http://host/path?query` | 完整 URL；scheme 受 `allowed_schemes` 约束 |
| `https:/host/path?query` | 前置代理折叠 `//` 后的容错形式，补成 `https://` |
| `http:/host/path?query` | 同上，http |
| `host/path?query` | 无 scheme，默认补 `https://` |

不接受 `//host/path` 作为 scheme-relative 形式；它会被视为普通 path 并以 `https:////host/path` 拒绝或解析失败。

### 解析顺序

1. 取 token 之后的原始转义路径与 `RawQuery`；保留百分号编码。
2. 识别并规范化 scheme 前缀；无 scheme 时补 `https://`。
3. 解析 host、port、path、query；拒绝空 host、userinfo、控制字符、空格、反斜杠、NUL。
4. host 转小写；保留 path 的转义形式；query 原样。
5. 对 path 做解码视图（用于规则与点段检查），保留转义视图（用于出站）。
6. 检查总长度上限 8192 字节（path + query）；超限 414。
7. 应用站点改写；对原始与改写后的 URL 都做路径安全校验。
8. 检查 scheme/端口/`ghcr.io` 限制。
9. 进入规则授权。

### 拒绝条件

- 非 http/https scheme（或不在 `allowed_schemes`）。
- 带 userinfo（`user@host`）。
- 空 host、非法端口、端口不在 `allowed_ports`。
- path/query 含控制字符、NUL、反斜杠。
- 解码后含 `.` 或 `..` segment，或编码后的点段。
- host 为 `ghcr.io`（包括大小写变体、带尾点等形式）。
- 超过长度上限。

拒绝状态：格式错误 400；超长 414；scheme/端口/`ghcr.io` 拒绝 403。

## 站点改写

只对内置域名做固定结构替换；其他 host/path 原样透传。替换在转义 path 的 segment 边界完成，不改变 query。

| 输入 | 上游 |
|---|---|
| `github.com/{owner}/{repo}/blob/{rest}` | `raw.githubusercontent.com/{owner}/{repo}/{rest}` |
| `github.com/{owner}/{repo}/raw/{rest}` | `raw.githubusercontent.com/{owner}/{repo}/{rest}` |
| `github.com/{owner}/{repo}/releases/download/...` | 保持 `github.com`，由服务端跟随 302 |
| `github.com/{owner}/{repo}/archive/...` | 保持 `github.com`，由服务端跟随 302 |
| `gitlab.com/.../-/blob/{rest}` | `gitlab.com/.../-/raw/{rest}` |
| `codeberg.org` / `gitea.com` 的 `/src/branch/`、`/src/tag/`、`/src/commit/` | 对应 `/raw/branch/`、`/raw/tag/`、`/raw/commit/` |
| 其他 host/path | 原样 |

- `refs/heads/...` 等含 `/` 的 ref 不单独解析；改写只移除固定段，其余交给上游解释。
- GitHub `/raw/` 网页链接与 `/blob/` 都改写为 raw 域名，避免多一次 302。
- 自建 GitLab/Gitea 不做网页改写；直接使用 raw 直链。


## GitHub 仓库与 Release 路由

`gh` 是来源命名空间，第二段表示能力：`repo` 处理仓库 Git 树文件，`rel` 处理 GitHub Release 附件。

### 仓库文件（gh/repo/）

`gh/repo/` 路由对齐 jsDelivr 的 GitHub 用法：`gh/repo/<owner>/<repo>[@<version>]/<path>`。它不是通用 host 短链，只解析 GitHub 仓库路径。

### 版本选择

| selector | 语义 |
|---|---|
| `3.6.4` / `v3.6.4` | 精确 semver tag；leading `v` 在比较中忽略，返回实际 tag |
| `3` / `3.6` | 最高匹配的 semver tag（major 或 major.minor 范围，包含预发布 tag） |
| `latest` 或省略 | 最高 semver tag（按 SemVer 优先级，包含预发布 tag）；没有有效 semver tag 时使用默认分支 HEAD commit |
| `main` / commit SHA / 非 semver tag | 原样作为 Git ref 传给 raw 上游 |

- 精确 semver 找不到同名/leading-v 变体 tag 时，仍将其当作普通 branch/tag ref 原样尝试；最终由 raw 上游返回 404。
- 版本 selector 必须能作为单个 URL segment；branch 名含 `/` 时请使用 commit SHA。
- 不实现完整 npm semver comparator range（`^`、`~` 等）；只支持 `@<major>`、`@<major>.<minor>` 简写。
- 版本解析遵循 jsDelivr 的“latest = 最新 semver tag”语义；不提供“文件在最新版本缺失时回退旧版本”的 version-fallback。
- GitHub 元数据来自公开 Git smart HTTP refs（`github.com/<owner>/<repo>.git/info/refs?service=git-upload-pack`），不使用 GitHub REST API 或 PAT；仓库必须公开。
- refs 元数据在进程内缓存 5 分钟、最多 128 个仓库；文件内容不缓存，每次仍回源 raw.githubusercontent.com。
- 不支持 jsDelivr 的 minify、目录列表、combine、SRI、永久内容缓存。

### 仓库路由的授权与安全

- 先做 raw host 规则预检：`open=false` 时必须存在启用的 `raw.githubusercontent.com` rule host（可被 `*.githubusercontent.com` 覆盖）；否则直接 403，不访问 GitHub 元数据。
- 解析出版本后构造 `https://raw.githubusercontent.com/<owner>/<repo>/<ref>/<path>`，再按普通文件 URL 完整执行规则、SSRF、配额和响应头处理。
- owner/repo/version/path 均先校验；`ref` 必须是 semver 实际 tag、默认分支 HEAD SHA 或用户给出的安全 ref；并拒绝路径点段、控制字符与反斜杠。
- 元数据请求固定到 `github.com:443`，不来自用户输入；解析失败/上游错误映射为 502，限流映射为 429；不泄漏 token 或 query。
- `gh/repo/` 路由只存在于文件入口；Registry 入口收到 `gh/repo/` 路径按 Registry 规则 404。

### Release 附件（gh/rel/）

`gh/rel/<owner>/<repo>[@<tag|latest>]/<asset>` 处理 GitHub Release 附件；附件不在 Git 树中，与仓库文件语义不同。

- `@latest` 或省略版本：解析为 `https://github.com/<owner>/<repo>/releases/latest/download/<asset>`；由 GitHub 的 latest release 决定，不查询 GitHub REST API。
- `@<tag>`：解析为 `https://github.com/<owner>/<repo>/releases/download/<tag>/<asset>`；tag 原样透传，不做 semver 范围解析，也不接受 branch/commit。
- 不做版本选择元数据请求与缓存；不需要 Git refs；不缓存附件内容。
- 先检查 `github.com` host 规则（`open=false`）；解析为目标 GitHub URL 后执行完整 path 规则、SSRF、配额与响应头处理。
- GitHub 通常 302 到 `objects.githubusercontent.com` 等资产 CDN；由 netguard 逐跳校验并跟随，最终响应仍清洗头并附加安全头。
- 无代码签名、digest 校验或附件内容检查；由客户端自行校验。
- 状态：非法路径 400；无 `github.com` host 规则或 path 规则拒绝 403；GitHub 的 tag/asset 不存在按上游 404 透传；上游失败 502/504。
- `gh/rel/` 只存在于文件入口；Registry 入口收到该路径按 Registry 规则 404。

## 规则与授权

- 规则来源与 glob 语义见 [配置详细设计](config.md)。
- 普通文件入口同时用**原始 URL**与**改写后 URL**匹配规则，任一命中即放行；`gh/repo/` 路由在版本解析后只用得到的 raw URL 匹配规则，并要求存在 raw host 规则；`gh/rel/` 路由只要求 `github.com` 的 release path 规则。
- `open=true` 跳过规则；文件入口仍拒绝 `ghcr.io`，`open` 不能放开该限制。
- 无匹配 → 403；规则为空且 `open=false` → 全部 403。
- 规则匹配使用解码后的 path；出站使用保留编码的 path。

## 目标安全检查

- scheme 必须在 `allowed_schemes`；端口必须在 `allowed_ports`。
- userinfo 已在解析阶段拒绝。
- `netguard` 在拨号时校验实际 IP，拒绝 loopback、私网、link-local、ULA、CGNAT、multicast、unspecified 等地址。
- 文件入口的初始 target 为 `ghcr.io` → 403。
- 文件入口的重定向 target 为 `ghcr.io` → 502，不跟随。
- DNS 解析失败或全部地址被拒 → 502。

## 配额准入

- 与 Registry 入口共享同一配额器；使用请求 token 的哈希键。
- 顺序：全局并发 → 单 token 并发 → QPS → 日请求/日字节余额。
- 失败返回 429 与 `Retry-After`；并发/QPS 为 1 秒，日配额为距下一个本地零点的秒数。
- 日请求在准入时累加；HEAD 只计请求，不计字节。
- 收到上游响应头后，如果方法是 GET、`Content-Length` 已知且已用字节加该长度超过日额度，原子预留失败则关闭上游 body、释放 Lease、返回 429；未知长度按块预留，额度耗尽立即中断流。
- 未知长度按块原子预留；额度耗尽立即中断流，响应的实际写出量计入当日额度。
- 客户端断开时已发送字节计入配额，Lease 释放。

## 上游请求

### 请求头

只发送：

```text
Accept
Accept-Encoding: identity
User-Agent: devproxy/<version>
Range
If-Range
If-None-Match
If-Modified-Since
```

不转发：客户端的 Cookie、Authorization、Proxy-Authorization、Referer、Origin、Forwarded、X-Forwarded-*、请求体、其他自定义头。

### 响应头

白名单透传：

```text
Content-Type
Content-Length
Content-Range
Accept-Ranges
ETag
Last-Modified
Cache-Control
Expires
Content-Disposition
Content-Encoding
Vary
Retry-After
```

- 剥离：`Set-Cookie`、`Strict-Transport-Security`、`Alt-Svc`、`Clear-Site-Data`、`WWW-Authenticate`、`Proxy-Authenticate`、`Public-Key-Pins` 与 hop-by-hop 头。
- 所有响应附加：`Content-Security-Policy: sandbox`、`X-Content-Type-Options: nosniff`、`Referrer-Policy: no-referrer`、`X-Robots-Tag: noindex, nofollow`、`X-Accel-Buffering: no`、`X-Request-Id`、`Server: devproxy`。
- 错误响应另加 `Cache-Control: no-store`，纯文本，不包含 token、query 或内部错误。
- HTML/SVG 等活动内容仍内联展示，由 CSP sandbox 禁用脚本并使其 origin 变为 opaque。

## 重定向

- 由 `http.Client` 跟随，最大 `max_redirects` 跳。
- 每跳校验 scheme/端口/userinfo/IP；文件入口拒绝 `ghcr.io`。
- 规则模式允许：同 host、原 host 子域、内置 `*.githubusercontent.com`、配置的 `redirect_hosts`。
- `open=true` 允许任意公网 host，但仍拒绝 `ghcr.io`。
- 每次重定向删除 `Referer`、Cookie、Authorization；保留 `Range` 等安全头。
- 目标被拒、跳数超限、目标解析失败 → 502；不把未授权 `Location` 传给客户端。

## 流式与条件请求

- 固定缓冲区流式复制，不整体缓冲；`Content-Length` 已知时透传，未知时 chunked。
- `HEAD` 只写头并关闭上游 body；`304` 不写 body；`416` 与上游状态码原样返回。
- `Range`/`If-Range` 透传；206 的 `Content-Range`/`Content-Length`/`Accept-Ranges` 回传。
- 客户端断开取消上游 context；上游读取错误在响应头已写出后只结束流并记录，不改状态码。
- 不缓存内容；透传上游缓存头，不注入本地缓存策略。

## 错误语义

| 场景 | 状态 |
|---|---|
| 缺 token/无效/禁用/过期 | 401 |
| URL 解析失败、userinfo、控制字符、路径穿越 | 400 |
| URL 超长 | 414 |
| 方法不支持 | 405 + `Allow: GET, HEAD` |
| `/v2/...` | 404 |
| 规则不匹配 | 403 |
| scheme/端口不允许、私网/回环/保留地址、`ghcr.io` | 403 |
| 重定向被拒/跳数超限/目标非法/`ghcr.io` | 502 |
| 配额/并发超限 | 429 + `Retry-After` |
| 上游 DNS/连接/TLS/响应头失败 | 502/504 |
| 上游 4xx/5xx | 原样状态码 + 允许的响应头 |
| 上游 401/403 | 状态码透传，剥离 `WWW-Authenticate` |
| `gh/repo/` 路径非法 | 400 |
| `gh/repo/` 仓库/版本不存在 | 404 |
| `gh/repo/` 元数据上游失败/限流 | 502 / 429 + `Retry-After` |
| 客户端中止 | 日志 499，不再写响应 |

## 日志

每条请求日志包含：

```text
time, level, msg=request, entry=files, request_id, token(name), method,
upstream_host, upstream_path, status, bytes, duration_ms, client_ip,
user_agent, error
```

- 不含 URL token、完整代理 URL、query、上游 `Set-Cookie`、请求头集合。
- 鉴权失败只记录 request id、entry、client IP、status 与错误类别。
- 客户端中止记录 499；已发送字节计入配额。
- 日志在请求结束后写入；日志失败不回滚响应。

## 示例

```bash
TOKEN=dp-...
curl -i  "https://files.example.com/$TOKEN/https://raw.githubusercontent.com/golang/go/master/README.md"
curl -I  "https://files.example.com/$TOKEN/https://github.com/golang/go/blob/master/README.md"
curl -i -r 0-99 "https://files.example.com/$TOKEN/https://raw.githubusercontent.com/golang/go/master/README.md"
curl -i  "https://files.example.com/$TOKEN/https://github.com/cli/cli/releases/download/v2.108.0/gh_2.108.0_linux_amd64.tar.gz"
curl -i  "https://files.example.com/$TOKEN/gh/repo/jquery/jquery@3.6.4/dist/jquery.min.js"
curl -i  "https://files.example.com/$TOKEN/gh/repo/jquery/jquery@latest/dist/jquery.min.js"
curl -i  "https://files.example.com/$TOKEN/gh/repo/jquery/jquery@3.6/dist/jquery.min.js"
curl -i  "https://files.example.com/$TOKEN/gh/rel/cli/cli@latest/<asset>"
curl -i  "https://files.example.com/$TOKEN/gh/rel/cli/cli@v2.108.0/gh_2.108.0_linux_amd64.tar.gz"
```

## 边界与测试

- `https://` 路径依赖前置代理保留重复斜杠；应用同时接受 `https:/` 容错。
- 文件入口不处理 Registry；`/v2/` 一律 404。
- 需覆盖：所有容错形式、编码 path、点段、`ghcr.io` 初始/重定向、所有改写站点、`gh/repo/` 版本选择/latest 回退/规则/元数据错误、`gh/rel/` latest/tag/asset/规则、非能力 `gh` 路径 400、Range/HEAD/304/302、配额、头清洗、日志脱敏。
- 测试矩阵见 [测试](../testing.md)。
