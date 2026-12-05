# 配置详细设计

## 定位

唯一一份 TOML 配置文件驱动一个进程的两个入口：文件入口与 Registry 入口。配置只在进程启动与 `SIGHUP` 时读取，服务端不回写配置。token、规则、配额、`open`、两个监听地址、允许的 scheme/端口、Registry 公开 origin、重定向白名单、信任代理与配额时区全部来自该文件。

配置文件是明文凭证文件：生产权限为 `0600` 或 `0640`（属主为服务账号），不得进入版本库、镜像层或公开日志。启动时若发现 group/other 可读，记录安全告警但不阻止启动。

## 生命周期

1. `devproxy run -config PATH` 读取文件，应用默认值，拒绝未知字段，按本文规则校验。
2. 校验失败：进程退出码 2，两个监听端口都不绑定。
3. 校验通过：构建不可变运行时快照；两个入口的 handler 在请求开始时只取一次快照指针。
4. `SIGHUP`：重新读取与校验。成功则原子替换两个入口共享的快照；失败则保留旧快照、记录错误并继续服务。
5. 两个监听地址是冷配置：热加载发现变化时记录告警并忽略，需重启。其余字段可热加载。
6. `devproxy check -config PATH` 执行同一解析与校验，不监听端口、不访问网络；合法退出 0，非法退出 2，只输出摘要与错误，不输出 token 明文。

## 顶层字段

| 键 | 类型 | 必填 | 默认 | 约束 | 热加载 |
|---|---|---|---|---|---|
| `file_listen` | string | 是 | 无 | `host:port` 合法 TCP 地址；与 `registry_listen` 不同 | 否 |
| `registry_listen` | string | 是 | 无 | `host:port` 合法 TCP 地址；与 `file_listen` 不同 | 否 |
| `registry_public_url` | string | 是 | 无 | 绝对 `http(s)://host` origin，不带 path/query/fragment/userinfo；生产要求 `https` | 是 |
| `open` | bool | 否 | `false` | 为 true 时两个入口都跳过规则；仍受 SSRF/scheme/端口/token 配额约束 | 是 |
| `allowed_schemes` | []string | 否 | `["https"]` | 只能是 `http`/`https`；Registry 入口始终使用 `https` | 是 |
| `allowed_ports` | []int | 否 | `[443]` | 1–65535；文件入口使用；Registry 入口始终 443 | 是 |
| `max_redirects` | int | 否 | `10` | 0–20；0 表示不跟随重定向 | 是 |
| `redirect_hosts` | []string | 否 | `[]` | host 或 `*.` 子域；不带 scheme/path/port；仅文件入口和 Registry 重定向策略使用 | 是 |
| `trusted_proxies` | []string | 否 | `["127.0.0.1/32","::1/128"]` | CIDR 或单个 IP；用于右侧优先解析 `X-Forwarded-For` | 是 |
| `quota_timezone` | string | 否 | `"Asia/Shanghai"` | IANA 时区名；二进制内嵌 `time/tzdata` | 是 |

- 非回环监听地址记录告警：生产应只监听回环，由 nginx/Caddy 终止 TLS。
- `registry_public_url` 只用于 Registry tags 分页 `Link` 重写，不参与鉴权、路由或 Host 信任。末尾 `/` 被规范化去掉。
- `open=true` 记录安全告警；文件入口仍拒绝 `ghcr.io`。
- `allowed_schemes`/`allowed_ports` 只约束文件入口；Registry 入口固定 `https://ghcr.io:443`，配置不能改变。

## 配额默认值

```toml
[limits]
default_qps = 10
default_daily_requests = 5000
default_daily_bytes = 5368709120   # 5 GiB
default_max_concurrency = 16
global_max_concurrency = 64
```

| 键 | 类型 | 默认 | 含义 |
|---|---|---|---|
| `default_qps` | int | 10 | 每 token 每秒请求数；0 不限 |
| `default_daily_requests` | int64 | 5000 | 每 token 每日请求数；0 不限 |
| `default_daily_bytes` | int64 | 5368709120 | 每 token 每日出站字节；0 不限 |
| `default_max_concurrency` | int | 16 | 每 token 并发请求数；0 不限；默认值需容纳 Docker 并行拉取 |
| `global_max_concurrency` | int | 64 | 两个入口合计并发；0 不限 |

- 每 token 可覆盖上述四项；省略继承默认值，显式 `0` 表示不限。
- 两个入口共享同一个 token 的计数与额度；Docker 拉取的 manifest/blob 请求逐请求计入。
- 日切按 `quota_timezone` 的本地日期；计数只在内存，`SIGHUP` 保留，重启清零。

## Token

```toml
[[tokens]]
name = "main"
secret = "dp-00000000000000000000000000000000"  # 仅示例；必须替换
enabled = true
expires_at = ""
# qps = 10
# daily_requests = 5000
# daily_bytes = 5368709120
# max_concurrency = 16
```

| 键 | 类型 | 必填 | 默认 | 约束 |
|---|---|---|---|---|
| `name` | string | 是 | 无 | 配置内唯一；`[A-Za-z0-9._-]{1,64}`；用于日志与计数器命名 |
| `secret` | string | 是 | 无 | 配置内唯一；见下方 token 格式 |
| `enabled` | bool | 否 | `true` | false 时两个入口均 401 |
| `expires_at` | string | 否 | 空 | RFC3339；空表示不失效；按绝对时间比较 |
| `qps` | int | 否 | 继承 | ≥0；0 不限 |
| `daily_requests` | int64 | 否 | 继承 | ≥0；0 不限 |
| `daily_bytes` | int64 | 否 | 继承 | ≥0；0 不限 |
| `max_concurrency` | int | 否 | 继承 | ≥0；0 不限 |

### Token 格式

```
^[a-z0-9][a-z0-9-]{14,62}[a-z0-9]$
```

- 长度 16–64；只能小写字母、数字与内部 `-`；不能以 `-` 开头或结尾。
- 该格式同时满足 Docker repository component 语法，因此同一 token 可用于：
  - 文件 URL：`https://files.example.com/<token>/https://...`
  - Docker 引用：`docker pull ghcr.example.com/<token>/<owner>/<image>:tag`
- 生成器 `devproxy token` 默认输出 `dp-` + 32 位小写十六进制，共 35 字符。
- token 明文只存在配置文件；运行时按 SHA-256 哈希索引，日志只写 `name`。
- `healthz`、`robots.txt`、`v2` 等保留值不会满足 16 字符下限；配置校验仍拒绝与两个入口保留路径冲突的值。

## 规则

```toml
[[rules]]
name = "github golang/go"
host = "github.com"
path = "/golang/go/**"
enabled = true
```

| 键 | 类型 | 必填 | 默认 | 约束 |
|---|---|---|---|---|
| `name` | string | 是 | 无 | 配置内唯一；用于日志与诊断 |
| `host` | string | 是 | 无 | 小写 host 精确匹配，或 `*.example.com` 子域匹配；不能带 scheme/port/path |
| `path` | string | 否 | `/**` | 全路径锚定 glob；必须以 `/` 开头 |
| `enabled` | bool | 否 | `true` | false 时跳过 |

### Glob 语义

- `*`：匹配任意非 `/` 字符序列，可为空。
- `**`：匹配任意字符序列，包含 `/`，可为空。
- `?`：匹配单个非 `/` 字符。
- 全路径锚定；区分大小写；host 不区分大小写。
- 规则集合无顺序依赖；任一启用规则命中即放行。
- `open=true` 跳过全部规则；`open=false` 且无命中返回 403。

### 两个入口的匹配目标

- 文件入口：同时匹配**原始 URL**与站点改写后的 URL，任一命中即放行。例如 `github.com/acme/repo/**` 覆盖 `blob` 输入；`raw.githubusercontent.com/acme/repo/**` 覆盖直接 raw。
- Registry 入口：匹配去掉 URL token 后的上游路径，即 `ghcr.io` + `/v2/<repository>/<operation>`。示例：

```toml
[[rules]]
name = "ghcr astral-sh/uv"
host = "ghcr.io"
path = "/v2/astral-sh/uv/**"
enabled = true
```

- 文件入口在规则之前就拒绝 `ghcr.io` 初始目标与重定向目标；规则不能放开该限制。
- Registry 入口固定 `ghcr.io`；规则不能把目标改到其他 host。

## 校验规则

### 错误（拒绝启动/热加载）

- 未知 TOML 字段；TOML 语法错误。
- `file_listen`/`registry_listen` 缺失、非法或相同。
- `registry_public_url` 缺失、非绝对 URL、带 path/query/fragment/userinfo，或 scheme 不是 http/https。
- `allowed_schemes` 含未知值；`allowed_ports` 含 0、负数或 >65535。
- 包含 `http` 但 `allowed_ports` 未包含 80。
- `max_redirects` <0 或 >20。
- `redirect_hosts` 含 scheme/path/port 或非法通配 host。
- `trusted_proxies` 含非法 CIDR/IP。
- `quota_timezone` 无法加载。
- `[limits]` 与 token 配额为负。
- token `name`/`secret` 为空、重复，或 `secret` 不匹配格式；`expires_at` 非法。
- rule `name`/`host` 为空或重复；`path` 不以 `/` 开头；glob 非法；host 带 scheme/port/path。
- token 与两个入口保留路径冲突。

### 告警（继续启动）

- 配置文件对 group/other 可读。
- 监听地址不是回环。
- `registry_public_url` 使用 `http`。
- `open=true`。
- 无 token。
- 无规则且 `open=false`。
- 文件入口允许 `http`。

## 示例

```toml
file_listen = "127.0.0.1:8080"
registry_listen = "127.0.0.1:8081"
registry_public_url = "https://ghcr.example.com"

open = false
allowed_schemes = ["https"]
allowed_ports = [443]
max_redirects = 10
redirect_hosts = []
trusted_proxies = ["127.0.0.1/32", "::1/128"]
quota_timezone = "Asia/Shanghai"

[limits]
default_qps = 10
default_daily_requests = 5000
default_daily_bytes = 5368709120
default_max_concurrency = 16
global_max_concurrency = 64

[[tokens]]
name = "main"
secret = "dp-00000000000000000000000000000000"
enabled = true
expires_at = ""

[[rules]]
name = "github golang/go"
host = "github.com"
path = "/golang/go/**"
enabled = true

[[rules]]
name = "github raw golang/go"
host = "raw.githubusercontent.com"
path = "/golang/go/**"
enabled = true

[[rules]]
name = "ghcr astral-sh/uv"
host = "ghcr.io"
path = "/v2/astral-sh/uv/**"
enabled = true
```

示例中的 `dp-00000000000000000000000000000000` 只用于展示格式，必须用 `devproxy token` 生成的真实值替换，不得直接用于公网部署。配置示例不得包含真实 token。

## 与运行状态的关系

- 配置快照不可变；请求生命周期内只读一次。
- 热加载成功后，两个入口同时看到新快照；在途请求继续使用旧快照。
- 配额计数按 token secret 哈希保留；GHCR bearer token 缓存按仓库保留；两者都不因 `SIGHUP` 清空。
- 进程重启后配额计数与 GHCR token 缓存清空；配置文件是唯一持久状态。
- Registry 公开 origin 热加载只影响后续 `Link` 重写，不追溯已发出的响应。
- 修改 `file_listen`/`registry_listen` 必须重启；热加载只记录告警。
