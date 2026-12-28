# 测试与验收

## 策略

- 单元测试覆盖纯函数、配置、鉴权、URL 改写、规则、SSRF 地址分类、限流、路径解析与头处理。
- 集成测试用 fake `http.RoundTripper` / fake token endpoint 驱动两个 handler，不访问真实外网。
- 进程级测试用临时配置、回环临时端口与信号，验证启动、双监听、`SIGHUP`、优雅退出。
- 手工验收覆盖真实 GitHub raw、GitHub Release 与 GHCR 公开镜像；不依赖真实网络的测试不得进入 `make test`。
- 所有测试数据使用明显的假域名、假 token；不得使用真实 token、真实 GHCR bearer token 或含凭证的 URL。
- 新行为必须有测试；修 bug 先写复现用例，再修。

## 测试入口

| 命令 | 内容 |
|---|---|
| `make test` | `go test ./...`；单元 + 本地集成，不访问外网 |
| `make race` | `go test -race ./...` |
| `make vet` | `go vet ./...` |
| `make check` | 格式检查、`go vet`、`go test`、`devproxy check` 示例/夹具配置 |
| `make build` | `CGO_ENABLED=0 go build -trimpath -ldflags ...` 产出二进制 |

- 不为测试另造与仓库脚本不一致的入口。
- `make check` 不依赖 Docker、GHCR 或公网。
- 覆盖率用 `go test -cover ./...` 观察；关键包以本文矩阵的分支覆盖为准，不设形式化百分比门槛。

## 测试替身与夹具

| 替身 | 用途 |
|---|---|
| `fakeClock` | 控制 QPS 令牌桶、日切、`Retry-After` 计算；不使用真实 sleep |
| `fakeRoundTripper` | 返回上游响应、捕获请求头、模拟 302/401/429/超大 body/读错误 |
| `fakeTokenEndpoint` | 模拟 `ghcr.io/token` 的 token、401、429、5xx、慢响应；由 RoundTripper 按 URL 分发 |
| `testConfig` | 在 `t.TempDir()` 写 TOML；不触碰用户配置 |
| `testServer` | 用 handler 直接 `httptest`；两个入口分别构造；需要真实 listener 时使用 `127.0.0.1:0` |
| `captureSlog` | 捕获 JSON 日志，断言 token/query 不出现 |

- 所有网络替身返回固定内容；测试不得依赖真实 DNS。
- SSRF 的 IP 分类单独测试；拨号层用可控 Dialer/Control 或纯函数断言。
- 重定向测试使用 fake RoundTripper + 真实 `http.Client.CheckRedirect`，验证每跳校验。
- 进程级测试使用 `exec.Command` 或可注入的 listener；临时端口绑定失败重试一次，避免环境抖动。

## 测试矩阵

### 配置

| ID | 场景 | 期望 |
|---|---|---|
| CFG-01 | 合法最小配置（两监听、Registry origin、token、rule） | 加载成功，check 退出 0 |
| CFG-02 | 未知字段 | 拒绝，退出 2 |
| CFG-03 | 缺少任一监听地址 | 拒绝 |
| CFG-04 | 两个监听地址相同 | 拒绝 |
| CFG-05 | Registry origin 带 path/query/fragment/userinfo 或非绝对 | 拒绝 |
| CFG-06 | `http` 但端口缺 80 | 拒绝 |
| CFG-07 | 非法 scheme/端口/时区/CIDR/max_redirects | 拒绝 |
| CFG-08 | token 重复/非法格式/空 name | 拒绝 |
| CFG-09 | token 过期时间非法 | 拒绝 |
| CFG-10 | 规则重复 name、非法 host/path glob | 拒绝 |
| CFG-11 | 负数配额 | 拒绝 |
| CFG-12 | 非回环、open、无 token、无规则、http | 告警但继续 |
| CFG-13 | `SIGHUP` 合法新配置 | 两个入口都使用新快照 |
| CFG-14 | `SIGHUP` 非法配置 | 保留旧快照，记录错误 |
| CFG-15 | `SIGHUP` 修改监听地址/Registry origin | 监听变化告警忽略；origin 生效 |
| CFG-16 | 配置文件对其他用户可读或组可写 | 拒绝启动 |

### 鉴权

| ID | 场景 | 期望 |
|---|---|---|
| AUTH-01 | 有效 token，两个入口 | 放行 |
| AUTH-02 | 不存在 token | 401；不触发上游 |
| AUTH-03 | 禁用 token | 401 |
| AUTH-04 | 过期 token | 401 |
| AUTH-05 | token 在文件首位 / Registry 仓库首段 | 都能识别 |
| AUTH-06 | token 大小写/格式错误 | 401/400，不 panic |
| AUTH-07 | 鉴权失败日志 | 不含 token 字符串 |

### 文件 URL 与改写

| ID | 场景 | 期望 |
|---|---|---|
| RW-01 | 完整 `https://` URL | 解析成功 |
| RW-02 | `https:/host/path` | 补全后成功 |
| RW-03 | `host/path` 无 scheme | 默认 https |
| RW-04 | `http://` 且配置允许 | 成功；端口允许 |
| RW-05 | userinfo/空 host/控制字符/反斜杠/NUL | 400 |
| RW-06 | `.`/`..`/`%2e%2e` 点段 | 400 |
| RW-07 | 超长 URL | 414 |
| RW-08 | GitHub blob/raw | 改写为 raw 域名 |
| RW-09 | GitHub release/archive | 保持原 host，后续 302 |
| RW-10 | GitLab `/-/blob/` | 改写 `/-/raw/` |
| RW-11 | Codeberg/Gitea branch/tag/commit | 改写 raw branch/tag/commit |
| RW-12 | 未知 host/path | 原样透传 |
| RW-13 | 含 query、含 `refs/heads` | query 保留，路径不改错 |
| RW-14 | `ghcr.io` 初始目标 | 403 |
| RW-15 | 文件入口 `/v2/...` | 404 |

### GitHub 仓库与 Release 路由

| ID | 场景 | 期望 |
|---|---|---|
| GH-01 | `gh/repo/<owner>/<repo>@3.6.4/file` | 解析为 raw 精确 tag |
| GH-02 | `@latest` / 省略版本 | 最高 semver tag |
| GH-03 | `@3` / `@3.6` | 最高匹配 tag |
| GH-04 | leading `v` / 预发布 tag | 与 semver 语义一致 |
| GH-05 | 无 semver tag | 默认分支 HEAD commit |
| GH-06 | 分支/commit 精确引用 | 原样 raw ref |
| GH-07 | 无 raw 规则 / 路径规则拒绝 | 403；无 raw host 规则不访问元数据 |
| GH-08 | 仓库/版本不存在 | 404 |
| GH-09 | refs 元数据 4xx/5xx/超时 | 404/502 或 429 + `Retry-After` |
| GH-10 | 元数据缓存 TTL | 5 分钟内不重复请求 |
| GH-11 | Range/HEAD/query | 普通文件链路语义 |
| GH-12 | 文件内容 | 不缓存，每次回源 |
| GH-13 | 非 `gh/repo`、`gh/rel` 的 `/gh/...` 路径 | 400，不做兼容跳转 |
| REL-01 | `gh/rel/<owner>/<repo>@latest/<asset>` | GitHub `releases/latest/download` |
| REL-02 | `@<tag>` | GitHub `releases/download/<tag>/<asset>` |
| REL-03 | 无 `github.com` host/path 规则 | 403，不访问上游 |
| REL-04 | tag/asset 不存在 | GitHub 404 透传 |
| REL-05 | 302 到 Release CDN | 服务端跟随并清洗响应头 |
| REL-06 | Range/HEAD/query | 普通文件链路语义 |

### 规则与授权

| ID | 场景 | 期望 |
|---|---|---|
| RULE-01 | host 精确匹配 | 放行 |
| RULE-02 | `*.example.com` | 匹配子域，不匹配 apex |
| RULE-03 | path `*` / `**` / `?` | 符合 glob 语义 |
| RULE-04 | 文件原始 URL 命中 | 放行 |
| RULE-05 | 文件改写后 URL 命中 | 放行 |
| RULE-06 | Registry `ghcr.io` + `/v2/repo/**` | 放行 |
| RULE-07 | open=true | 绕过规则 |
| RULE-08 | 无规则/open=false | 403 |
| RULE-09 | 禁用规则 | 不参与匹配 |
| RULE-10 | 文件入口 ghcr 规则 | 仍 403（硬边界） |

### SSRF 与重定向

| ID | 场景 | 期望 |
|---|---|---|
| NET-01 | 127.0.0.1、::1、10/8、192.168/16、172.16/12 | 拒绝 |
| NET-02 | link-local、ULA、CGNAT、multicast、unspecified | 拒绝 |
| NET-03 | IPv4-mapped 私网 | 拒绝 |
| NET-04 | 公网 IP/域名 | 允许 |
| NET-05 | DNS 解析到私网 | 拨号时拒绝 |
| NET-06 | 302 目标私网/回环 | 拒绝，502 |
| NET-07 | 文件入口 302 到 ghcr.io | 拒绝，502 |
| NET-08 | 重定向跳数超限 | 502 |
| NET-09 | 重定向请求头 | 无 Referer/Cookie/Authorization；Range 保留 |
| NET-10 | 环境变量 HTTP_PROXY 设置 | 不被使用 |

### 文件入口

| ID | 场景 | 期望 |
|---|---|---|
| FILE-01 | `/healthz` GET/HEAD | 200 `ok` |
| FILE-02 | `/robots.txt` | Disallow all |
| FILE-03 | 无 token / 错误 token | 401 |
| FILE-04 | 规则拒绝 | 403 |
| FILE-05 | 上游 200 大文件 | 流式输出，不整体缓冲 |
| FILE-06 | HEAD | 头正确，无 body |
| FILE-07 | Range 0-99 | 206、Content-Range |
| FILE-08 | 条件请求 304 | 无 body |
| FILE-09 | 上游 302 | 服务端跟随，客户端看到最终响应 |
| FILE-10 | 416 | 透传 |
| FILE-11 | 上游 Set-Cookie/HSTS/Alt-Svc | 被剥离 |
| FILE-12 | 安全头 | CSP sandbox/nosniff/no-referrer |
| FILE-13 | 日字节超限 | 已知长度写头前 429；未知长度流中硬中断 |
| FILE-14 | 客户端中止 | 499 日志，Lease 释放 |
| FILE-15 | 文件域名 `/v2/` | 404 |
| FILE-16 | 文件域名 ghcr.io | 403 |
| FILE-17 | 上游 401/403 | 状态透传，无挑战 |
| FILE-18 | 错误体 | 纯文本，不含 token/query |
| FILE-19 | 方法 POST | 405 + Allow |
| FILE-20 | 重复 `/`、编码 path | 行为符合解析规则 |

### Registry 入口

| ID | 场景 | 期望 |
|---|---|---|
| REG-01 | `/v2/` GET/HEAD | 200、Registry API 版本头、`{}` |
| REG-02 | `/v2/` 无 token | 200，不访问上游 |
| REG-03 | 无效 token 访问 manifest | 401 JSON，无 `WWW-Authenticate` |
| REG-04 | 规则拒绝 | 403 JSON |
| REG-05 | manifest GET | 上游收到代理注入的 Bearer；客户端不看到 token |
| REG-06 | manifest HEAD | 头正确，无 body |
| REG-07 | blob Range | 206/Content-Range |
| REG-08 | tags/list | JSON 透传，`Link` 重写为公开 origin + token 路径 |
| REG-09 | `Link` 指向非 ghcr.io/异常 | 丢弃 |
| REG-10 | referrers | 透传 |
| REG-11 | push/upload/catalog | 405/404 |
| REG-12 | 未知操作/空 repository | 404 |
| REG-13 | 路径点段 | 400 |
| REG-14 | Registry 域名文件路径 | 404 |
| REG-15 | token broker 未命中 | 请求 token 端点 |
| REG-16 | token broker 命中 | 不重复请求 |
| REG-17 | 同仓库并发未命中 | 单飞一次 |
| REG-18 | 上游 401 后刷新 | 重新取 token 并重试一次 |
| REG-19 | 刷新后仍 401 | 401 JSON，无挑战 |
| REG-20 | token 端点 429/5xx/超时 | 429/502/504 |
| REG-21 | 上游 4xx/5xx | 状态与允许头透传 |
| REG-22 | Docker 多架构 index | 子 manifest/layers 均可拉取 |
| REG-23 | 客户端 Authorization | 被忽略，只使用 broker token |
| REG-24 | token 缓存达到上限 | 按 LRU 淘汰，仍可正确获取 |
| REG-25 | SIGHUP 后 token 缓存 | 保留；重启后清空 |
| REG-26 | Registry path/query 超长 | 414 JSON `NAME_INVALID` |
| REG-27 | Registry 上游 302 到非允许 host | 502；不跟随 |

### 配额与并发

| ID | 场景 | 期望 |
|---|---|---|
| LIM-01 | QPS 超限 | 429 + Retry-After 1 |
| LIM-02 | 日请求超限 | 429 + 到次日零点秒数 |
| LIM-03 | 日字节超限 | 已知长度写头前 429；未知长度流中硬中断 |
| LIM-04 | 单 token 并发满 | 非阻塞 429 |
| LIM-05 | 全局并发满 | 非阻塞 429 |
| LIM-06 | 两入口共享同一 token | 计数合并 |
| LIM-07 | 日切 | 计数清零，按 quota_timezone |
| LIM-08 | 配额 0 | 不限制 |
| LIM-09 | HEAD | 计请求，不计字节 |
| LIM-10 | SIGHUP/重启 | 热加载保留，重启清零 |
| LIM-11 | 获取失败/完成 | 信号量释放，无泄漏 |

### 日志与运维

| ID | 场景 | 期望 |
|---|---|---|
| LOG-01 | 成功请求 | 含 entry/token name/status/bytes/耗时 |
| LOG-02 | 文件/Registry | 无 token、无 query、无完整 URL |
| LOG-03 | 鉴权失败 | 无 token 路径段 |
| LOG-04 | 客户端中止 | 499 |
| LOG-05 | Registry | repository/operation 存在，无 GHCR token |
| LOG-06 | trusted_proxies + X-Forwarded-For | 从右向左取客户端 IP；不受伪造左值影响 |
| OPS-01 | `devproxy check` 合法/非法 | 0/2，摘要无 secret |
| OPS-02 | `devproxy token` | 格式正确、不写配置 |
| OPS-03 | 两个端口绑定 | 都成功才服务 |
| OPS-04 | 任一端口占用 | 退出 2，关闭另一个 |
| OPS-05 | SIGTERM | 停止接收，等在途，退出 |
| OPS-06 | SIGHUP | 两个入口同时生效 |
| OPS-07 | `/healthz` 两入口 | 200 |
| OPS-08 | 启动日志 | 两监听、origin、数量、告警；无 secret |

## 手工验收

### 文件入口

```bash
make build
TOKEN=dp-...   # devproxy token 生成
chmod 600 /tmp/devproxy-test.toml
devproxy check -config /tmp/devproxy-test.toml
devproxy run   -config /tmp/devproxy-test.toml

curl -fsS http://127.0.0.1:8080/healthz
curl -i   "http://127.0.0.1:8080/$TOKEN/https://raw.githubusercontent.com/golang/go/master/README.md"
curl -I   "http://127.0.0.1:8080/$TOKEN/https://github.com/golang/go/blob/master/README.md"
curl -i -r 0-99 "http://127.0.0.1:8080/$TOKEN/https://raw.githubusercontent.com/golang/go/master/README.md"
curl -i   "http://127.0.0.1:8080/$TOKEN/gh/repo/jquery/jquery@3.6.4/dist/jquery.min.js"
curl -i   "http://127.0.0.1:8080/$TOKEN/gh/repo/jquery/jquery@latest/dist/jquery.min.js"
curl -i   "http://127.0.0.1:8080/$TOKEN/gh/repo/jquery/jquery/dist/jquery.min.js"
curl -i   "http://127.0.0.1:8080/$TOKEN/gh/rel/cli/cli@latest/<asset>"
curl -i   "http://127.0.0.1:8080/$TOKEN/gh/rel/cli/cli@v2.108.0/gh_2.108.0_linux_amd64.tar.gz"
curl -i   "http://127.0.0.1:8080/$TOKEN/https://ghcr.io/v2/"          # 应 403
curl -i   "http://127.0.0.1:8080/$TOKEN/https://127.0.0.1/"           # 应 403
curl -i   "http://127.0.0.1:8080/bad-token/https://raw.githubusercontent.com/"  # 401
```

### Registry 入口

```bash
curl -i http://127.0.0.1:8081/v2/
curl -i http://127.0.0.1:8081/v2/$TOKEN/astral-sh/uv/manifests/latest
curl -i "http://127.0.0.1:8081/v2/$TOKEN/astral-sh/uv/tags/list?n=10"

# 通过生产 TLS 域名验证；Docker 默认不接受本地 HTTP registry
docker pull ghcr.example.com/$TOKEN/astral-sh/uv:latest
```

- 手工验证 Registry 时，本地 HTTP 端口只能用于 curl 级验证；Docker 默认要求 HTTPS。生产通过两个域名 + 反向代理验证。
- 验证 `Link` 指向公开 Registry origin，不指向 ghcr.io。
- 验证响应头不存在 `WWW-Authenticate`、`Set-Cookie`、HSTS。
- 验证应用日志与反向代理日志不含 token/query。

### 双入口与热加载

```bash
# 两个端口分别服务不同路由
curl -i http://127.0.0.1:8080/v2/           # 404
curl -i http://127.0.0.1:8081/$TOKEN/https://raw.githubusercontent.com/  # 404

# 删除 token 后热加载，旧 URL/镜像引用立即 401
$EDITOR /etc/devproxy/config.toml
systemctl reload devproxy
curl -i "http://127.0.0.1:8080/<deleted-token>/https://raw.githubusercontent.com/"
```

### 反向代理链路

- nginx 文件域名配置 `merge_slashes off`；`curl -v` 确认 `https://` 原样到达。
- 两个域名的访问日志和错误日志关闭或脱敏。
- `client_max_body_size`、`proxy_buffering off`、300s 空闲超时生效。
- `docker pull ghcr.example.com/<token>/<owner>/<image>:tag` 走 TLS 完成 `/v2/`、manifest、blob、tags 分页。
- 大层下载中途断开/恢复，确认 Range 与 Lease 释放。

## 验收完成标准

- 本文矩阵中所有单元/集成用例通过；`make check`、`make race`、`make vet` 通过。
- 手工文件与 Registry 链路至少各完成一次真实上游验证；GHCR 至少完成一个公开镜像的完整 pull。
- 两个域名的反向代理配置验证 `https://` 路径保真、流式传输、日志脱敏。
- 热加载、删除 token、配额超限、SSRF、文件入口 ghcr 拒绝、Registry 401 刷新均有可复现记录。
- 不跳过、不伪造、不弱化测试；未验证项明确记录为未验证，而不是声称通过。
