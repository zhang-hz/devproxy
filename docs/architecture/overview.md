# 系统全景与运行时

## 定位与边界

devproxy 是一个单进程、配置驱动的 HTTP 文件与 OCI 镜像拉取反代。同一份 TOML 配置驱动两个独立监听端口：

- **文件入口**：`/<token>/https://<upstream>...`，处理 GitHub raw、Release 资产、站点网页到 raw 的改写，以及规则允许的通用 HTTP(S) 文件（`ghcr.io` 除外）。
- **Registry 入口**：`/v2/<token>/<repository>/...`，实现 GHCR 公开镜像的 OCI/Docker Distribution V2 拉取；代理内部获取并注入 GHCR 匿名 bearer token。

两个入口由外部反向代理按域名映射到同一进程的两个回环端口；它们共享 token 集合、规则、配额、配置快照、GHCR 认证 token 缓存与 GitHub refs 元数据缓存，但路由、响应头和失败语义各自独立。系统没有管理面、数据库、内容缓存或后台任务。软件概念与边界见 [软件概念](../concept.md)。

## 拓扑

```text
文件客户端（浏览器 / curl / 包管理器）
        │  HTTPS files.example.com/<token>/https://...
        ▼
反向代理 server: files
        │  127.0.0.1:8080
        ▼
┌─────────────────────────────────────────────────────────────────┐
│ devproxy（单一 Go 进程）                                        │
│                                                                 │
│  文件路由    /<token>/https://<upstream>...                      │
│  Registry 路由 /v2/<token>/<repository>/...                      │
│                                                                 │
│  共享运行时：配置快照 · token 索引 · 规则 · 配额 ·               │
│        GHCR bearer token 缓存 · GitHub refs 元数据缓存 · 日志     │
└─────────────────────────────────────────────────────────────────┘
        ▲  127.0.0.1:8081
        │
反向代理 server: ghcr
        ▲  HTTPS ghcr.example.com/v2/<token>/...
        │
Docker / Podman / crane / skopeo

出站 HTTPS：
  文件入口 → raw.githubusercontent.com / github.com / gitlab.com / codeberg.org ...
  Registry → ghcr.io/v2/... 与 ghcr.io/token
```

- 两个外部域名、两个反向代理 server 块、两个回环端口，但只有一个 Go 进程与一份配置文件。
- 文件域名与 Registry 域名是两个独立 origin；文件内容与 Registry JSON/blob 不共享路径空间。
- 配置是唯一持久状态；进程不写配置、数据库、内容缓存或请求日志文件；GitHub refs 元数据与配额计数仅在内存。
- `/healthz` 在两个入口都可用；`/robots.txt` 只在文件入口注册；`/v2/` 只在 Registry 入口注册。
- 系统不运行 Docker daemon/containerd，也不运行后台刷新任务；GHCR token 在请求路径上懒获取。

| 外部入口（示例） | 后端监听（示例） | 路由 | 用途 |
|---|---|---|---|
| `files.example.com` | `127.0.0.1:8080` | `/<token>/https://...` | GitHub 文件与通用 HTTP(S) 文件 |
| `ghcr.example.com` | `127.0.0.1:8081` | `/v2/<token>/<repository>/...` | GHCR 公开镜像拉取 |

两个外部域名由反向代理分别转发到对应端口；Go 进程只绑定这两个回环端口，不感知外部 Host，也不需要为文件入口配置公开域名。Registry 公开 origin 仅用于 `Link` 重写。

## 职责与所有权

| 组件 | 职责 | 不承担 |
|---|---|---|
| 文件客户端 | 用 token 构造文件 URL，发起 `GET`/`HEAD`，处理最终响应与重试 | 不直接访问被墙的上游；不持有 GHCR 凭证 |
| Docker/OCI 客户端 | 用镜像引用 `ghcr.example.com/<token>/<owner>/<image>:tag` 发起标准 Registry V2 请求，校验 digest | 不参与 GHCR 认证挑战；不直接访问 ghcr.io |
| 反向代理 | 两个域名的 TLS 终止、公网边界、访问日志；按域名转发到对应回环端口 | 不承载 token 校验、规则授权、Registry 认证或内容缓存 |
| 应用粗粒度限速 | 固定 100 req/s/IP、burst 200 的进程内令牌桶 | 不是 token 配额，不能替代边缘限速 |
| 文件路由 | 保留路由、方法限制、token 提取、文件 URL 解析与站点改写、`gh/repo/` 版本路由、`gh/rel/` Release 附件路由、响应头处理 | 不读取大响应体到内存；不做内容渲染 |
| GitHub 版本解析 | 读取公开仓库 Git refs 元数据，解析精确 tag/范围/latest，构造 raw URL | 不使用 PAT/REST API；不缓存文件内容；不代理 git clone |
| Registry 路由 | `/v2/` 探测、token/仓库/操作路径解析、Registry 头处理、tags `Link` 重写 | 不实现 push/upload/catalog；不缓存 manifest/blob |
| Token broker | 按仓库获取、缓存、刷新 GHCR bearer token；单飞请求 | 不向客户端暴露 token；不持久化；不获取 PAT |
| 鉴权与授权 | token 哈希查找、启停/过期检查、文件/Registry 规则或 `open` 判定 | 不保存请求历史；不提供管理接口 |
| 配额器 | 全局/单 token 并发、QPS、日请求、日字节计数；两个入口共享 | 不持久化；不跨进程共享 |
| 上游客户端 | SSRF 安全拨号、TLS 校验、重定向策略、流式读取、Registry bearer 注入 | 不重新匹配仓库规则；不校验 digest；不改写内容 |
| 配置管理 | 单一 TOML 解析、默认值/校验、`SIGHUP` 原子替换、两个监听地址 | 不在运行时修改配置文件；不回写 token |
| 配置文件 | token、规则、配额、`open`、两个监听地址、scheme/端口、Registry 公开 origin、重定向白名单的唯一来源 | 不进入版本库；不由服务端自动生成 |
| 上游站点 | 提供文件内容、manifest、blob、状态码与重定向 | 不保证内容安全或可用性 |

**所有权转移**：文件 URL、Docker 镜像引用与上游响应都是不可信输入。请求进入 devproxy 后，URL token、仓库名、操作段与规范化后的上游目标由请求准入逻辑解释；是否放行由配置快照决定。GHCR bearer token 是代理自己获取的临时凭证，不归客户端所有，也不离开代理。响应字节不归系统所有，只做流式转发；系统不产生持久请求状态。

## 运行时形态

- Go 单二进制，`CGO_ENABLED=0` 构建；运行时依赖只有标准库与 TOML 解析库。
- 进程同时创建两个 `http.Server`：文件入口与 Registry 入口。两个监听地址都来自同一份配置；任一地址绑定失败，进程启动失败，不进入半可用状态。
- 文件入口与 Registry 入口使用不同路由集合；走错入口返回 404，不做跨入口回退或重定向。
- 两个监听地址默认都是回环地址，由外部 nginx/Caddy 终止 TLS；不内置 TLS/ACME。
- 配置路径由启动参数指定；启动时读取并校验。服务不写配置文件，也不监听文件变更事件；热加载只由 `SIGHUP` 触发。
- 没有数据库、内容缓存目录、日志文件或后台 goroutine 定时器。唯一可变运行时状态是内存配额计数、并发信号量、GHCR bearer token 缓存与 GitHub refs 元数据缓存。
- GHCR token 缓存按仓库懒加载；没有后台刷新任务，过期或上游 401 时在请求路径上刷新。
- 日志写 stderr，由 systemd/journald 收集；每条日志标注 `entry=files` 或 `entry=registry`。
- 进程收到 `SIGTERM`/`SIGINT` 后停止两个 server 接收新请求，等待在途请求结束或超时退出。
- `SIGHUP` 替换两个入口共享的配置快照；监听地址与进程级资源不变，需重启。Registry 公开 origin 与规则、token、配额一起热加载。

## 数据流与控制流

### 文件请求

1. 反向代理把文件域名请求转发到文件监听端口；`client_ip` 取自信任代理链。
2. 文件路由先匹配 `/healthz` 与 `/robots.txt`；其余请求解析首个路径段作为 token。
3. 鉴权：对 token 求 SHA-256 并在请求所加载的快照索引中查找；不存在、禁用或过期返回 401。
4. 解析 token 之后的剩余路径与 query，得到上游 URL；接受完整 URL、被折叠的 `https:/` 与无 scheme 的 `host/path`。
5. 应用站点改写；对原始 URL 与改写后 URL 做路径安全校验（`.`/`..`、编码后的点段、反斜杠、NUL、控制字符），保留百分号编码与 query。
6. 授权：`open=true` 时跳过规则；否则用原始或改写后的 host/path 匹配规则。无匹配返回 403。
7. 目标检查：scheme 与端口必须在允许集合中；host 为 `ghcr.io` 时直接返回 403（GHCR 只走 Registry 入口）；userinfo 已在解析阶段拒绝。
8. 配额准入：全局并发 → 单 token 并发 → QPS → 日请求/日字节余额；拒绝时释放并发信号量并返回 429。
9. 构造上游请求：只发送允许的请求头，`Accept-Encoding: identity`，使用 devproxy 自己的 User-Agent；不转发客户端 Cookie、Authorization、Referer、X-Forwarded-* 或请求体。
10. 上游响应到达后，若方法为 `GET`、`Content-Length` 已知且会超过当日剩余字节额度，关闭响应并返回 429；已知长度会先原子预留额度，未知长度按块原子预留。写响应头后流式复制，额度耗尽即中断流。
11. 请求结束（成功、失败或客户端断开）时释放并发信号量；记录状态、字节数、耗时与错误类别。

### Registry 拉取

1. Docker/OCI 客户端把镜像引用解析为 Registry 域名与仓库路径，先请求 `GET /v2/`。
2. Registry 入口直接返回 200、`Docker-Distribution-Api-Version: registry/2.0` 与空 JSON，不访问上游，也不发起认证挑战。
3. 后续请求形如 `/v2/<token>/<repository>/<operation>`；入口解析 `/v2/` 之后的首段 token，剩余部分为仓库与操作，拒绝空仓库与未知操作。
4. 鉴权：token 哈希查找与启停/过期检查；失败返回 401，不产生上游请求。
5. 映射上游目标：固定为 `https://ghcr.io/v2/<repository>/<operation>`，query 原样保留；客户端不能指定 host、scheme 或端口。
6. 授权：`open=true` 时跳过规则；否则用 `ghcr.io` 与上游 `/v2/<repository>/...` 路径匹配规则。无匹配返回 403。
7. 配额准入：与文件入口共享全局/单 token 并发、QPS、日请求与日字节余额。Docker 拉取会被拆成多个请求，逐请求计数。
8. Token broker：按仓库查内存缓存；未命中时用单飞请求获取 `https://ghcr.io/token?service=ghcr.io&scope=repository:<repository>:pull`，解析 `token` 字段并缓存。
9. 上游请求：附加 `Authorization: Bearer <GHCR token>`，复制允许的 Registry 请求头（`Accept`、`Range`、`If-*`），忽略客户端 Authorization。上游返回 401 时丢弃缓存、重取一次并重试；仍为 401 则返回 401 且不带 `WWW-Authenticate`。
10. 上游响应：保留 Registry 关键头，按配置的 Registry 公开 origin 重写 tags 分页 `Link`，剥离 `WWW-Authenticate` 与污染头，流式复制 body，按实际写出字节累加日计数。
11. 请求结束释放并发信号量，记录入口、token 名称、仓库、操作、状态、字节、耗时与错误类别；不记录 token 或 GHCR token。

### 配置加载与热加载

1. 启动时读取唯一 TOML，应用默认值，拒绝未知字段、重复 token 名称/secret、非法 glob、非法配额、非法时区/CIDR/端口、非法监听地址与保留 token 值。
2. 校验两个监听地址均存在且不同；校验 Registry 公开 origin 是合法 HTTP(S) origin；校验 token 符合 Registry 仓库组件语法。
3. 校验通过后构建不可变快照：两个监听地址、token 哈希索引、规则列表、配额默认值、`open`、允许的 scheme/端口、Registry 公开 origin、重定向白名单与最大跳转数、信任代理、配额时区。
4. 两个入口的 handler 在请求开始时只取一次快照指针；鉴权、规则、配额、客户端 IP 解析、日切时区、Registry 公开 origin 与重定向策略都来自同一快照。
5. `SIGHUP` 触发重新解析；成功则原子替换两个入口共享的快照，失败则保留旧快照并记录错误。
6. 两个监听地址在热加载时记录告警并忽略，需重启；Registry 公开 origin 可热加载，用于后续 `Link` 重写。
7. 配额计数与 GHCR token 缓存按 token secret 哈希/仓库键保留，不因热加载清空；进程重启时全部清零。
8. 配置文件对其他用户可读或组可写会拒绝启动；`open=true`、无 token、无规则、非回环监听或允许 http 会记录安全/配置告警，这些情况不阻止进程启动，但请求会按 401/403 或全局放开语义处理。

### 上游传输与重定向

1. 两个入口共用专用 Transport：禁用环境变量代理，TLS 1.2 以上，证书正常校验，连接池复用，响应头超时 30 秒，TLS 握手超时 10 秒；每次上游请求有 30 分钟总时限，响应写入有 60 秒空闲 deadline。
2. `DialContext` 的 `Control` 拿到实际拨号 IP，拒绝 loopback、RFC1918、link-local、ULA、CGNAT、multicast、unspecified 等非公网地址，防止 DNS 在预检与拨号之间切换。
3. 文件入口的 302 由 `http.Client` 跟随，最多 `max_redirects` 跳；每跳重新校验 scheme、端口、userinfo 与 IP，并按重定向策略检查 host。
4. Registry 入口的上游 host 固定为 `ghcr.io`；blob/manifest 如发生重定向，同样逐跳校验，且不允许被重定向到客户端指定的 host。
5. 重定向请求删除 `Referer`（含代理 URL 与 token）、Cookie 与 Authorization；`Range` 等安全头保留。
6. 规则模式下允许的重定向 host：与原 host 相同、原 host 的子域、内置 `*.githubusercontent.com`、配置的重定向白名单。`open=true` 时允许任意公网 host，但文件入口的初始与重定向目标都不允许 `ghcr.io`。
7. 重定向被拒、跳数超限或目标解析失败返回 502；不把未授权的 `Location` 传给客户端。
8. 上游 4xx/5xx 按入口语义传递；Registry 401 先走 token 刷新流程，文件 401 原样透传；连接、DNS、TLS 或响应头超时分别映射为 502/504。

## 核心机制

### 双入口路由与 token 位置

文件入口的规范形式：

```text
https://files.example.com/<token>/https://<upstream-host>/<path>?<query>
```

Registry 入口的固定形式：

```text
https://ghcr.example.com/v2/<token>/<repository>/<operation>
```

对应的 Docker 镜像引用：

```text
docker pull ghcr.example.com/<token>/<owner>/<image>:tag
```

- 文件入口把首个路径段作为 token；Registry 入口把 `/v2/` 之后的首个仓库路径段作为 token。两者使用同一 token 集合。
- token 必须是 Registry 仓库组件：小写字母/数字，内部可用 `-`，不能以 `-` 开头或结尾；生成器默认使用 `dp-` 前缀。该约束同时满足文件 URL 与 Docker 镜像引用。
- 保留路径：文件入口 `/healthz`、`/robots.txt`；Registry 入口 `/healthz`、`/v2/`。保留值不能作为 token。
- 文件入口不需要在配置中记录公开域名；Registry 入口记录公开 origin，仅用于 tags 分页 `Link` 重写，不用于鉴权、路由或 Host 信任。
- 文件入口 `/v2/...` 返回 404；Registry 入口 `/<token>/https://...` 也返回 404；两个入口不互相回退。
- Registry 入口的 `GET /v2/` 返回 200、`Content-Type: application/json`、`Docker-Distribution-Api-Version: registry/2.0` 与 `{}`；不要求 token，不访问上游。
- 两个入口都使用自定义根 handler；不使用 `http.ServeMux` 匹配根路径，避免清理重复斜杠并 301，破坏文件入口的完整 URL 形式。
- 文件域名的反向代理必须保留重复斜杠（例如 nginx 的 `merge_slashes off`）；应用同时接受被折叠的 `https:/` 形式，但上游 path 内的 `//` 仍可能被前置代理归并。
- 两个域名的反向代理访问日志和错误日志必须关闭或脱敏，因为文件 token 与 Docker 仓库首段 token 都会出现在路径中。

### 文件 URL 解析与站点改写

文件入口的 token 之后是上游 URL（可带或不带 scheme）；为兼容反向代理对 `//` 的折叠，也接受 `https:/host/path` 与无 scheme 的 `host/path`（默认补 `https://`）。路径与 query 保持原始编码；站点改写只在路径 segment 边界上替换固定结构。

| 输入站点/路径 | 改写后的上游 |
|---|---|
| `github.com/{owner}/{repo}/blob/{rest}` | `raw.githubusercontent.com/{owner}/{repo}/{rest}` |
| `github.com/{owner}/{repo}/raw/{rest}` | `raw.githubusercontent.com/{owner}/{repo}/{rest}` |
| `github.com/{owner}/{repo}/releases/download/...` | 保持原样，由 devproxy 跟随 302 |
| `github.com/{owner}/{repo}/archive/...` | 保持原样，由 devproxy 跟随 302 |
| `gitlab.com/.../-/blob/{rest}` | `gitlab.com/.../-/raw/{rest}` |
| `codeberg.org` / `gitea.com` 的 `/src/branch/`、`/src/tag/`、`/src/commit/` | 对应 `/raw/branch/`、`/raw/tag/`、`/raw/commit/` |
| 其他 host/path | 原样透传 |

路径安全规则：

- 文件 token 只允许 Registry 仓库组件字符；不能是保留路径值。
- 上游 URL 不能带 userinfo，不能包含反斜杠、NUL 或控制字符。
- 文件入口拒绝 host 为 `ghcr.io` 的目标；Registry API 与匿名 token 端点只能经 Registry 入口访问。
- 解码后包含 `.` 或 `..` segment、或编码后的点段，直接拒绝；防止规则前缀被路径穿越绕过。
- 规则匹配使用解码后的 path；实际出站使用保留编码的 path；query 原样传递。
- 超过长度上限的 URL 返回 414。

### Registry API 表面与路径映射

Registry 入口只暴露拉取所需的操作：

| 方法 | 路径 | 行为 |
|---|---|---|
| GET / HEAD | `/v2/` | 200 + Registry API 版本头；不认证、不访问上游 |
| GET / HEAD | `/v2/<token>/<repository>/manifests/<reference>` | 映射到 `ghcr.io` 同名路径，注入 bearer token |
| GET / HEAD | `/v2/<token>/<repository>/blobs/<digest>` | 流式返回 blob，支持 Range |
| GET | `/v2/<token>/<repository>/tags/list` | 返回 tags；重写分页 `Link` |
| GET | `/v2/<token>/<repository>/referrers/<digest>` | 透传 OCI referrers 响应 |
| 其他方法 | 任意 | 405，不读取请求体 |
| 其他路径 | `_catalog`、`blobs/uploads`、`blobs/uploads/<uuid>` 等 | 404 或 405；不支持 push/delete |

- 仓库路径可以包含 `/`；操作段从路径末尾识别，token 只从 `/v2/` 后第一段剥离。
- 仓库与操作路径在解码后拒绝 `.`/`..` segment、反斜杠、NUL 与控制字符；防止路径穿越把请求导向 `ghcr.io/token` 或 `/v2/` 之外的路径。
- Registry 上游路径固定以 `/v2/` 开头；代理不把客户端路径直接拼到 host 根，而是剥离 token 后重建 `/v2/<repository>/<operation>`。
- `<reference>` 可以是 tag 或 digest；`<digest>` 保留 `sha256:` 形式与 URL 编码。
- query 原样传递，包括 tags 分页的 `n` 与 `last`。
- 客户端 Authorization 被忽略；代理只使用 token broker 提供的 GHCR bearer token。
- Registry 入口不提供对外 `/token` 端点，不返回 `WWW-Authenticate` 挑战；认证完全由代理承担。
- `/v2/` 的 200 响应不要求 URL token；真正访问仓库的请求才要求 token 与规则。

### GHCR Token Broker 与缓存

- 获取方式：`GET https://ghcr.io/token?service=ghcr.io&scope=repository:<repository>:pull`；使用代理 User-Agent，不携带客户端凭证。
- 响应解析 `token` 字段；不记录响应体、token 或 scope 中的敏感内容。
- 缓存键为仓库；同一仓库并发未命中时使用单飞，避免同时打 token 端点。
- 缓存只在内存、进程重启清空；`SIGHUP` 不清空，因为认证 token 与 URL token 配置无关。
- 上游返回 401 时使缓存失效、重新获取一次并重试；仍 401 则返回 401，且剥离上游 `WWW-Authenticate`，避免客户端被引向 ghcr.io。
- token 端点失败映射为 502/504；端点返回 429 时透传 429 与 `Retry-After`（若存在）。
- 缓存有界；淘汰不影响正确性，只影响是否需要重新获取。
- 不缓存 manifest、blob 或任何内容；Docker 客户端自行校验 digest。

### 规则与授权

- 规则由 host 与 path glob 组成：host 精确匹配或 `*.` 子域匹配；path 全路径锚定，`*` 匹配非 `/` 字符，`**` 匹配含 `/` 的任意字符，`?` 匹配单个非 `/` 字符。
- 文件入口同时检查原始 URL 与站点改写后的 URL，任一命中即放行。
- Registry 入口检查去掉 token 后的上游路径：`ghcr.io` + `/v2/<repository>/<operation>`；配置示例为 `ghcr.io` + `/v2/<owner>/<image>/**`。
- `open=true` 对两个入口都跳过规则，但仍执行 URL 安全、scheme/端口与 SSRF 检查。
- 两个入口共享规则集合与 token 集合；规则按 host 自然区分文件上游与 `ghcr.io`。
- 规则模式下没有任何匹配返回 403；规则列表为空时全部反代请求被拒绝。
- 规则匹配无状态、无顺序依赖；启用/禁用与集合变更通过配置快照生效。

### SSRF、响应头与内容隔离

- 文件入口的 scheme/端口白名单在初始请求与每次重定向时检查；Registry 入口固定 HTTPS/443 与 `ghcr.io`，不接受用户指定 host。
- 上游请求头白名单：`Range`、`If-Range`、`If-None-Match`、`If-Modified-Since`、`Accept`；固定 `Accept-Encoding: identity`，固定 `User-Agent: devproxy/<version>`；Registry 请求额外由代理设置 `Authorization: Bearer`。
- 文件响应头白名单：`Content-Type`、`Content-Length`、`Content-Range`、`Accept-Ranges`、`ETag`、`Last-Modified`、`Cache-Control`、`Expires`、`Content-Disposition`、`Content-Encoding`、`Vary`、`Retry-After`。
- Registry 响应头在文件白名单基础上增加：`Docker-Content-Digest`、`Docker-Distribution-Api-Version`、`OCI-Subject`、`Link`（重写后）。
- 剥离：`Set-Cookie`、`Strict-Transport-Security`、`Alt-Svc`、`Clear-Site-Data`、`WWW-Authenticate`、`Proxy-Authenticate`、`Public-Key-Pins` 与 hop-by-hop 头。
- 所有响应附加 `Content-Security-Policy: sandbox`、`X-Content-Type-Options: nosniff`、`Referrer-Policy: no-referrer`、`X-Robots-Tag: noindex, nofollow`、`X-Accel-Buffering: no`、`X-Request-Id` 与 `Server: devproxy`。
- 文件 HTML/SVG 等活动内容仍内联展示，但 `CSP: sandbox` 禁用脚本并使其 origin 变为 opaque；Registry JSON/blob 附带这些头不影响 Docker 客户端。
- Registry `Link` 只允许重写到配置的 Registry 公开 origin 与 `/v2/<token>/<repository>/...`；无法安全解析时丢弃 `Link`，不回传指向 ghcr.io 的绝对地址。
- 文件入口错误为纯文本；Registry 入口错误使用 Docker Registry JSON 错误结构（`errors[].code` 与 `errors[].message`），不包含 token、GHCR token、上游 URL 的 query 或内部错误细节。所有错误响应带 `Cache-Control: no-store`。

### 流式传输、Range 与条件请求

- 两个入口都只允许 `GET`/`HEAD`；其他方法返回 405 并带 `Allow: GET, HEAD`（Registry 的推送路径返回 405，不读取 body）。
- 上游响应体使用固定大小缓冲区流式复制到客户端，不整体缓冲；`Content-Length` 已知时透传，未知时由 Go 使用 chunked。
- `HEAD` 只复制响应头并关闭上游 body；`304` 不写 body；`416` 与上游状态码原样返回。
- 文件 `Range`/`If-Range` 透传；Registry blob 的 `Range` 用于断点续传/分段拉取，206 的 `Content-Range`/`Content-Length`/`Accept-Ranges` 原样回传。
- 条件请求头透传，`ETag`/`Last-Modified`/`Cache-Control` 回传；系统自身不缓存，也不注入自己的缓存策略。
- Docker 多架构拉取会先取 index、再取子 manifest、再取 layers；每一步都是独立请求，分别经过鉴权、规则与配额。
- 客户端断开时取消上游请求上下文，关闭 body，释放并发信号量；上游读取错误在已写响应头后无法改写状态码，只记录失败并结束流。
- 响应头已写出后再发生配额超限不会回滚已发送字节；未知长度流会在额度耗尽时立即中断，日字节计数按实际写出量累加。

### 限流与配额

- 每个 token 的 QPS 使用令牌桶，桶容量为 `max(1, qps)`；`qps=0` 表示不限制。
- 每日请求数在准入时累加（无论上游结果）；每日出站字节在响应结束时按实际写出量累加；两者按 `quota_timezone` 的本地日期切换。
- 并发限制分全局与单 token 两级；均使用非阻塞信号量，满时立即 429，不排队。
- 两个入口使用同一配额器与同一 token 键；Docker pull 的多个请求与文件请求共享 QPS、日请求、日字节与并发额度。
- 准入顺序：全局并发 → 单 token 并发 → QPS → 日请求/日字节余额。任一步失败释放已获取的并发信号量。
- 429 带 `Retry-After`：QPS/并发为 1 秒；日配额为距下一个本地零点的秒数。
- 若 `GET` 请求的上游给出 `Content-Length` 且已用字节加该长度超过日额度，在写响应头前返回 429；未知长度时按实际块原子预留，额度耗尽立即中断流。
- 计数只在内存；`SIGHUP` 按 token secret 哈希保留计数，进程重启清零。没有后台清理任务，日切换在请求路径上惰性完成。

### 日志与可观测

- 使用 `log/slog` 输出 JSON 到 stderr；每条请求日志包含 `time`、`level`、`msg=request`、`entry`（`files`/`registry`）、`request_id`、`token`（名称）、`method`、`upstream_host`、`upstream_path`、`status`、`bytes`、`duration_ms`、`client_ip`、`user_agent`、`error`。
- Registry 日志额外包含 `repository` 与 `operation`；不记录 token、GHCR token、完整代理 URL、query、上游 `Set-Cookie` 或请求头集合。
- 鉴权失败日志只记录 request id、入口、client IP、status 与错误类别，不记录首个路径段（文件 token）或 `/v2/` 后的 token 段。
- 客户端在响应完成前断开时，日志使用 499 表示客户端中止；已发送字节仍计入配额。
- `/healthz` 在两个入口都只返回 `ok`，不检查外部依赖；文件入口 `/robots.txt` 返回 `Disallow: /`；Registry 入口 `/v2/` 返回版本信息。
- 系统不提供指标端点、日志页面或告警；运行观测由 journald 与外部监控承担。

## 状态与并发不变量

- 配置快照不可变；两个入口的请求在生命周期内只读取一个快照。`SIGHUP` 生成新快照后原子替换，读者不会看到半个配置。
- 两个监听地址、TLS 边界与进程级资源在运行期间不变；热加载影响除监听地址外的配置：token、规则、配额、`open`、scheme/端口、Registry 公开 origin、重定向白名单与最大跳转数、信任代理、配额时区。
- 配额计数以 token secret 的 SHA-256 为键，由互斥锁保护；两个入口共享同一键；同名不同 secret 不共享计数。
- GHCR token 缓存以仓库为键，由互斥锁保护；同一仓库的未命中请求合并为单飞；缓存不持久化，重启清空。
- 并发信号量遵循"先全局、后 token"的获取顺序，释放顺序相反；获取失败时不会持有未释放的信号量。
- 在途请求不因配置删除 token 而中止；其后续重定向仍使用同一快照的重定向策略与资源约束。
- 文件请求的 token 只从首个路径段解释；Registry 请求的 token 只从 `/v2/` 后首段解释；两者不交叉回退。
- Registry 仓库路径映射是确定性的：剥离 token 后，上游 path 与客户端 `/v2/` 之后的剩余 path 相同；代理不解析或改写 manifest/blob 内容。
- 上游响应流与请求上下文绑定；客户端断开、30 分钟上游总时限、60 秒写空闲超时或写失败都会关闭上游 body 并释放信号量。
- 重定向跳数有界；SSRF 检查发生在每次实际拨号，而不是只检查初始 host。
- 规则匹配与站点改写是纯函数，不读取可变全局状态；Registry `Link` 重写只使用配置的公开 origin。
- 系统无持久写入，因此不存在跨进程锁、数据库事务或崩溃恢复问题；重启后的唯一状态是新配置与空计数/空 token 缓存。
- 日志在请求结束后写入；日志写入失败不回滚响应，也不影响配额计数。

## 失败语义

| 场景 | 行为 |
|---|---|
| 缺少 token / token 不存在 / 禁用 / 过期（文件） | 401，纯文本，不泄露 token 是否存在 |
| 缺少 token / token 不存在 / 禁用 / 过期（Registry） | 401，无 `WWW-Authenticate` |
| 文件 URL 无法解析、含 userinfo、控制字符或路径穿越 | 400 |
| 文件 URL 超长 | 414 |
| 文件域名收到 `/v2/...`，或 Registry 域名收到文件路径 | 404；两个入口不互相回退 |
| Registry 路径缺少仓库/操作，或访问 `_catalog`/uploads | 404 |
| Registry 路径含 `.`/`..`、反斜杠、NUL 或控制字符 | 400 |
| Registry 路径/query 超长 | 414 JSON `NAME_INVALID` |
| 方法不是 GET/HEAD | 405 + `Allow: GET, HEAD` |
| 规则模式无匹配 | 403 |
| 文件初始目标 scheme/端口不允许，或为私网/回环/保留地址 | 403 |
| 文件入口目标为 `ghcr.io` | 403；GHCR 只允许经 Registry 入口 |
| `gh/repo/` 或 `gh/rel/` 路径非法 | 400 |
| `gh/repo/` 仓库/版本不存在 | 404 |
| `gh/repo/` 元数据失败/限流 | 502 / 429 + `Retry-After` |
| `gh/repo/` 无 raw host 规则或 `gh/rel/` 无 github release 规则 | 403 |
| `gh/rel/` tag/asset 不存在 | 上游 GitHub 404 |
| 文件入口重定向到 `ghcr.io` | 502；不跟随 |
| Registry 目标固定为 `ghcr.io`；任何构造/解析异常 | 502 |
| 重定向目标被策略拒绝、跳数超限、目标非法 | 502 |
| QPS/日请求/日字节/并发超限 | 429 + `Retry-After` |
| GHCR token 端点失败/超时 | 502/504 |
| GHCR token 端点 429 | 429 + 透传 `Retry-After`（若存在） |
| GHCR 上游 401 且刷新 token 后仍 401 | 401，剥离 `WWW-Authenticate`，不向客户端发起挑战 |
| GHCR 私有或不存在仓库 | 上游 401/403/404；公开范围外，不重试认证 |
| 上游 4xx/5xx | 按允许的响应头透传状态码 |
| 客户端在响应完成前断开 | 不再写响应；日志记录 499，已发送字节计入配额 |
| `GET` 的 `Content-Length` 将超过日字节额度 | 写响应头前 429，关闭上游 body |
| `Link` 无法安全重写 | 丢弃 `Link`，不返回指向 ghcr.io 的绝对地址 |
| 启动配置缺失/非法、任一监听端口绑定失败 | 进程退出非 0，不进入半可用状态 |
| 热加载配置非法 | 保留旧快照，记录错误，继续服务 |
| 热加载修改监听地址 | 记录告警并忽略，需重启 |
| token/规则为空 | 进程可启动；无 token 时全部 401，有 token 但规则模式无规则时全部 403；启动日志告警 |

## 技术边界

- Go 1.27+；标准库 + TOML 解析库；`CGO_ENABLED=0`；单二进制。
- 一份 TOML、两个回环监听端口、两个独立路由；外部反向代理按两个域名分别转发并终止 TLS。
- 文件入口支持 GitHub/GitLab.com/Codeberg/Gitea.com 自动改写与通用 HTTP(S) 文件（`ghcr.io` 除外）；Registry 入口固定 GHCR。
- Registry 只支持公开镜像拉取；不支持 push/delete/catalog/uploads/私有仓库/PAT/其他 OCI registry。
- 不缓存内容；GHCR bearer token 与 GitHub refs 元数据仅在内存缓存；配额计数仅在内存；进程重启清零。
- 不运行 Docker daemon/containerd；不内置 TLS/ACME；不提供 UI、管理 API、数据库、CORS、指标端点或后台任务。
- 部署由 systemd 管理，配置为只读 TOML；日志走 journald。
- 配置字段、部署清单与验收命令见 [配置详细设计](../design/config.md)、[CLI、运行与部署详细设计](../design/operations.md) 与 [测试与验收](../testing.md)。

## 文档地图

- [软件概念](../concept.md)：定位、保证、范围、术语与成功判据。
- [文档索引](../README.md)：文档入口。
- [详细设计索引](../design/README.md)：配置、组件、两个入口、安全与部署设计。
- [配置详细设计](../design/config.md)：TOML 字段、默认值、校验与热加载。
- [组件与运行时详细设计](../design/components.md)：核心类型、并发不变量、启动/关闭与包落点。
- [文件入口详细设计](../design/file-entry.md)：文件 URL、站点改写、Range/HEAD/302 与错误。
- [Registry 入口详细设计](../design/registry-entry.md)：GHCR V2、token broker、Link 与错误。
- [安全详细设计](../design/security.md)：威胁模型、SSRF、凭证与响应隔离。
- [CLI、运行与部署详细设计](../design/operations.md)：命令、信号、systemd 与双域名反向代理。
- [测试与验收](../testing.md)：测试矩阵、替身、命令与手工验收。
- [开发与协作约束](../../AGENTS.md)：工作方式、技术边界、测试与安全规则。
