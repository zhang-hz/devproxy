# 团队开发方案

> 本文是**执行文档**，不属于概念/架构/详细设计等知识型文档；包含角色、节奏、估算与计划。稳态设计见 [软件概念](concept.md)、[系统全景与运行时](architecture/overview.md) 与 [详细设计索引](design/README.md)。

## 1. 目标与输入

在既有设计冻结的前提下，交付一个可部署到公网单 VPS 的 devproxy 版本：双入口（文件 + GHCR Registry）、单 TOML 配置、URL token、共享配额、GHCR token broker、systemd + 外部反向代理。

输入基线：

- [软件概念](concept.md)
- [系统全景与运行时](architecture/overview.md)
- [详细设计索引](design/README.md)
- [测试与验收](testing.md)
- [AGENTS.md](../AGENTS.md) 的代码、测试、安全与文档约束

## 2. 基准团队与伸缩

基准编制（用于 [开发计划](development-plan.md) 的 4 周排期）：

| 角色 | 投入 | 说明 |
|---|---|---|
| E1 核心/文件 | 1.0 FTE | 技术负责人；配置、token/鉴权、文件入口、规则/改写、集成 |
| E2 Registry/平台 | 1.0 FTE | netguard、限流、GHCR broker、Registry 入口、CLI/日志/部署 |
| QA/Sec | 0.5 FTE | 测试矩阵、集成/验收、安全审查、发布检查 |
| PO | 按需 | 用户本人；需求裁决、验收、域名/凭证/部署决策 |

总容量约 50 人日（40 工程 + 10 QA/Sec）；实现与验证约 38 人日，B1 缓冲 4 人日，总排期约 42 人日；剩余容量用于评审、演示、协调与不可见开销。

伸缩：

| 编制 | 预估周期 | 调整 |
|---|---|---|
| 1 名 Go 工程师 + 0.5 QA | 6–7 周 | 串行实现；安全审查与验收外置或后移 |
| 2 名 Go 工程师 + 0.5 QA | 4 周（基准） | 按 E1/E2 分工并行 |
| 3 名 Go 工程师 + 0.5 QA | 3 周 | E1/E2 不变；E3 承担测试/部署/验收与跨包集成 |
| 4 名以上 | 不建议压缩 | 代码面小，协调成本高于并行收益；可转为独立安全评审/红队 |

## 3. 角色与职责

### E1 — 核心/文件

- 拥有配置模型、校验、运行时快照、token 索引、鉴权、文件 URL 解析、站点改写、规则匹配、文件入口 handler。
- 负责共享接口的稳定性：Snapshot、Token、Rule、FileTarget、错误分类。
- 负责 `cmd/devproxy` 的整体装配与两个 listener 的启动/关闭顺序（与 E2 共同评审）。
- 负责跨包集成时的默认决策与阻塞升级。
- 代码审查 E2 的接口变更；不独自修改 Registry 语义。

### E2 — Registry/平台

- 拥有 netguard（SSRF、拨号、重定向）、limiter、GHCR 路径解析、token broker/缓存、Registry handler、公共响应头、日志模块。
- 负责 CLI 的 `check`/`token`/`version` 细节、systemd/nginx/Caddy 示例、配置示例与部署检查。
- 负责 GHCR 协议兼容性验证与安全边界；不独自修改 token/配置契约。
- 代码审查 E1 的文件入口与配置变更。

### QA/Sec — 测试与安全

- 维护测试矩阵与验收清单；搭建 fake upstream/fake token endpoint 测试夹具。
- 在 M1/M2/M3 各做一次测试覆盖审计；在 M3 做安全审查（SSRF、token 泄漏、日志、头隔离、路径穿越）。
- 执行手工验收：文件、Release、Docker pull、双域名、配额、热加载。
- 不拥有业务代码；发现阻塞问题时推动责任人修复并复验。

### PO — 产品负责人（用户）

- 裁决 URL/token/config/Registry 语义变更；批准范围变化。
- 提供域名、TLS、VPS、测试镜像与最终配置；完成最终验收。
- 对超出设计范围的请求说“不”或发起变更评审。

## 4. RACI

R=负责执行，A=最终负责，C=需咨询，I=知会。

| 工作流 | E1 | E2 | QA/Sec | PO |
|---|---|---|---|---|
| 设计冻结/范围 | R | C | C | A |
| 配置/快照/鉴权 | R/A | C | C | I |
| 文件入口/改写/规则 | R/A | C | C | I |
| Registry/网络/限流 | C | R/A | C | I |
| 公共头/日志/CLI | C | R/A | C | I |
| 测试与验收 | C | C | R | A |
| 安全审查 | C | C | R/A | I |
| 部署与发布 | C | R | C | A |

## 5. 工作流与代码所有权

| 工作流 | 主要包/产物 | 负责人 |
|---|---|---|
| 配置与运行时 | `internal/config`、`internal/auth`（快照在 config 内） | E1 |
| 文件入口 | `internal/rewrite`、`internal/rules`、`internal/fileproxy` | E1 |
| Registry/网络 | `internal/netguard`、`internal/ghcr`、`internal/registryproxy` | E2 |
| 配额/日志/公共头 | `internal/limiter`、`internal/httpx`、`internal/logging` | E2 |
| 进程装配/CLI | `cmd/devproxy`、`internal/version` | E1 主写，E2 评审 |
| 部署/配置示例 | `config.example.toml`、`deploy/`、README | E2 主写，E1 评审 |
| 集成测试/验收 | `internal/testutil`、跨包集成测试、`docs/testing.md` | QA/Sec 主写，E1/E2 评审 |

- 包边界是并行边界：E1 不直接改 `internal/registryproxy`，E2 不直接改 `internal/fileproxy`。
- 共享接口在 M1 冻结：`Snapshot`、`Token`、`Rule`、`FileTarget`、`RegistryRequest`、`Lease`、`HTTPError`。改动需双方评审 + 设计文档同步。
- 需要同时改共享接口时，先提交最小接口 PR，再并行实现；不把接口变更藏在业务 PR 中。
- 代码审查按包所有权执行；安全敏感改动（SSRF、token、头、路径）至少两人看过。

## 6. 协作节奏

- **每日 15 分钟**：昨天完成、今天计划、阻塞；没有阻塞则异步文字同步，不延长例会。
- **每周 30 分钟演示**：演示可运行行为，不演示 PPT；M1/M2/M3 各一次。
- **设计评审**：仅在需要改共享接口/契约时召开，30 分钟内结束；结论写回设计文档。
- **PR 评审 SLA**：1 个工作日内首评；阻塞问题当天升级 PO。
- **决策记录**：契约变化直接更新 `docs/` 对应文档，不另建口头决策。
- **沟通优先异步**：issue/PR 描述完整；不把关键决策留在聊天里。

## 7. 分支、评审与提交

- Trunk-based：`main` 始终可构建、可通过 `make check`；功能分支短生命周期。
- 分支命名：`feat/<area>-<slug>`、`fix/<area>-<slug>`、`test/<area>-<slug>`、`docs/<slug>`。
- 一个 PR 只做一件事；优先 ≤400 行有效 diff；机械格式化单独 PR。
- 提交信息：祈使句摘要 + 为什么；不写日期/轮次；不包含 token、含 token URL、真实配置。
- 合并：squash merge；删除分支；不直接 push `main`；不 force-push 已评审分支。
- 评审：至少 1 名代码所有者；安全敏感 2 人；作者不自我批准；评审意见用文件/行号定位。
- PR 必须包含：行为变化、测试证据、失败路径、文档影响、配置影响、安全影响。
- 大范围重构、依赖升级、格式化不在功能 PR 中混入。

## 8. 环境与凭证

| 环境 | 用途 | 数据/凭证 |
|---|---|---|
| 本地 dev | 单元、fake upstream、临时端口 | 临时配置；假 token；不得使用真实 token |
| Staging | 公网双域名、真实 GitHub/GHCR 手工验收 | staging 专用 token；验收后轮换 |
| Production | 单 VPS、systemd、最终域名 | 真实 token；仅本地配置；权限 0600/0640 |

- 配置示例与测试夹具只用明显的假值；真实 token 不进仓库、issue、聊天、截图。
- 两个域名都关闭或脱敏反向代理访问日志和错误日志；应用日志只写 token 名称。
- Staging 与 Production 使用不同 token；域名/证书由 PO 提供。
- 不运行 Docker daemon/containerd；Registry 验收只运行 Docker/Podman/crane/skopeo 客户端。

## 9. 质量门禁与完成定义

### PR 门禁

- `make check`：gofmt、`go vet`、`go test`、`devproxy check` 夹具配置。
- `make build`：静态二进制可构建。
- 新增行为有测试；修 bug 有复现用例。
- 文档/契约同步；无真实密钥；无无关改动。
- 评审通过；安全敏感改动有第二人确认。

### 阶段门禁

- M1：基础组件可运行，`make check` 通过。
- M2：两个入口在 fake upstream 下功能完整，测试矩阵核心项通过。
- M3：安全/部署/手工 staging 验收通过，P0/P1 缺陷清零。
- M4：全量测试、race、手工验收、文档同步、发布检查通过。

### Definition of Done

- 需求范围完成；正常路径、失败路径、边界路径明确并有测试。
- `make check`/`make race`/`make build` 通过；手工验收有记录。
- 日志/错误不泄漏 token；配置权限与文档同步。
- 代码可审查、无死代码、无静默降级；已知限制记录在文档而不是口头。
- 不把“以后再说”的阻塞问题留到发布。

## 10. 风险与应对

| 风险 | 触发信号 | 应对 |
|---|---|---|
| GHCR 认证/`Link` 行为与设计不符 | M2 前 fake/真实探测失败 | E2 在计划早期做最小协议 spike；必要时更新设计并请 PO 批准 |
| Docker 客户端不接受无认证挑战的 `/v2/` | 手工 pull 失败 | M2 前用真实客户端验证；备选是 challenge 流程，但需重新评审安全边界 |
| 反向代理折叠 `/v2` 或 `https://` | staging 路径 404/401 | 文件域名 nginx `merge_slashes off`；Caddy 必须实测；必要时只推荐 nginx |
| 大层下载触发日字节/超时 | pull 中断、429 | 调整默认配额/超时；staging 用真实镜像量级验证 |
| token/GHCR token 进入日志 | 日志审计发现 | 统一字段白名单；QA 在 M3 做 grep/抓包审计 |
| 测试不稳定 | 间歇性失败 | fake clock、无真实 sleep、固定替身；失败先复现 |
| 评审瓶颈（仅 E1/E2） | PR 等待超过 1 天 | QA 参与安全/测试评审；缩小 PR；提前预约 |
| 范围蔓延（UI/DB/私有/PAT/其他 registry） | 需求讨论出现新目标 | 记录为 out of scope；需 PO 变更评审与新计划 |
| 人员不可用 | 关键路径停滞 | 基准计划预留缓冲与剩余容量；1 人配置按 6–7 周；跨包文档先行 |

## 11. 变更控制与交付

- URL 形式、token 格式、配置字段、Registry 语义、错误码/状态码变化：必须更新概念/架构/详细设计/测试文档，经 PO 批准并重估计划。
- 不在代码里暗改契约；不做未要求的 UI/DB/缓存/PAT/其他 registry。
- 每个阶段结束产出：可运行二进制、测试证据、文档 diff、风险清单。
- M4 交付：源码、静态二进制构建目标、配置示例、systemd/nginx 示例、README、完整测试记录。
- 发布回滚：保留上一版二进制与上一版配置；回滚即换回文件并重启；无数据库迁移。

## 12. 成功标准

- M4 门禁全部通过；`make check`、`make race`、`make build` 通过。
- 文件 raw/Release、GitHub/GitLab/Codeberg 改写、Docker GHCR pull、双域名、双端口、单配置全部手工验收通过。
- 安全验收：token/GHCR token 不泄漏；SSRF/路径穿越/重定向/文件入口 ghcr 拒绝通过。
- 文档与实现一致；无 P0/P1 未解决缺陷；已知限制有记录。
- PO 完成最终验收，staging token 轮换，生产配置权限与访问日志检查完成。
