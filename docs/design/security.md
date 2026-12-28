# 安全详细设计

## 资产与信任边界

| 资产 | 位置 | 保护目标 |
|---|---|---|
| URL token | 配置文件、客户端 URL/镜像引用、反向代理访问日志 | 不能被未授权者使用；不能进入应用日志、错误体或文档示例 |
| GHCR bearer token | 代理内存、代理到 GHCR 的请求头 | 不暴露给客户端；不写日志；不持久化 |
| 配置文件 | 主机文件系统 | 明文 token 仅服务账号可读 |
| 上游内容 | 流经代理 | 不缓存、不落盘；不污染代理域 |
| 配额/计数 | 内存 | 不被绕过；不被单 token 耗尽全局 |
| 管理面 | 无 | 不新增远程管理接口 |

信任边界：

```text
公网客户端 ──TLS──► 反向代理 ──loopback──► devproxy ──HTTPS──► 上游
            不可信                可信部署边界          不可信
```

- 客户端、文件 URL、Docker 镜像引用、上游响应、重定向目标、GHCR token 响应都不可信。
- 反向代理负责 TLS 与公网入口；Go 进程只监听回环。
- 配置文件是本地可信输入，但仍按凭证文件保护；配置内容错误应拒绝启动/热加载。

## 威胁与控制

| 威胁 | 控制 |
|---|---|
| 未授权访问 | URL token 鉴权；哈希索引；启停/过期；两个入口都先鉴权后上游 |
| token 猜测/枚举 | 16–64 字符、小写字母/数字/连字符；生成器 128 位以上随机；无效请求不触发上游 |
| token 泄漏到日志 | 应用日志只写 token 名称；不记录路径首段、query、完整 URL；反向代理日志必须关闭或脱敏 |
| token 泄漏到 Referer | 响应 `Referrer-Policy: no-referrer`；重定向删除 `Referer` |
| token 泄漏到页面脚本 | 文件内容 `Content-Security-Policy: sandbox`，禁用脚本并 opaque origin |
| 开放代理 | 默认 `open=false`；规则 host+path；文件入口拒绝 `ghcr.io`；Registry 固定 `ghcr.io`；配额 |
| SSRF | scheme/端口白名单；拨号 IP 校验；拒绝私网/回环/link-local/ULA/CGNAT；每跳重定向校验 |
| DNS rebinding | `DialContext.Control` 对实际拨号 IP 校验，而不是只预检 host |
| 重定向绕过 | 最大跳数；逐跳 scheme/端口/IP/host；删除凭证头；文件入口拒绝 `ghcr.io` 目标 |
| 路径穿越 | 解码后拒绝 `.`/`..`、反斜杠、NUL、控制字符；Registry 只重建 `/v2/...` 路径 |
| GHCR token 端点被间接暴露 | 文件入口拒绝 `ghcr.io` 初始/重定向；Registry 不暴露 `/token`；客户端不参与挑战 |
| GHCR token 泄漏 | 只在 broker 内存与出站头；不写日志/响应；不缓存内容 |
| 认证挑战把客户端引向 ghcr.io | 剥离 `WWW-Authenticate`；`/v2/` 直接 200；token 由代理注入 |
| 响应头污染 | 响应头白名单；剥离 `Set-Cookie`、HSTS、`Alt-Svc`、`WWW-Authenticate`、hop-by-hop |
| 错误信息泄漏 | 文件错误纯文本、Registry 错误 JSON；不包含 token、query、上游内部细节 |
| 资源耗尽 | QPS、日请求、日字节、单 token/全局并发；固定 100 req/s/IP 粗粒度限速；token 缓存有界；无内容缓存；请求体不读取 |
| 配置泄漏 | 0600/0640；启动告警；不进版本库/镜像/日志 |
| 反代日志泄漏 | 两个域名都关闭或脱敏；README/部署文档强制说明 |
| 上游内容攻击代理域 | 代理域无管理面；CSP sandbox；不执行内容；不缓存 |
| 回源放大 | 每请求一次上游；无内容缓存；配额与并发；token 缓存只减少认证开销；GitHub refs 元数据缓存有 TTL 与条目上限 |

## Token 安全

- token 是唯一客户端凭证；两个入口使用同一集合，共享配额。
- 格式：`^[a-z0-9][a-z0-9-]{14,62}[a-z0-9]$`；生成器 `dp-` + 32 位小写十六进制。
- 配置文件中明文保存；运行时以 SHA-256 哈希为键查找，避免线性比较和日志泄露。
- 启停/过期在每次请求检查；删除 token 后 `SIGHUP` 立即生效；在途请求不中止。
- 无效/禁用/过期统一 401，不泄露 token 是否存在。
- token 会出现在浏览器历史、Docker 命令、CI 日志、反向代理访问日志；依靠高熵、配额、轮换、日志脱敏与 CSP 限制暴露后果。系统不把"URL 只有我知道"当安全边界。
- 不提供 token 查询/管理 API；`devproxy token` 只生成本地输出，不写配置。

## SSRF 与网络边界

- 文件入口只允许 `allowed_schemes`/`allowed_ports`；默认 HTTPS/443。
- Registry 入口固定 `https://ghcr.io:443`，不接受客户端指定 host/scheme/port。
- 初始 target 与每次重定向都检查 userinfo、控制字符、路径点段、端口。
- `DialContext.Control` 使用实际 IP 校验，拒绝：
  - loopback、RFC1918、link-local、ULA、CGNAT、multicast、unspecified；
  - IPv4-mapped IPv6、文档/benchmark 地址等非公网地址；
  - 无法解析或全部地址被拒时失败。
- 不读取环境变量 HTTP 代理；TLS 1.2+；证书正常校验；不提供跳过校验选项。
- 重定向删除 `Referer`、Cookie、Authorization；保留 Range 等安全头；最大跳数配置。
- 文件入口的 `ghcr.io` 初始/重定向拒绝是硬编码安全边界，规则与 `open` 都不能绕过。
- Registry repository/operation 在解码后拒绝路径穿越；上游路径由代理重新构造为 `/v2/...`，不直接拼接客户端控制的前缀。

## GHCR 凭证

- token broker 固定请求 `https://ghcr.io/token?service=ghcr.io&scope=repository:<repository>:pull`。
- 不携带客户端 Authorization/Cookie；使用代理 UA；使用 SSRF 安全 Transport。
- 响应只解析 `token`；缺失/空/非 JSON 视为失败；不记录响应体。
- 缓存只在内存、按 repository、有界、单飞；`SIGHUP` 不清空，重启清空。
- 上游 401 时刷新一次；仍 401 返回 401 且无 `WWW-Authenticate`；不向客户端暴露 token。
- 不缓存 manifest/blob；客户端自行校验 digest。
- 私有仓库/PAT 不支持；GHCR token 端点失败按 502/504/429 映射。

## 响应与头隔离

### 请求方向

- 文件入口只发送 `Accept`、`Accept-Encoding: identity`、`User-Agent`、`Range`、`If-*`。
- Registry 入口额外由代理设置 `Authorization: Bearer`；客户端 Authorization 被忽略。
- 不发送客户端 Cookie、Referer、Origin、Forwarded、X-Forwarded-*、请求体或任意自定义头。
- 不向上游泄露客户端 IP。

### 响应方向

- 文件入口白名单：`Content-Type/Length/Range/Accept-Ranges/ETag/Last-Modified/Cache-Control/Expires/Content-Disposition/Content-Encoding/Vary/Retry-After`。
- Registry 入口额外：`Docker-Content-Digest/Docker-Distribution-Api-Version/OCI-Subject/Link`。
- 剥离：`Set-Cookie`、HSTS、`Alt-Svc`、`Clear-Site-Data`、`WWW-Authenticate`、`Proxy-Authenticate`、`Public-Key-Pins`、hop-by-hop。
- 附加：CSP sandbox、nosniff、no-referrer、noindex、X-Accel-Buffering、X-Request-Id、Server。
- Registry `Link` 只重写到配置的公开 origin 与 `/v2/<token>/...`；无法安全解析则丢弃。
- 文件错误纯文本；Registry 错误 JSON；都不包含敏感信息；错误 `Cache-Control: no-store`。

## 配置与部署安全

- 配置文件 `0600`/`0640`，属主为服务账号；拒绝其他用户可读或组可写的配置文件，组只读允许。
- 两个监听地址默认回环；非回环告警。外部 nginx/Caddy 终止 TLS。
- 两个域名分别映射两个端口；文件域名反向代理保留重复斜杠（`merge_slashes off`）。
- 两个域名的访问日志和错误日志必须关闭或脱敏；应用日志只写 token 名称。
- systemd 以非 root、只读文件系统、`NoNewPrivileges`、`ProtectSystem=strict`、`PrivateTmp` 等加固。
- 防火墙只暴露 443；不暴露两个回环端口。
- 不运行 Docker daemon/containerd；不内置 TLS/ACME。

## 资源与可用性

- 每 token QPS、日请求、日字节、并发；全局并发；非阻塞 429。
- 无内容缓存，避免磁盘写满与内容投毒；GHCR token 缓存有界（512 repo）；GitHub refs 元数据缓存有 TTL（5 分钟）和条目上限（128）。
- GitHub 版本路由的元数据请求固定到 `github.com:443`，仓库/版本解析后仍执行 raw host/path 规则；不读取或保存 GitHub 文件内容，不支持私有仓库或 PAT。
- `gh/rel/` 只构造固定 `github.com/<owner>/<repo>/releases/...` 目标并跟随 GitHub 的 302 到资产 CDN；不查询 GitHub API、不解析本地版本元数据、不缓存附件内容；仍需 `github.com` release path 规则。
- 不读取请求体；方法限制为 GET/HEAD；路径/URL 长度受限。
- 单飞避免 GHCR token 端点被并发放大；token 缓存减少认证开销。
- 客户端断开取消上游请求并释放信号量；响应流式传输，不整体缓冲。
- 日志失败不回滚请求；不因日志阻塞大流量（slog 同步写 stderr 的部署约束由 journald 承担）。

## 残余风险

- URL token 是 bearer 凭证：拿到完整 URL/镜像引用的人可以使用，直到 token 被删除/过期。系统不提供 IP 绑定、设备绑定或 per-entry token scope。
- `open=true` 时任何有效 token 都能访问任意允许的公网文件目标（仍受 SSRF/端口/scheme/配额限制）；文件入口仍拒绝 `ghcr.io`。
- 配额计数与 GHCR token 缓存只在内存；重启会清零/重新获取；不提供跨重启配额。
- 系统不验证上游内容、digest 或签名；客户端负责校验。Registry 代理只透传。
- 系统不限制无效 token 的请求速率；公网入口应使用反向代理的限速/防火墙兜底。
- 日志通过 journald 保留；访问日志脱敏依赖部署配置，应用无法控制反向代理日志。

## 安全验收

- 无效/禁用/过期 token 两个入口都 401；不触发上游。
- 规则不匹配 403；`open` 只绕过规则，不绕过 SSRF/端口/scheme/`ghcr.io` 文件入口限制。
- 私网/回环/link-local/CGNAT 目标被拒；DNS rebinding 在拨号时被拒。
- 文件入口初始/重定向 `ghcr.io` 被拒；Registry 入口只能到 `ghcr.io`。
- GHCR token 不出现在客户端响应、应用日志、错误体；`WWW-Authenticate` 不透传。
- `Set-Cookie`/HSTS/`Alt-Svc` 被剥离；CSP/nosniff/no-referrer 存在。
- 两个域名的反向代理访问日志和错误日志关闭或脱敏；应用日志不含 token/query。
- 配额/并发/缓存边界符合设计；重启后计数与 token 缓存清空。
