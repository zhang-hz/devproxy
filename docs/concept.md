# devproxy 软件概念

## 定位

devproxy 是单用户、配置驱动的 HTTP 文件与 OCI 镜像拉取反代。一个 Go 进程提供两个独立入口，共用同一份 TOML 配置、同一组 token、规则与配额：

- **文件入口**（部署示例 `files.example.com`）：`/<token>/https://<upstream>...`，面向 GitHub raw、Release 资产以及规则允许的其他 HTTP(S) 文件；另有 `gh/repo` 仓库文件版本路由与 `gh/rel` GitHub Release 附件路由。
- **Registry 入口**（部署示例 `ghcr.example.com`）：`/v2/<token>/<owner>/<image>/...`，面向 Docker、Podman、crane、skopeo 等客户端从 GHCR 拉取公开镜像。

两个入口由外部反向代理映射到同一进程的两个回环监听端口；Go 不内置 TLS。Registry 入口保持标准 OCI/Docker Distribution V2 拉取协议：`/v2/` 由服务自身响应，客户端不需要认证挑战；代理按仓库向 GHCR 获取匿名 bearer token 并在内存缓存，再把 token 注入上游请求。GHCR token 不暴露给客户端，镜像层不缓存。

系统解决的不是"下载加速"或"缓存镜像"，而是三个同时成立的约束：

- **凭证先行**：文件请求先通过路径 token 鉴权，Registry 请求先通过仓库首段 token 鉴权；未授权请求不接触上游。
- **目标受控**：文件入口默认只允许规则内的 host/path；Registry 入口固定上游 `ghcr.io`，仓库范围仍由规则或全局 `open` 控制。
- **传输保真**：文件响应流式透传；Registry 的 manifests、indexes、blobs、tags、referrers 按 Registry/HTTP 语义转发，不缓存内容、不重写内容。

因此，系统的核心是"token + 目标 + 规则/配额"的请求准入与流式转发，而不是管理后台、数据库、内容缓存或 CDN。

## 核心保证

| 保证 | 含义 |
|---|---|
| 双入口隔离 | 文件监听端口只注册文件路由、`/healthz` 与 `/robots.txt`；Registry 监听端口只注册 Registry 路由与 `/healthz`。走错入口返回 404，不跨入口回退；文件入口的初始目标与重定向目标都拒绝 `ghcr.io`，避免 GHCR token 端点经文件路径被间接暴露；两个入口共享配置快照、token、规则与配额。 |
| 凭证门 | 文件请求的 token 是首个路径段；Registry 请求的 token 是 `/v2/` 之后的首个仓库路径段。token 必须是可用于 Docker repository component 的小写字母/数字/内部连字符；同一 token 集合服务两个入口。无效、禁用或过期返回 401。 |
| 默认拒绝 | 文件入口 `open=false` 时目标必须匹配规则；Registry 入口 `open=false` 时上游仓库路径必须匹配 `ghcr.io` 规则。无匹配返回 403。`open=true` 跳过规则，但不跳过 SSRF、scheme 与端口检查。 |
| Registry 兼容 | `/v2/` 返回 200 与 `Docker-Distribution-Api-Version: registry/2.0`；manifests、indexes、blobs、tags、referrers 按标准路径转发；支持 GET、HEAD、Range 与多架构。客户端不参与 GHCR 认证挑战。 |
| 目标隔离 | 文件入口只允许配置的 scheme/端口与规则目标；Registry 入口固定 `ghcr.io` 与固定 token 端点。两者都拒绝 loopback、私网、link-local、ULA、CGNAT 等地址；DNS 结果在拨号时校验。 |
| 重定向受控 | 上游 302 由服务端跟随，客户端只看到最终响应；每跳重新做 scheme/端口/SSRF 检查，并按重定向策略限制目标 host；不向上游转发客户端 Referer/Cookie/Authorization。 |
| 传输保真 | 文件响应不落盘、不压缩重编码；Registry 响应保留 Registry 关键头、Digest、Range 与 tags 分页 `Link`；两者都不缓存内容。 |
| 资源边界 | 每 token 限制 QPS、每日请求数、每日出站字节与并发数；全局另有并发上限。两个入口共享同一 token 的配额；超限返回 429 与 `Retry-After`。 |
| 配置权威 | token、规则、配额、`open`、两个监听地址、允许的 scheme/端口、GHCR 公开 origin 与重定向白名单只来自同一份 TOML 配置；运行时只读。`SIGHUP` 原子替换快照，非法配置保留旧快照。 |
| 无状态与无内容缓存 | 没有数据库、没有内容缓存、没有后台任务；配置是唯一持久状态。配额计数、GHCR 认证 token 与 GitHub refs 元数据只在内存，进程重启后清零。 |
| 响应隔离 | 剥离上游 `Set-Cookie`、HSTS、`Alt-Svc`、`WWW-Authenticate` 等会污染代理域或诱发客户端直连 GHCR 的响应头；文件内容附加 `Content-Security-Policy: sandbox`、`nosniff` 与 `no-referrer`。 |
| 可诊断 | 结构化日志包含入口、request id、token 名称、上游/仓库、操作、状态码、字节数、耗时与客户端 IP；日志不记录 token、GHCR token、完整代理 URL 或 query。 |

这些保证有明确边界：

- **双入口共享身份**：同一 token 可以同时访问文件与 Registry；是否可达由各自规则决定。两个入口的配额计数合并，不能假设 Docker 流量与文件流量分开计量。
- **Registry 认证由代理承担**：`/v2/` 不发起 `WWW-Authenticate` 挑战；代理按仓库获取 GHCR 匿名 token、缓存并在上游请求中注入。客户端可见的只有自己的 URL token，GHCR bearer token 不出代理。
- **Registry 只读公开资源**：不代理 push、delete、`_catalog`、blobs upload、cross-repo mount；不持有 GHCR PAT，私有镜像表现为上游 401/403/404。
- **只缓存认证材料与元数据**：每个仓库的 GHCR bearer token 在内存中按需缓存，供后续 Registry 请求复用；GitHub 版本路由的 refs 元数据在内存缓存 5 分钟。镜像层、manifest、blob 与文件内容不缓存。token 过期或上游 401 时刷新一次。
- **Registry 路由固定 GHCR**：不支持 Docker Hub 或其他 OCI registry；目标 host 不来自用户输入。
- **token 进入镜像引用**：`docker pull ghcr.example.com/<token>/<owner>/<image>:tag` 会把 token 写进命令历史、CI 日志与访问日志；这与文件 URL 中的 token 风险相同，依赖配额、轮换与日志脱敏兜底。
- **文件入口不承载 GHCR**：文件入口的初始目标与重定向目标都拒绝 `ghcr.io`；Registry API、匿名 token 端点与 GHCR 认证只经 Registry 入口，避免通过文件路径绕过 Registry 规则或暴露 token 端点。
- **配额是内存计数**：日字节按原子预留和实际写出量计算；未知长度流按块预留，额度耗尽立即中断；重启清零。Docker 拉取会拆成 manifest、blob 等多个请求，逐请求计入 QPS、请求数与字节数。
- **Registry 路径受控**：`/v2/<token>/<repository>/<operation>` 的仓库与操作段在解码后拒绝 `.`/`..`、反斜杠、NUL 与控制字符；防止通过路径穿越把请求引向 `ghcr.io/token` 或其他非 Registry 路径。
- **站点网页到 raw 的自动改写只覆盖内置域名**；其他代码托管站点通过其 raw 直链访问。

## 范围边界

系统范围包括：

- 双入口运行：一个进程、一份 TOML、两个回环监听端口；外部反向代理按域名分别转发。
- URL token 鉴权：多 token、启停、过期时间、每 token 配额；token 同时满足 Registry 仓库组件语法。
- 文件反代：GitHub raw、Release 资产、GitLab.com、Codeberg、Gitea.com 及规则允许的通用 HTTP(S) 文件（不含 `ghcr.io`）；GitHub/GitLab/Codeberg/Gitea 网页链接转 raw；`gh/repo/` 版本路由支持精确 tag/branch/commit、`@3`/`@3.6` 范围、`latest`/省略及默认分支回退；`gh/rel/` 按 GitHub latest release 或精确 tag 转发 Release 附件。
- Registry 拉取：GHCR 公开镜像的 `/v2/` 探测、manifests、indexes、blobs、tags、referrers；Docker/Podman/crane/skopeo 兼容；GET、HEAD、Range、多架构。
- Registry 认证：代理侧匿名 GHCR token 获取、按仓库内存缓存、单飞刷新、上游 401 重试一次。
- 上游准入：文件 host + path glob 规则；Registry `ghcr.io` + 上游仓库 path 规则；全局 `open`。
- 公网防护：SSRF、DNS rebinding、重定向策略、响应头清洗、Registry 认证挑战剥离、`Link` 重写、配额与并发上限。
- 运行支撑：TOML 校验、`SIGHUP` 热加载、结构化日志、两个入口的 healthz、systemd + 外部反向代理部署。

以下内容不在系统范围：

- 管理 UI、登录、会话、CSRF、管理员角色、多用户。
- 数据库、请求历史、日志查询页面、持久化配额。
- 内容缓存：镜像层、blob、manifest、文件内容均不缓存。
- GHCR push、delete、`_catalog`、uploads、cross-repo blob mount、私有仓库、PAT/OAuth。
- Docker Hub 或其他 OCI registry 代理。
- Docker daemon、containerd、Kubernetes 运行时；系统只实现 Registry 客户端协议。
- 客户端认证挑战流程与对外 `/token` 端点；GHCR token 由代理内部管理。
- 文件入口访问 `ghcr.io`（包括匿名 token 端点）。
- CORS、JSON API、第三方管理 SDK。
- 内置 TLS/ACME；TLS 由外部反向代理终止。
- 容器编排（Kubernetes 等）、Prometheus 指标。
- 代理 `git clone` 等 Git 智能 HTTP 操作；系统只读取公开仓库 refs 元数据以解析版本，不转发 Git 协议。
- 内容渲染、Markdown 预览、代码高亮、内容审查、镜像签名验证或恶意文件扫描。
- 配置版本历史、审计日志、告警平台、备份与迁移。

## 核心术语

| 术语 | 定义 |
|---|---|
| 入口 / Entry | 文件入口或 Registry 入口。两者是独立监听端口与独立路由集合，共享同一配置、token、规则和配额。 |
| 访问 token / Token | 文件请求首个路径段或 Registry 仓库首段的 bearer 凭证；配置中保存明文，运行时以哈希查找。token 必须是小写字母/数字/内部连字符，以兼容 Docker repository component。 |
| 文件请求 / File request | 客户端对文件入口发起的 `GET`/`HEAD` 请求；携带 token 与上游 URL。 |
| Registry 请求 / Registry request | Docker/OCI 客户端对 Registry 入口发起的 `/v2/...` 请求；仓库路径首段携带 token。 |
| 上游 URL / Upstream URL | 文件请求中 token 之后剩余路径与 query 组成的目标 HTTP(S) URL；经容错解析与站点改写后成为实际出站目标。 |
| GitHub 仓库请求 / gh/repo | `/<token>/gh/repo/<owner>/<repo>[@<version>]/<path>`；解析为固定 `raw.githubusercontent.com` 仓库路径。版本选择语义与 refs 元数据缓存见文件入口设计。 |
| GitHub Release 请求 / gh/rel | `/<token>/gh/rel/<owner>/<repo>[@<tag 或 latest>]/<asset>`；解析为固定 `github.com/.../releases/...`，不访问 GitHub API，不缓存内容。 |
| Registry 仓库 / Repository | Registry 请求中 `/v2/<token>/` 之后、操作段之前的路径，对应 GHCR 的 `<owner>/<image>`；进入规则匹配与 token scope。 |
| 规则 / Rule | host 匹配（精确或 `*.` 子域）与 path glob 的组合。文件入口匹配原始/改写后的上游 URL；Registry 入口匹配 `ghcr.io` 的上游 `/v2/<repository>/...`。 |
| 站点改写 / Rewrite profile | 把代码托管站点网页 URL 转换为 raw URL 的内置规则；只改变路径/域名的固定结构，不改变 query。 |
| 全放开 / Open mode | 全局布尔开关；为真时两个入口都跳过规则匹配，但仍要求有效 token、允许的 scheme/端口与公网目标。 |
| 配额 / Limit | 每 token 的 QPS、每日请求数、每日出站字节、并发数，以及全局并发数；两个入口合并计数。 |
| 运行时快照 / Runtime snapshot | 每次配置加载生成的不可变视图，包含两个监听地址、鉴权、规则、配额、`open`、GHCR 公开 origin 与目标/重定向策略；请求在生命周期内只使用一个快照。 |
| GHCR bearer token | 代理向 `ghcr.io/token` 获取的仓库级匿名拉取 token；仅用于代理到 GHCR 的 `Authorization: Bearer`，不返回给客户端、不写日志。 |
| Token broker | 负责按仓库获取、缓存、刷新 GHCR bearer token 的组件；单飞请求，缓存仅在内存。 |
| 配置 / Config | 同一份 TOML 文件，是 token、规则、配额、`open`、两个监听地址、允许的 scheme/端口、GHCR 公开 origin 与重定向白名单的唯一来源。 |

## 使用模型

1. **准备配置**：生成符合 Registry 仓库语法的 token，写入同一份 TOML；配置两个监听地址、文件/Registry 规则、配额、`open`、允许的 scheme/端口、GHCR 公开 origin 与重定向白名单。配置文件按明文凭证管理，权限仅限服务账号。
2. **启动与反向代理**：进程同时绑定两个回环端口；外部反向代理把文件域名转发到文件端口、把 Registry 域名转发到 Registry 端口，并终止 TLS。两个域名的访问日志和错误日志都必须关闭或脱敏。
3. **文件访问**：访问者使用 `https://files.example.com/<token>/https://raw.githubusercontent.com/...` 或 `https://files.example.com/<token>/gh/repo/<owner>/<repo>@<version>/<path>`；服务完成 token 鉴权、版本解析（gh/repo 路由）、URL 解析/改写、规则授权、配额准入、上游请求与流式回传。
4. **镜像拉取**：`docker pull ghcr.example.com/<token>/<owner>/<image>:tag`。Docker 先请求 `/v2/`，再请求 `/v2/<token>/<owner>/<image>/...`；服务剥离 token、按 `ghcr.io` 上游路径授权、获取/注入 GHCR token，并流式返回 manifest 与 blob。
5. **轮换与维护**：编辑同一份配置并发送 `SIGHUP`；两个入口同时切换到新快照，在途请求继续使用旧快照。删除 token 后两个入口的新请求立即 401；GHCR token 缓存与配额计数在内存中，进程重启后清空。

## 信任与运行边界

- 系统运行在公网；两个外部域名分别构成文件与 Registry 的访问边界，前置反向代理终止 TLS。Go 进程只监听回环地址，不内置 TLS。
- 系统没有管理面、管理员会话或后台 API；token 与规则的"管理"完全由本地配置文件和 `SIGHUP` 完成。
- token 明文存在于配置文件；配置文件权限必须是服务账号可读、其他用户不可读。日志、文档与错误响应不得出现 token、GHCR bearer token 或含 token 的完整 URL。
- 文件域名的 URL 与 Docker 镜像引用都会进入反向代理访问日志、命令历史与 CI 日志；部署必须关闭或脱敏访问日志和错误日志，用户必须把 token 当作 bearer 凭证轮换。
- GHCR bearer token 只存在于代理内存与出站请求头；代理不向客户端发起认证挑战，不透传 `WWW-Authenticate`。token 缓存按键为仓库，不按 URL token 隔离，因为其权限仅是公开拉取。
- 两个上游入口都是不可信输入；系统校验 scheme、端口、host、IP、路径与 Registry 操作段。GHCR 上游固定为 `ghcr.io`，token 端点固定，不随客户端输入变化。
- 系统不向上游发送客户端 Cookie、Authorization、Referer 或转发头；响应方向剥离 `Set-Cookie`、HSTS、`WWW-Authenticate` 等头，并添加隔离性安全头。Registry 的 `Link` 只重写到配置的公开 origin。
- 系统不代理私有镜像或私有仓库，不保存镜像或文件内容；Docker/OCI 客户端自行校验 digest 与签名。GitHub 版本元数据只来自公开 refs，仓库存在性与版本解析仍受 raw host/path 规则约束。

## 成功判据

- 文件入口的 GitHub raw、GitHub `blob` 改写、GitHub Release 302 跟随、GitLab `/-/blob/` 改写、Codeberg/Gitea 的 `src/branch`、`src/tag`、`src/commit` 改写均得到预期上游响应；GET/HEAD/Range/304 正常。
- `gh/repo/` 路由的精确版本、`@3`/`@3.6`、`latest`/省略、默认分支回退与 raw 规则拒绝均符合文件入口设计；`gh/rel/` 的 latest/tag、asset 不存在与规则拒绝符合文件入口设计。
- `docker pull ghcr.example.com/<token>/<owner>/<image>:tag` 能完成 `/v2/` 探测、manifest/index 获取、多架构子 manifest 获取、blob 层下载与 digest 校验；至少一个非 Docker 客户端可用。
- Registry 的 `/v2/` 返回 200 且无认证挑战；manifests、blobs、tags、referrers 的 GET/HEAD/Range 正常；tags 分页 `Link` 指向 Registry 公开 origin 并保留 token 与仓库路径。
- 无效/禁用/过期 token 在两个入口均返回 401；规则不匹配返回 403；`open=true` 只绕过规则，不绕 SSRF；私网/回环/非允许端口目标被拒绝；文件入口访问 `ghcr.io` 返回 403。
- GHCR token 按仓库缓存、并发单飞、上游 401 刷新一次；token 不出现在客户端响应、日志或错误中；`WWW-Authenticate` 不透传。
- QPS、日请求、日字节、单 token 并发与全局并发超限返回 429；两个入口共享计数；计数在 `SIGHUP` 后保留、重启后清零。
- `SIGHUP` 同时更新两个入口；非法配置保留旧快照；两个监听地址不可在热加载中变更；删除 token 后旧 URL/镜像引用立即失效。
- 文件域名与 Registry 域名分别命中各自端口；走错入口返回 404；两个入口的 healthz 可用；日志按入口区分且不含 token 与 query。
