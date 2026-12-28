# 组件与运行时详细设计

## 定位

本文把 [系统全景与运行时](../architecture/overview.md) 中的职责落到可实现的组件、类型与并发契约上。系统是单一 Go 进程，内部有两个 `http.Server`、一个共享运行时、一个共享配额器、一个共享 GHCR token broker 与一个共享 GitHub refs 元数据解析器。本文不重复两个入口的完整 HTTP 契约，文件入口见 [文件入口](file-entry.md)，Registry 入口见 [Registry 入口](registry-entry.md)。

## 运行时组件图

```text
CLI / main
  ├── config.Load + Validate ──► SnapshotBuilder ──► atomic Snapshot
  │                                                   │
  │                         ┌─────────────────────────┴─────────────────────┐
  │                         ▼                                               ▼
  │                  file http.Server                              registry http.Server
  │                  /healthz /robots.txt                         /healthz /v2/
  │                  /<token>/...                                  /v2/<token>/...
  │                         │                                               │
  │                         └──────────────┬────────────────────────────────┘
  │                                        ▼
  │                    Auth · Rewrite · Rules · Limiter · Netguard · Headers · Log
  │                                        │
  │                                        ├── file upstream client
  │                                        ├── GitHub refs resolver → github.com/info/refs
  │                                        └── GHCR broker → ghcr.io/token
  │
  └── signal loop（SIGHUP / SIGTERM / SIGINT） + graceful shutdown
```

## 核心类型与所有权

| 类型 | 内容 | 所有权/不变量 |
|---|---|---|
| `Config` | TOML 根：两个监听地址、Registry 公开 origin、open、scheme/端口、重定向、信任代理、时区、limits、tokens、rules | 只由配置加载器创建；校验后不可变；请求不直接读取 |
| `Snapshot` | 请求可见的不可变运行时视图：token 哈希索引、规则集合、解析后的 limits、open、scheme/端口、重定向策略、Registry 公开 origin、信任代理、时区 | 原子替换；请求生命周期内只读一次 |
| `Token` | 名称、secret SHA-256、启停、过期时间、解析后的配额 | secret 明文只在配置加载阶段存在；运行时不写日志 |
| `Rule` | 名称、host 匹配器、path glob、启停 | 编译后只读；无顺序依赖 |
| `FileTarget` | scheme、host、port、转义 path、解码 path、raw query、原始 URL、改写来源 | 由文件 URL 解析器创建；经过安全校验后才能进入授权 |
| `RegistryRequest` | URL token 哈希、repository、operation、reference、raw query | 由 Registry 路径解析器创建；repository 已剥离 token 并校验 |
| `Lease` | 已获取的全局/单 token 并发、token 哈希、请求开始时间 | 请求结束必须且只能释放一次；日字节通过原子预留/退款计算 |
| `GHCRToken` | bearer token 字符串、获取时间 | 只存在 broker 内存；不出现在日志/响应；过期通过 401 刷新 |
| `GHVersionRequest` | owner、repo、version selector、file path | 由 `gh/repo/` 路径解析器创建；owner/repo/selector 经过严格校验 |
| `GHReleaseRequest` | owner、repo、tag/latest、asset | 由 `gh/rel/` 路径解析器创建；不触发元数据解析 |
| `GHRefs` | 语义化 tag 列表、HEAD commit SHA、抓取时间 | 内存缓存 5 分钟；不缓存文件内容；不包含凭证 |
| `HTTPError` | 状态码、错误类别、可安全输出的消息 | 不包含 token、GHCR token、query 或上游内部细节 |

## 组件职责

### CLI 与进程生命周期

- 解析子命令与 `-config`；把配置错误映射为退出码 2，把监听/启动错误映射为退出码 2，把运行期错误交给日志与请求级状态。
- 创建两个 `net.Listener` 后再启动 serve；任一绑定失败时关闭已绑定的 listener 并以非 0 退出。
- 注册 `SIGHUP`、`SIGTERM`、`SIGINT`；信号循环是唯一协调点，不在请求路径上处理信号。
- 优雅退出：停止两个 server 接收新连接，等待在途请求完成或超时，关闭空闲连接，退出。
- 不启动后台任务；没有定时器、队列、数据库连接或缓存清理 goroutine。

### 配置加载与快照

- 读取单一 TOML；严格解码，未知字段报错；应用默认值；执行 [配置详细设计](config.md) 的全部校验。
- 构建 `Snapshot`：
  - token：对 secret 求 SHA-256，建立哈希索引；预计算每 token 的有效 limits；检查唯一性。
  - rules：编译 host 匹配器与 path glob；标记启用状态。
  - 目标策略：允许的 scheme/端口、Registry 公开 origin、重定向 host 集合、`max_redirects`。
  - 客户端 IP：解析 `trusted_proxies` 为前缀集合。
  - 时区：加载 IANA location。
- 发送给两个 handler 的 `Snapshot` 是不可变值；热加载生成新快照并原子替换。两个监听地址是冷配置：快照可携带其校验结果用于启动摘要/诊断，但请求决策与热加载替换都不使用它们。
- 不把 secret、GHCR token 或原始配置写入快照以外的任何日志/状态。

### 鉴权

- 输入：路径中的 token 字符串（文件入口首个路径段 / Registry 入口 `/v2/` 后首段）。
- 计算 SHA-256，在快照的 map 中查找；不存在、禁用、过期、保留值均返回统一的 401 语义。
- 不逐 token 线性比较 secret；map 键是哈希，避免长度/前缀侧信道，也避免 token 数量增长导致性能下降。
- 鉴权失败不分配配额、不触发上游、不记录 token 字符串。

### 文件 URL 解析与站点改写

- 输入：token 之后的原始转义路径与 query。
- 容错解析完整 URL、`https:/`、无 scheme 的 `host/path`；拒绝 userinfo、非 http/https、控制字符与超长输入。
- 保留百分号编码；站点改写只在 segment 边界替换 GitHub/GitLab/Codeberg/Gitea 固定结构。
- 生成原始与改写后的 `FileTarget`，对两者做路径安全校验；调用规则时两者都可命中。
- 文件入口在此阶段拒绝 `ghcr.io`（包括初始目标）；该限制先于规则和 `open`。
- 具体规则见 [文件入口](file-entry.md)。

### GitHub 版本解析（ghcdn）

- 输入：`gh/repo/<owner>/<repo>[@<version>]/<path>` 的 owner、repo、selector、file path；`gh/rel/` 的 owner、repo、tag/latest、asset 由同一解析器校验后直接构造 GitHub release URL。
- 输出：可放入 `raw.githubusercontent.com` 的 Git ref 或 commit SHA。
- selector 分类：精确 semver tag（leading `v` 忽略）、`@3`/`@3.6` 范围、`latest`/省略、其他精确 branch/tag/commit。
- 读取公开仓库的 Git smart HTTP refs；解析 tag 与 HEAD commit，不调用 GitHub REST API、不使用 PAT。
- 元数据缓存 5 分钟、最多 128 个仓库；不缓存文件内容；`SIGHUP` 不清空，重启清空。
- `latest`/范围需要元数据；精确非 semver ref 直接透传；无 semver tag 时 `latest` 回退 HEAD。
- 具体语义与错误映射见 [文件入口](file-entry.md)。

### 规则与授权

- host 匹配器支持精确 host 与 `*.` 子域；path glob 支持 `*`、`**`、`?`，全路径锚定。
- 文件入口传入原始/改写后的 host + 解码 path；Registry 入口传入 `ghcr.io` + 上游 `/v2/<repository>/<operation>`。
- `open=true` 直接放行；否则任一启用规则命中放行，无命中返回 403。
- 规则编译失败在配置阶段拒绝；请求阶段不动态编译、不加锁。

### 网络边界（netguard）

- 负责构造并持有上游 `http.Transport` 与 `http.Client`：
  - `Proxy: nil`；TLS 1.2+；证书正常校验；连接池复用；响应头超时 30 秒；TLS 握手超时 10 秒；空闲连接 90 秒；`MaxIdleConns` 100、每 host 16；每次上游请求总时限 30 分钟；响应写空闲 deadline 60 秒。
  - `DialContext` 的 `Control` 校验实际 IP，拒绝 loopback、私网、link-local、ULA、CGNAT、multicast、unspecified 等非公网地址。
- 负责重定向 `CheckRedirect`：最大跳数；逐跳校验 scheme/端口/userinfo/IP；文件入口禁止 `ghcr.io`；删除 `Referer`/Cookie/Authorization；保留 `Range` 等安全头。
- 负责把请求/响应头按白名单清洗；具体头表见两个入口文档。
- 不负责业务规则匹配、token 校验、配额或 Registry 的 token broker 语义。

### 配额器（limiter）

- 每 token 持有：
  - QPS 令牌桶（容量 `max(1, qps)`，按单调时钟补充）。
  - 日请求计数、日字节计数；按 `quota_timezone` 的日键惰性重置。
  - 非阻塞单 token 并发信号量。
- 全局持有非阻塞并发信号量。
- `Admit` 顺序：全局并发 → 单 token 并发 → QPS → 日请求/日字节余额。失败时释放已取得的信号量并返回可映射为 429 的决定。
- 成功返回 `Lease`；`Lease.Release()` 幂等；日字节通过原子 `ReserveBytes`/`ReserveUpTo` 预留，按实际写出量退款。
- 日字节由 handler 在写响应头前调用 `Lease.ReserveBytes(n)` 原子预留已知长度；未知长度使用 `QuotaWriter` 按块预留，额度耗尽立即中断；HEAD 不预检，也不计字节。
- 计数只在内存；`SIGHUP` 保留，重启清零。抢占式边界见 [Registry 入口](registry-entry.md) 与 [文件入口](file-entry.md)。

### GHCR token broker

- 输入：已授权的 repository（不含 URL token）。
- 输出：可用的 GHCR bearer token；错误类别（端点失败、超时、429、上游 401、无效响应）。
- 获取：`GET https://ghcr.io/token?service=ghcr.io&scope=repository:<repository>:pull`，使用固定 host、代理 UA，不携带客户端凭证。
- 缓存：以 repository 为键的内存映射；有界；`SIGHUP` 不清空；重启清空。
- 并发：同一 repository 未命中时单飞；网络请求不在持有全局锁时执行。
- 刷新：上游 401 时删除条目、重新获取一次并重试；仍 401 则返回失败，不把 `WWW-Authenticate` 传回客户端。
- 不缓存 manifest/blob，不暴露 token，不写日志；缓存条目不跨进程共享。
- 具体错误映射与缓存上限见 [Registry 入口](registry-entry.md)。

### 文件入口 handler

- 注册：`GET|HEAD /healthz`、`GET /robots.txt`、`GET|HEAD /<token>/...`。
- 处理顺序：CIDR 客户端 IP → token → 文件 URL 解析/`gh/repo/` 版本解析/`gh/rel/` Release 路径/改写 → 规则/open → 目标安全 → 配额 → 上游 → 响应头/流 → 日志。
- 拒绝：`/v2/...`、错误方法、`ghcr.io` 目标、userinfo、穿越路径、非法 scheme/端口。
- 文件错误为纯文本；安全头与 CSP sandbox 由公共头模块添加。
- 具体见 [文件入口](file-entry.md)。

### Registry 入口 handler

- 注册：`GET|HEAD /healthz`、`GET|HEAD /v2/`、`GET|HEAD /v2/<token>/<repository>/manifests|blobs/...`、`GET /v2/<token>/<repository>/tags/list`、`GET /v2/<token>/<repository>/referrers/...`。
- 处理顺序：CIDR 客户端 IP → token → Registry 路径解析/安全 → 规则/open → 配额 → token broker → 上游 → Registry 头/`Link` 重写/错误 JSON → 日志。
- 拒绝 push/delete/catalog/uploads；`/v2/` 200 但不访问上游；`ghcr.io` 固定；上游 `WWW-Authenticate` 剥离。
- 具体见 [Registry 入口](registry-entry.md)。

### 公共 HTTP 与日志

- 两个 `http.Server`：`ReadHeaderTimeout` 10 秒、`IdleTimeout` 120 秒、`MaxHeaderBytes` 1 MiB；不设置全局 `WriteTimeout`/`ReadTimeout`，响应体使用 60 秒逐次写空闲 deadline，上游请求总时限 30 分钟；GET/HEAD 不读取请求体。宽限期默认 10 秒。
- 公共头模块：
  - 生成 16 位小写十六进制 request id（8 字节随机）；响应头与日志使用同一值。
  - 设置 `Server`、`X-Request-Id`、`X-Accel-Buffering`。
  - 添加 `Content-Security-Policy: sandbox`、`X-Content-Type-Options: nosniff`、`Referrer-Policy: no-referrer`、`X-Robots-Tag`。
  - 剥离 hop-by-hop、`Set-Cookie`、HSTS、`Alt-Svc`、`WWW-Authenticate` 等。
- 日志模块：`log/slog` JSON 到 stderr；请求日志含 `entry`、token 名称、上游 host/path、Registry repository/operation、状态、字节、耗时、客户端 IP、UA、错误类别；不含 token、GHCR token、query 或完整代理 URL。
- 客户端 IP：从右向左遍历 `X-Forwarded-For`，跳过 `trusted_proxies`，取第一个不可信地址；不在信任链内时用 `RemoteAddr`。

## 并发与状态不变量

- `Snapshot` 不可变；替换是一次 atomic 指针写；请求只读一次，热加载不会让同一请求中途换规则/配额/公开 origin。
- 两个 server 共享同一个 Snapshot 提供者、Limiter、GHCR broker、logger 与 HTTP client；监听器与 server 对象各自独立。
- Limiter 的 token 桶、日计数、信号量由单一互斥锁或等价原子结构保护；不在持有锁时做网络 I/O。
- 并发信号量获取顺序固定为"全局 → 单 token"；释放顺序相反；失败路径释放已获取部分。
- `Lease.Release` 必须幂等；defer 释放；panic 恢复路径也必须释放（HTTP 入口有顶层 recover，返回 500 并记录，不把 panic 细节输出给客户端）。
- GHCR broker 的缓存 map 与单飞表由互斥锁保护；单飞等待不持锁阻塞其他仓库；失败时清理单飞条目，避免永久卡死。
- 上游 401 刷新 token 的流程不递归重试；每个请求最多重试一次。
- 响应流与请求 context 绑定；客户端断开、写失败、上游读失败都关闭 body 并释放 Lease。
- 配置热加载失败不改变任何运行时组件；成功替换 Snapshot 后旧请求继续持有旧指针，GC 在结束后回收。
- 配额计数按 token secret 哈希而不是名称；改名保留计数，换 secret 视为新 token。
- 进程无持久写入；重启后的状态只有新配置、空计数与空 GHCR token 缓存。

## 启动与关闭序列

### 启动

1. 解析 CLI；读取并校验配置。
2. 构建 Snapshot 与共享运行时组件。
3. 绑定 `file_listen`；失败则退出 2。
4. 绑定 `registry_listen`；失败则关闭文件 listener 并退出 2。
5. 启动两个 `http.Server` 的 serve goroutine。
6. 进入信号循环。

任一 server 在运行期意外返回错误（例如 listener 被关闭）应记录错误并触发整体关闭，避免单入口半可用。

### 关闭

1. 收到 `SIGTERM`/`SIGINT`。
2. 两个 server 同时进入 shutdown，停止接收新连接。
3. 等待在途请求完成；超过宽限期后强制关闭。
4. 关闭空闲连接，记录退出原因，退出 0（正常信号）或非 0（监听器错误）。

## 失败分类

| 类别 | 产生位置 | 映射 |
|---|---|---|
| 配置/用法错误 | CLI/config | 退出 2，不监听 |
| 监听绑定错误 | main | 退出 2，关闭已绑定端口 |
| 鉴权失败 | auth | 401；Registry 无 `WWW-Authenticate` |
| 目标/规则/SSRF/路径拒绝 | rewrite/rules/netguard | 400/403/502，按入口文档 |
| 配额拒绝 | limiter | 429 + `Retry-After` |
| 上游连接/超时 | netguard/handler | 502/504 |
| GHCR token broker 失败 | broker | 502/504/429，按 Registry 文档 |
| 客户端中止 | handler | 日志 499，不写响应 |
| 内部 panic | handler recover | 500/502，记录堆栈但不输出敏感信息 |

## 包映射

| 抽象 | 设计落点 |
|---|---|
| CLI、两个 listener、信号 | `cmd/devproxy` |
| 配置解析/校验/快照构建 | `internal/config` |
| 鉴权与 token 索引 | `internal/auth` |
| 文件 URL 解析与站点改写 | `internal/rewrite` |
| host/path glob 规则 | `internal/rules` |
| SSRF 安全拨号、target 校验、重定向 | `internal/netguard` |
| 配额、令牌桶、日计数、信号量 | `internal/limiter` |
| GHCR 路径解析、token broker/cache | `internal/ghcr` |
| GitHub 版本解析、Git refs 元数据缓存 | `internal/ghcdn` |
| 文件入口 handler | `internal/fileproxy` |
| Registry 入口 handler | `internal/registryproxy` |
| 公共响应头、错误结构、request id | `internal/httpx` |
| 结构化日志 | `internal/logging` |
| 版本信息 | `internal/version` |

包映射只说明落点，不规定文件数量或函数拆分；实现时应保持组件边界与依赖方向，避免 handler 之间互相 import。
