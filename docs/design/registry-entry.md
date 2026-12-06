# Registry 入口详细设计

## 定位与路由

Registry 入口监听 `registry_listen`，对外映射一个独立域名（示例 `ghcr.example.com`），实现 GHCR 公开镜像的 OCI/Docker Distribution V2 拉取。客户端使用标准 Registry 协议；代理内部获取并注入 GHCR 匿名 bearer token，客户端不需要 `docker login`，也不参与 GHCR 认证挑战。

```text
docker pull ghcr.example.com/<token>/<owner>/<image>:tag
```

Docker/OCI 客户端会把上面的引用解析为：

```text
https://ghcr.example.com/v2/<token>/<owner>/<image>/...
```

| 方法 | 路径 | 行为 |
|---|---|---|
| GET / HEAD | `/healthz` | 200，纯文本 `ok\n`；不检查外部依赖 |
| GET / HEAD | `/v2/` | 200 + Registry API 版本头 + `{}`；不认证、不访问上游 |
| GET / HEAD | `/v2/<token>/<repository>/manifests/<reference>` | manifest/index 拉取 |
| GET / HEAD | `/v2/<token>/<repository>/blobs/<digest>` | blob 拉取，支持 Range |
| GET | `/v2/<token>/<repository>/tags/list` | tags 列表；重写分页 `Link` |
| GET | `/v2/<token>/<repository>/referrers/<digest>` | OCI referrers |
| 其他方法 | 任意 Registry 路径 | 405 + `Allow: GET, HEAD`；不读取 body |
| 任意 | `/_catalog`、`/v2/_catalog`、upload 路径 | 404；不支持 catalog/push |
| 任意 | `/<token>/https://...` 等文件路径 | 404；不跨入口回退 |

## `/v2/` 探测

`GET /v2/` 与 `HEAD /v2/` 由代理直接响应，不访问 `ghcr.io`：

```http
HTTP/1.1 200 OK
Content-Type: application/json
Docker-Distribution-Api-Version: registry/2.0
Content-Length: 2

{}
```

- 不要求 URL token；不返回 `WWW-Authenticate`。
- 不暴露配置、GHCR token 或内部状态。
- Docker、Podman、crane、skopeo 的 V2 探测均以此为成功。

## URL 与仓库解析

### 结构

```text
/v2/<token>/<repository>/<operation>
```

- `<token>`：`/v2/` 后第一个路径段；格式与鉴权见 [配置详细设计](config.md)。
- `<repository>`：token 之后、操作段之前的路径，可包含 `/`，对应 GHCR 的 `<owner>/<image>`。
- `<operation>`：从路径末尾识别的固定操作：
  - `manifests/<reference>`
  - `blobs/<digest>`
  - `tags/list`
  - `referrers/<digest>`

### 解析算法

1. 确认路径以 `/v2/` 开头；否则 404。
2. 去掉 `/v2/`，按第一个 `/` 取 token 与剩余部分。
3. 剩余部分按末尾操作段识别 repository 与 operation；repository 不能为空。
4. 对 repository 与 operation 做解码视图检查：拒绝 `.`/`..` segment、反斜杠、NUL、控制字符。
5. 保留原始转义 path 用于构造上游 URL；query 原样保留。
6. 校验 reference/digest 非空；不自行解析 digest 算法，只做基本格式拒绝。
7. path + query 超过 8192 字节 → 414 `NAME_INVALID`。
8. 未知操作、`blobs/uploads...`、`_catalog` → 404；不支持 push/delete。
9. 方法不是 GET/HEAD → 405。

### 例子

| 客户端路径 | repository | operation |
|---|---|---|
| `/v2/dp-.../astral-sh/uv/manifests/latest` | `astral-sh/uv` | `manifests/latest` |
| `/v2/dp-.../astral-sh/uv/blobs/sha256:...` | `astral-sh/uv` | `blobs/sha256:...` |
| `/v2/dp-.../astral-sh/uv/tags/list?n=10` | `astral-sh/uv` | `tags/list`（query 保留） |
| `/v2/dp-.../astral-sh/uv/referrers/sha256:...` | `astral-sh/uv` | `referrers/sha256:...` |
| `/v2/dp-.../astral-sh/uv/blobs/uploads/` | — | 404（不支持 push） |
| `/v2/_catalog` | — | 404（不暴露 catalog） |

## 鉴权与规则

- URL token 只在 `/v2/` 后第一段；其余路径段归 repository。
- token 无效、禁用、过期 → 401；返回 JSON 错误，不带 `WWW-Authenticate`。
- 规则匹配目标为去掉 token 后的上游路径：

```text
ghcr.io + /v2/<repository>/<operation>
```

- `open=true` 跳过规则；仍固定 `ghcr.io:443`，不能访问其他 host。
- 无匹配 → 403 JSON。
- 文件入口不允许访问 `ghcr.io`；GHCR 仅经本入口。

## GHCR Token Broker

### 获取

```http
GET https://ghcr.io/token?service=ghcr.io&scope=repository:<repository>:pull
User-Agent: devproxy/<version>
```

- 固定 host、固定 service、scope 只含 `pull`；不携带客户端凭证。
- 使用与代理共用的 SSRF 安全 Transport；校验 TLS；不跟随到非 GHCR 目标。
- 响应解析 `token` 字段；缺失/空/非 JSON → 502。
- 请求超时 10 秒；失败分类为 502/504。
- 不记录响应体、token 或 scope 细节。

### 缓存

- 键：`repository`；值：bearer token。
- 仅内存；进程重启清空；`SIGHUP` 不清空。
- 有界：最多 512 个 repository，超出按最近最少使用淘汰；淘汰只影响是否重新获取。
- 同一 repository 未命中时单飞：一个 goroutine 请求 token 端点，其余等待结果；等待不持有全局锁。
- 不缓存 manifest、blob 或任何内容；Docker 客户端自行校验 digest。

### 刷新

- 上游返回 401：使该 repository 缓存失效，重新获取一次 token，并重试一次上游请求。
- 重试后仍 401：返回 401 JSON，剥离 `WWW-Authenticate`，不向客户端发起 GHCR 认证挑战。
- token 端点返回 429：返回 429 JSON，保留 `Retry-After`（若有）。
- token 端点 5xx/网络失败：502/504。
- 客户端 Authorization 被完全忽略；代理只使用 broker 提供的 token。

## 上游请求

- 上游 host 固定 `ghcr.io:443`；scheme 固定 `https`。
- 路径固定为 `/v2/<repository>/<operation>`；query 原样保留。
- 请求头白名单：
  - `Accept`
  - `Accept-Encoding: identity`（由代理设置）
  - `Range`
  - `If-Range`
  - `If-None-Match`
  - `If-Modified-Since`
  - `User-Agent: devproxy/<version>`
  - `Authorization: Bearer <GHCR token>`（仅由 broker 设置）
- 不转发客户端 Cookie、Authorization、Referer、Origin、Forwarded、X-Forwarded-* 或请求体。
- 上游 302 由服务端跟随；每跳校验 scheme/端口/IP；不允许被重定向到客户端指定的 host。
- 重定向目标在规则模式下限同 host、`*.githubusercontent.com` 或 `redirect_hosts`；`open=true` 时允许其他公网 host，仍受 SSRF 限制。
- 上游 4xx/5xx 按允许的头透传；401 先走刷新流程。

## 响应

### 头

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
Docker-Content-Digest
Docker-Distribution-Api-Version
OCI-Subject
Link（重写后）
```

- 剥离：`Set-Cookie`、`Strict-Transport-Security`、`Alt-Svc`、`Clear-Site-Data`、`WWW-Authenticate`、`Proxy-Authenticate`、`Public-Key-Pins` 与 hop-by-hop 头。
- 附加：`Content-Security-Policy: sandbox`、`X-Content-Type-Options: nosniff`、`Referrer-Policy: no-referrer`、`X-Robots-Tag: noindex, nofollow`、`X-Accel-Buffering: no`、`X-Request-Id`、`Server: devproxy`。
- `Docker-Content-Digest`、manifest `Content-Type`、`Content-Length` 必须保留；Docker 依赖它们校验 digest 与选择平台。
- 不缓存内容；透传上游缓存头，不注入本地缓存策略。

### Tags 分页 `Link`

GHCR 的 tags 列表可能返回：

```text
Link: <https://ghcr.io/v2/<repository>/tags/list?n=100&last=...>; rel="next"
```

代理必须改写为：

```text
Link: <https://<registry_public_url>/v2/<token>/<repository>/tags/list?n=100&last=...>; rel="next"
```

- 使用配置的 Registry 公开 origin，不信任请求 Host。
- 保留原 query（`n`、`last` 等）。
- 多个 `Link` 值逐个处理。
- 目标 host 不是 `ghcr.io`、路径不是同一 repository 的 tags 分页、或无法安全解析时，丢弃该 `Link`；不把绝对 `ghcr.io` URL 传给客户端。
- 除 tags 分页外，不把其他上游绝对 URL 改写后透传。

### 错误

Registry 错误使用 Docker Distribution JSON 结构：

```json
{"errors":[{"code":"DENIED","message":"request denied"}]}
```

| 场景 | 状态/码 |
|---|---|
| 缺 token/无效/禁用/过期 | 401 `UNAUTHORIZED` |
| 规则不匹配 | 403 `DENIED` |
| 仓库/操作不存在 | 404 `NAME_UNKNOWN` |
| 路径/query 超长 | 414 `NAME_INVALID` |
| 方法/操作不支持 | 405 `UNSUPPORTED` |
| 配额/并发超限 | 429 `TOOMANYREQUESTS` + `Retry-After` |
| GHCR token 端点失败/超时 | 502/504 `UNKNOWN` |
| GHCR token 端点 429 | 429 `TOOMANYREQUESTS` + 透传 `Retry-After` |
| GHCR 上游 401 刷新后仍 401 | 401 `UNAUTHORIZED`，无 `WWW-Authenticate` |
| 上游 4xx/5xx | 原状态码 + 允许的响应头；不自造错误体 |
| 客户端中止 | 不再写响应；日志 499 |

错误体只包含稳定的 code 与通用 message；不包含 token、GHCR token、上游 URL、query 或内部错误细节。所有错误 `Cache-Control: no-store`。

## 流式、Range 与条件请求

- manifest/blob 使用固定缓冲区流式复制，不整体缓冲。
- `HEAD` 只写头；`304` 不写 body；`416` 透传。
- blob 的 `Range`/`If-Range` 透传；206 的 `Content-Range`/`Content-Length`/`Accept-Ranges` 回传。
- 多架构拉取先取 index、再取子 manifest、再取 layers；每一步独立鉴权、规则、配额。
- 客户端断开取消上游 context，关闭 body 并释放 Lease。
- Docker 的 `HEAD` 请求计入请求数，不计字节。

## 配额

- 与文件入口共享同一 token 的 QPS、日请求、日字节、并发与全局并发。
- 顺序：全局并发 → 单 token 并发 → QPS → 日请求/日字节余额。
- Docker 拉取拆成多个请求，每个请求独立计入；大层下载按实际写出字节计入。
- 收到上游响应头后，GET 且 `Content-Length` 已知时原子预留日字节额度；超过则 429、关闭 upstream body、释放 Lease；未知长度按块预留，额度耗尽立即中断流。
- 未知长度按块原子预留；额度耗尽立即中断流，后续请求被拒绝。

## 兼容性

- Docker、Podman、crane、skopeo 使用标准 Registry V2 拉取路径。
- 不需要 `docker login`；镜像引用中的 token 作为仓库首段。
- 客户端不接收 GHCR token，不访问 `/token`，不依赖 `WWW-Authenticate`。
- 不支持 push/delete/catalog/uploads/cross-repo mount、私有镜像、其他 OCI registry。
- 客户端自行校验 manifest/blob digest；代理不替代校验。

## 日志

- `entry=registry`、token 名称、repository、operation、上游状态、字节、耗时、客户端 IP、UA、错误类别。
- 不记录 URL token、GHCR token、完整代理 URL、query 或上游 `Set-Cookie`。
- 鉴权失败只记录 request id、entry、client IP、status 与错误类别；不记录 `/v2/` 后的 token 段。
- 401 刷新、Link 丢弃、token 端点 429 记录原因类别，不记录 token。

## 示例

```bash
# V2 探测
curl -i https://ghcr.example.com/v2/

# manifest（客户端只携带 URL token）
curl -i \
  -H 'Accept: application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.oci.image.manifest.v1+json' \
  https://ghcr.example.com/v2/dp-.../astral-sh/uv/manifests/latest

# tags（观察 Link 重写）
curl -i 'https://ghcr.example.com/v2/dp-.../astral-sh/uv/tags/list?n=10'

# Docker 拉取
docker pull ghcr.example.com/dp-.../astral-sh/uv:latest
```

## 边界与测试

- `/v2/` 无 token；仓库请求必须有 token。
- 文件入口与 Registry 入口互不回退；文件入口拒绝 `ghcr.io`。
- 需覆盖：路径 token 提取、repository/operation 解析、点段、digest/tag、所有方法、push/catalog 拒绝、token broker 单飞/缓存/401 刷新/429、Link 重写/丢弃、错误 JSON、Range/HEAD/304、配额共享、日志脱敏。
- 测试矩阵见 [测试](../testing.md)。
