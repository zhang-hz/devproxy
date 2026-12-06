# devproxy

devproxy 是一个单用户、配置驱动的 HTTP 文件与 OCI 镜像拉取反代。一个 Go 进程提供两个独立入口，共用同一份 TOML 配置、同一组 token、规则与配额：

- **文件入口**：`https://files.example.com/<token>/https://<upstream-url>`，代理 GitHub raw、Release 资产、GitLab/Codeberg/Gitea 文件，以及规则允许的其他 HTTP(S) 文件。
- **Registry 入口**：`docker pull ghcr.example.com/<token>/<owner>/<image>:tag`，代理 GHCR 公开镜像的 OCI/Docker Distribution V2 拉取。

两个入口由外部反向代理按域名映射到同一进程的两个回环端口。系统无管理 UI、无数据库、无内容缓存；GHCR token 由代理内部获取并仅在内存缓存。

## URL 形式

```text
# 文件
https://files.example.com/<token>/https://raw.githubusercontent.com/golang/go/master/README.md
https://files.example.com/<token>/https://github.com/golang/go/blob/master/README.md

# GHCR
docker pull ghcr.example.com/<token>/astral-sh/uv:latest
```

- token 同时是文件 URL 的首段与 Docker 仓库的首段。
- token 格式：16–64 位小写字母/数字/内部 `-`，例如 `dp-` + 32 位小写十六进制。
- 文件入口拒绝 `ghcr.io`；GHCR 只能经 Registry 入口访问。
- Registry 入口只支持公开镜像 pull，不支持 push、delete、catalog、uploads、私有仓库、PAT 或其他 OCI registry。

## 构建

需要 Go 1.27+。

```bash
make build      # CGO_ENABLED=0，产出 bin/devproxy
make check      # gofmt/vet/test + 示例配置校验
make race
```

## CI 与发布

- PR 和 `main` 分支推送运行 [.github/workflows/ci.yml](.github/workflows/ci.yml)：`make check` 和 `make race`。
- 推送形如 `v1.2.3` 的 tag 运行 [.github/workflows/release.yml](.github/workflows/release.yml)：先校验 tag、执行同一套测试，再构建 `linux/amd64` 与 `linux/arm64` 静态二进制。
- Release 资产包含 `devproxy_<tag>_linux_<arch>.tar.gz` 和 `checksums.txt`；归档内含二进制、README、配置示例与 `deploy/`。
- Release 使用仓库自带 `GITHUB_TOKEN`，不需要额外 secrets。

```bash
git tag v1.2.3
git push origin v1.2.3
```

## 快速开始

```bash
cp config.example.toml config.toml
chmod 600 config.toml
./bin/devproxy token --name main
# 把输出的 [[tokens]] 片段写入 config.toml，替换占位 token

./bin/devproxy check -config config.toml
./bin/devproxy run   -config config.toml
```

默认两个回环监听地址来自配置（示例 `127.0.0.1:8080` 与 `127.0.0.1:8081`）。TLS 由外部 nginx/Caddy 终止，Go 不内置 TLS/ACME。

```bash
curl -fsS http://127.0.0.1:8080/healthz
curl -i "http://127.0.0.1:8080/<token>/https://raw.githubusercontent.com/golang/go/master/README.md"
curl -i http://127.0.0.1:8081/v2/
```

`config.example.toml` 中的 token 是众所周知的占位值，必须替换；配置文件权限应为 `0600` 或 `0640`。

## 运行与热加载

- `SIGHUP` 重新读取配置并原子替换两个入口的运行时快照；非法配置保留旧快照。
- 两个监听地址是冷配置，修改后需重启。
- `SIGTERM`/`SIGINT` 让两个入口停止接收新请求并等待在途请求。
- 配额计数与 GHCR bearer token 缓存只在内存；重启清零/重新获取。
- 两个入口共享 token、规则与配额；Docker 拉取的多个请求逐请求计入 QPS、日请求与日字节。

## 部署

- systemd 单元示例：[deploy/devproxy.service](deploy/devproxy.service)
- nginx 双域名示例：[deploy/nginx.conf.example](deploy/nginx.conf.example)
- Caddy 示例：[deploy/Caddyfile.example](deploy/Caddyfile.example)

生产要点：

- 两个域名分别终结 TLS 并转发到对应回环端口。
- 文件域名的反向代理必须关闭路径归并（nginx `merge_slashes off`），否则 `https://` 会被折叠。
- 两个域名的访问日志和错误日志必须关闭或脱敏：文件 token 与 Docker 仓库路径都包含 bearer token。
- `registry_public_url` 必须与 Registry 外部域名一致，用于 tags 分页 `Link` 重写。
- 不暴露 8080/8081；防火墙只开放 443。
- 只使用 HTTPS registry；Docker 默认不接受明文 HTTP registry。

## 安全边界

- token 是 bearer 凭证，会出现在 URL、Docker 命令、CI 日志和反向代理访问日志中；请轮换并把访问日志和错误日志关闭或脱敏。
- 应用日志只记录 token 名称与规范化后的上游路径，不记录 token、GHCR token、完整代理 URL 或 query。
- 文件入口拒绝 `ghcr.io`；Registry 入口固定 `ghcr.io:443`。SSRF、DNS rebinding、路径穿越、重定向绕过和响应头污染均由服务端校验。
- 代理内容附加 `CSP: sandbox`、`nosniff`、`no-referrer`；上游 `Set-Cookie`、HSTS、`Alt-Svc`、`WWW-Authenticate` 被剥离。
- 不支持私有镜像、PAT、push 或内容缓存；Docker 客户端自行校验 digest。

## 文档

- [软件概念](docs/concept.md)
- [系统全景与运行时](docs/architecture/overview.md)
- [详细设计](docs/design/README.md)
- [测试与验收](docs/testing.md)
- [团队开发方案](docs/team-development.md)
- [开发计划](docs/development-plan.md)
- [开发与协作约束](AGENTS.md)
