# CLI、运行与部署详细设计

## CLI

### 命令

```text
devproxy run   -config /etc/devproxy/config.toml
devproxy check -config /etc/devproxy/config.toml
devproxy token [-name NAME]
devproxy version
```

| 命令 | 行为 | 退出码 |
|---|---|---|
| `run` | 校验配置、绑定两个监听端口、启动两个 server、进入信号循环 | 0 正常退出；2 用法/配置/启动错误；1 运行期不可恢复错误 |
| `check` | 只解析与校验配置，不监听、不访问网络；输出摘要 | 0 合法；2 非法 |
| `token` | 生成 `dp-` + 32 位小写十六进制 token，并输出可粘贴的 `[[tokens]]` 片段 | 0 |
| `version` | 输出版本、Go 版本、平台 | 0 |
| 无参数/未知命令 | 输出用法 | 2 |

- `run` 与 `check` 必须提供 `-config`；不提供时退出 2。
- `token` 的 `-name` 可省略，默认 `REPLACE_ME`；只写 stdout，不改配置文件。
- 不使用环境变量覆盖配置；配置的唯一来源是 TOML。
- `check` 摘要包含：两个监听地址、Registry 公开 origin、`open`、token 数量、规则数量、是否存在告警；不输出 token/secret。

### `token` 输出示例

```toml
[[tokens]]
name = "laptop"
secret = "dp-00000000000000000000000000000000"  # 生成器输出示例；实际值必须不同
enabled = true
```

示例 secret 仅演示格式；`devproxy token` 的实际输出每次不同，不得复制示例值。

用户把片段写入配置，然后 `systemctl reload devproxy` 或发送 `SIGHUP`。服务端不自动写配置。

## 进程与端口

- 一个 Go 进程，两个 `http.Server`：
  - 文件入口：`file_listen`，示例 `127.0.0.1:8080`。
  - Registry 入口：`registry_listen`，示例 `127.0.0.1:8081`。
- 两个监听地址必须在启动时都绑定成功；任一失败退出 2，不进入半可用状态。
- 两个入口共享配置快照、token 集合、规则、配额器、GHCR token broker、日志与上游 HTTP client。
- 两个入口路由互不回退；文件端口收到 `/v2/...` 返回 404，Registry 端口收到文件路径返回 404。
- 公网 TLS 由 nginx/Caddy 终止；Go 不内置 TLS/ACME。
- 不运行 Docker daemon/containerd；系统只实现 Registry 客户端协议。

## 信号与生命周期

| 信号 | 行为 |
|---|---|
| `SIGHUP` | 重新读取配置；合法则原子替换两个入口共享的快照；非法则保留旧快照并记录错误 |
| `SIGTERM` / `SIGINT` | 停止两个 server 接收新请求，等待在途请求完成或宽限期超时，退出 |
| 其他 | 交给运行时默认处理 |

- `SIGHUP` 不改变两个监听地址；冷配置变化记录告警并忽略，需重启。
- `SIGHUP` 不清空配额计数与 GHCR token 缓存。
- 进程启动时先加载配置，再绑定两个端口；任一失败不启动服务。
- 运行期任一 server 意外退出应触发整体关闭，避免单入口半可用。
- 宽限期默认 10 秒；大文件下载可能被截断，部署时应设置足够的 systemd stop timeout 与反向代理超时。

## 日志

- `log/slog` JSON 到 stderr，由 journald 收集。
- 请求日志字段：`time`、`level`、`msg=request`、`entry`、`request_id`、`token`（名称）、`method`、`upstream_host`、`upstream_path`、`status`、`bytes`、`duration_ms`、`client_ip`、`user_agent`、`error`；Registry 额外 `repository`、`operation`。
- 不记录 URL token、GHCR token、完整代理 URL、query、上游 `Set-Cookie`、请求头集合。
- 鉴权失败日志不记录 token 路径段。
- 启动日志：版本、两个监听地址、Registry 公开 origin、token/规则数量、`open`、配置告警。
- 应用不实现日志轮转；journald 保留策略由系统配置。生产按 7 天保留，可通过 journald 保留策略或 `journalctl --vacuum-time=7d` 执行；同时对两个域名的反向代理访问日志和错误日志关闭或脱敏。

## systemd

```ini
[Unit]
Description=devproxy
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=devproxy
Group=devproxy
ExecStart=/usr/local/bin/devproxy run -config /etc/devproxy/config.toml
ExecReload=/bin/kill -HUP $MAINPID
Restart=on-failure
RestartSec=3
LimitNOFILE=65536
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectControlGroups=true
RestrictAddressFamilies=AF_INET AF_INET6
LockPersonality=true
MemoryDenyWriteExecute=true
CapabilityBoundingSet=

[Install]
WantedBy=multi-user.target
```

- 配置目录 `/etc/devproxy`，文件 `config.toml` 属主 `root:devproxy`、权限 `0640`；二进制只读。
- 服务账号无 home、无登录 shell；不需要写目录。
- 若使用 1024 以下端口（不建议），才需要额外 capability；默认使用回环高位端口。
- `TimeoutStopSec` 应大于正常下载的最长预期；否则 systemd 会强制杀死大文件传输。

## 反向代理

### 域名与端口

| 外部域名（示例） | 后端 | 用途 |
|---|---|---|
| `files.example.com` | `127.0.0.1:8080` | 文件入口 |
| `ghcr.example.com` | `127.0.0.1:8081` | Registry 入口 |

- 两个域名分别申请证书；均只暴露 443。
- `registry_public_url` 必须与 Registry 外部域名一致，用于 tags 分页 `Link` 重写。
- 文件入口反向代理必须关闭路径归并（nginx `merge_slashes off`），否则 `https://` 会被折叠；应用接受 `https:/` 容错，但上游 path 内的重复斜杠仍可能损失。

### nginx 示例

```nginx
limit_req_zone $binary_remote_addr zone=devproxy_req:10m rate=100r/s;
limit_conn_zone $binary_remote_addr zone=devproxy_conn:10m;

# 文件入口
server {
    listen 443 ssl;
    http2 on;
    server_name files.example.com;

    ssl_certificate     /etc/letsencrypt/live/files.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/files.example.com/privkey.pem;

    merge_slashes off;
    client_max_body_size 0;
    access_log off;
    error_log /dev/null crit;
    limit_req zone=devproxy_req burst=200 nodelay;
    limit_conn devproxy_conn 128;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_request_buffering off;
        proxy_buffering off;
        proxy_connect_timeout 10s;
        proxy_read_timeout 300s;
        proxy_send_timeout 300s;
    }
}

# Registry 入口
server {
    listen 443 ssl;
    http2 on;
    server_name ghcr.example.com;

    ssl_certificate     /etc/letsencrypt/live/ghcr.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/ghcr.example.com/privkey.pem;

    client_max_body_size 0;
    access_log off;
    error_log /dev/null crit;
    limit_req zone=devproxy_req burst=200 nodelay;
    limit_conn devproxy_conn 128;

    location / {
        proxy_pass http://127.0.0.1:8081;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_request_buffering off;
        proxy_buffering off;
        proxy_connect_timeout 10s;
        proxy_read_timeout 300s;
        proxy_send_timeout 300s;
    }
}
```

- `access_log off` 与 `error_log /dev/null crit` 是最简单的防 token 泄漏方式；应用自身日志已提供脱敏访问记录。若必须保留 nginx 访问日志或错误日志，必须使用脱敏格式删除文件 URL 首段与 `/v2/` 后的 token 段。
- 不配置缓存；维持 `proxy_buffering off` 与应用的 `X-Accel-Buffering: no`。
- 不为两个域名配置 `proxy_cache`；系统本身无内容缓存。
- 大层下载使用 300s 空闲超时；应用侧另有固定 100 req/s/IP 粗粒度限速、30 分钟总时长与 60s 写空闲上限。
- 只允许 GET/HEAD；不需要开启请求体上传。

### Caddy 示例

```caddyfile
{
    log {
        output discard
    }
}

files.example.com {
    header Strict-Transport-Security "max-age=31536000"
    reverse_proxy 127.0.0.1:8080 {
        flush_interval -1
    }
    log {
        output discard
    }
}

ghcr.example.com {
    header Strict-Transport-Security "max-age=31536000"
    reverse_proxy 127.0.0.1:8081 {
        flush_interval -1
    }
    log {
        output discard
    }
}
```

- 使用 Caddy 前必须验证它不会折叠文件入口的 `//`；若会折叠，使用 nginx 或调整配置。应用接受 `https:/`，但完整保真优先。
- 全局 `log { output discard }` 与站点访问日志 discard 同时关闭运行时/错误日志；如果需要日志，必须脱敏。
- `flush_interval -1` 保持流式传输。

## 健康检查与运维

```bash
curl -fsS https://files.example.com/healthz
curl -fsS https://ghcr.example.com/healthz

# Registry 协议探测
curl -fsS -D - https://ghcr.example.com/v2/
```

- `healthz` 不检查上游、不检查 GHCR token 端点；只表示进程存活与监听正常。
- 配置校验：

```bash
devproxy check -config /etc/devproxy/config.toml
```

- 重新加载：

```bash
systemctl reload devproxy
```

- 观察日志：

```bash
journalctl -u devproxy -f
```

- 生产检查：
  - 两个端口只绑定回环；防火墙不暴露 8080/8081。
  - 两个域名证书有效；文件域名 `merge_slashes off`。
  - 两个域名访问日志和错误日志关闭或脱敏。
  - 配置权限 `0640` 或更严格。
  - `registry_public_url` 与实际 Registry 域名一致。
  - 两个入口的 `/healthz` 与 `/v2/` 可达。
  - 文件 `https://` URL、Docker `docker pull` 均通过真实链路验证。
  - 配额默认值与镜像大小/文件流量匹配。
