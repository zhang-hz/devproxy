# devproxy

devproxy 是一个单用户、配置驱动的 HTTP 文件与 OCI 镜像拉取反代。一个 Go 进程提供两个独立入口，共用同一份 TOML 配置、同一组 token、规则与配额：

- **文件入口**：`https://files.example.com/<token>/https://<upstream-url>`，代理 GitHub raw、Release 资产、GitLab/Codeberg/Gitea 文件，以及规则允许的其他 HTTP(S) 文件。另提供 `gh/repo`（仓库文件版本解析）与 `gh/rel`（GitHub Release 附件）两类路由。
- **Registry 入口**：`docker pull ghcr.example.com/<token>/<owner>/<image>:tag`，代理 GHCR 公开镜像的 OCI/Docker Distribution V2 拉取。

两个入口由外部反向代理按域名映射到同一进程的两个回环端口。系统无管理 UI、无数据库、无内容缓存；GHCR token 由代理内部获取并仅在内存缓存。

## URL 形式

```text
# 文件
https://files.example.com/<token>/https://raw.githubusercontent.com/golang/go/master/README.md
https://files.example.com/<token>/https://github.com/golang/go/blob/master/README.md

# GitHub 仓库文件（规则需允许 raw.githubusercontent.com）
https://files.example.com/<token>/gh/repo/jquery/jquery@3.6.4/dist/jquery.min.js
https://files.example.com/<token>/gh/repo/jquery/jquery@latest/dist/jquery.min.js
https://files.example.com/<token>/gh/repo/jquery/jquery/dist/jquery.min.js

# GitHub Release 附件（规则需允许对应 github.com/.../releases/... 路径）
https://files.example.com/<token>/gh/rel/cli/cli@latest/<asset>
https://files.example.com/<token>/gh/rel/cli/cli@v2.108.0/gh_2.108.0_linux_amd64.tar.gz

# GHCR
docker pull ghcr.example.com/<token>/astral-sh/uv:latest
```

- token 同时是文件 URL 的首段与 Docker 仓库的首段。
- token 格式：16–64 位小写字母/数字/内部 `-`，例如 `dp-` + 32 位小写十六进制。
- 文件入口拒绝 `ghcr.io`；GHCR 只能经 Registry 入口访问。
- Registry 入口只支持公开镜像 pull，不支持 push、delete、catalog、uploads、私有仓库、PAT 或其他 OCI registry。

### GitHub 仓库文件与 Release 路由

选择 `gh` 作为来源命名空间，用第二段区分能力：`repo` 表示仓库 Git 树文件，`rel` 表示 GitHub Release 附件。该来源前缀与 jsDelivr 习惯一致，也便于后续扩展其他来源。

```text
https://files.example.com/<token>/gh/repo/<owner>/<repo>@<version>/<path>
https://files.example.com/<token>/gh/repo/<owner>/<repo>@latest/<path>
https://files.example.com/<token>/gh/repo/<owner>/<repo>/<path>      # 省略版本 = latest

https://files.example.com/<token>/gh/rel/<owner>/<repo>@<tag>/<asset>
https://files.example.com/<token>/gh/rel/<owner>/<repo>@latest/<asset>
https://files.example.com/<token>/gh/rel/<owner>/<repo>/<asset>      # 省略版本 = latest release
```

目标 URL 与规则：

- `gh/repo/...` 解析为 `raw.githubusercontent.com/<owner>/<repo>/<ref>/<path>`；需要 `raw.githubusercontent.com` 的 raw host/path 规则。示例配置已加入 `raw.githubusercontent.com/jquery/jquery/**`。
- `gh/rel/...` 解析为 `github.com/<owner>/<repo>/releases/download/<tag>/<asset>`，`@latest`/省略解析为 `github.com/<owner>/<repo>/releases/latest/download/<asset>`；需要 `github.com` 对应 `/releases/...` 的规则。示例配置已加入 `github.com/cli/cli/releases/**`。
- 两条路由仍受文件规则约束；`open=false` 且无对应 host 规则时返回 403。

版本选择：

- `gh/repo`：`@3.6.4` 精确 tag；也支持 `v3.6.4`、分支或 commit；leading `v` 在 semver tag 比较中忽略；`@3`/`@3.6` 为最高匹配 semver tag 范围（含预发布）；`@latest` 或省略为最高 semver tag，无可比较 semver tag 时回退默认分支 HEAD commit。分支名不能含 `/`；含 `/` 的分支请使用 commit SHA。
- `gh/rel`：`@latest` 或省略使用 GitHub `releases/latest`；`@<tag>` 使用该 release tag；不做 semver 范围解析，也不解析 branch/commit。
- `gh/repo` 的版本解析使用 GitHub 公开 Git refs 元数据，不依赖 GitHub REST API 或 PAT；元数据在内存缓存 5 分钟，文件内容不缓存。`gh/rel` 不需要版本元数据。
- 不提供“缺文件回退旧版本”、minify、目录列表、combine、SRI 或永久 CDN 缓存。
- 失败状态：非法路径 400；`gh/repo` 仓库/版本不存在 404；GitHub 元数据上游失败 502；元数据限流 429；`gh/rel` 的 tag/asset 不存在由 GitHub 返回 404；规则拒绝 403。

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
curl -i "http://127.0.0.1:8080/<token>/gh/repo/jquery/jquery@3.6.4/dist/jquery.min.js"
curl -i "http://127.0.0.1:8080/<token>/gh/repo/jquery/jquery@latest/dist/jquery.min.js"
curl -i "http://127.0.0.1:8080/<token>/gh/rel/cli/cli@latest/<asset>"
curl -i http://127.0.0.1:8081/v2/
```

`config.example.toml` 中的 token 是众所周知的占位值，必须替换；配置文件权限应为 `0600` 或 `0640`。

## 运行与热加载

- `SIGHUP` 重新读取配置并原子替换两个入口的运行时快照；非法配置保留旧快照。
- 两个监听地址是冷配置，修改后需重启。
- `SIGTERM`/`SIGINT` 让两个入口停止接收新请求并等待在途请求。
- 配额计数、GHCR bearer token 缓存与 GitHub refs 元数据缓存只在内存；重启清零/重新获取。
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
- 不支持私有仓库、私有镜像、PAT、push 或内容缓存；Docker 客户端自行校验 digest。GitHub 版本元数据使用短时内存缓存，文件内容始终回源。

## 文档

- [软件概念](docs/concept.md)
- [系统全景与运行时](docs/architecture/overview.md)
- [详细设计](docs/design/README.md)
- [测试与验收](docs/testing.md)
- [团队开发方案](docs/team-development.md)
- [开发计划](docs/development-plan.md)
- [开发与协作约束](AGENTS.md)
