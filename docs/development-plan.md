# 开发计划

> 本文是**执行文档**，不属于概念/架构/详细设计等知识型文档；使用相对工作日（D1–D20）与里程碑，不绑定具体日历日期。角色、协作与质量门禁见 [团队开发方案](team-development.md)，设计与测试契约见 [详细设计索引](design/README.md) 与 [测试与验收](testing.md)。

## 1. 计划基准

| 项 | 基准 |
|---|---|
| 团队 | 2 名 Go 工程师（E1/E2）+ 0.5 FTE QA/Sec + PO 按需 |
| 周期 | 4 周，20 个工作日 |
| 容量 | 约 50 人日（40 工程 + 10 QA）；实现/验证约 38 人日 + 4 人日缓冲，总排期约 42 人日 |
| 交付 | Go 单二进制、两个回环监听端口、一份 TOML、systemd + 两个域名的反向代理 |
| 范围 | 文件入口 + GHCR 公开镜像 Registry 入口；无 UI/DB/内容缓存/PAT/私有仓库/其他 registry |
| 设计状态 | 概念、架构、详细设计与测试文档已冻结；本计划只安排实现与验证 |
| 环境 | 本地 fake upstream；staging 双域名；production 单 VPS |

进度以“可运行行为 + 测试证据”衡量，不以代码行数或文档页数衡量。每个里程碑必须通过对应门禁，未通过不进入下一阶段。

## 2. 里程碑

| 里程碑 | 工作日 | 目标 | 出口条件 |
|---|---|---|---|
| M0 设计冻结 | D1 | 确认范围、接口、配置与测试矩阵；建立仓库骨架与任务板 | 设计文档评审通过；共享接口清单签字；无开放架构问题 |
| M1 基础可运行 | D5 | 配置/快照/鉴权/netguard/limiter/CLI 骨架可运行 | `devproxy check` 可校验夹具；两 listener 可绑定；单元测试通过；`make check` 通过 |
| M2 双入口功能完整 | D10 | 文件与 Registry 在 fake upstream 下功能完整 | 文件 raw/改写/Range/HEAD/302；`/v2/`、manifest/blob/tags、token broker、Link 重写；核心测试矩阵通过 |
| M3 安全与 staging | D15 | 安全加固、部署、staging 手工验收 | SSRF/路径/重定向/头隔离/日志脱敏通过；systemd/nginx 生效；staging 文件与 GHCR 手工验收通过 |
| M4 发布候选 | D19 | 全量验证、文档同步、发布 | 全测试矩阵、`make race`、`make build`、手工验收、发布检查通过；无 P0/P1 缺陷 |

## 3. 工作分解与估算

估算单位为“人日”，已包含该任务的单元测试与自测，不包含跨任务等待。

| ID | 任务 | 负责人 | 估算 | 依赖 | 主要产出/验收 |
|---|---|---|---|---|---|
| P0 | 设计冻结、任务板、共享接口清单 | E1 | 0.5 | 无 | 范围/接口/测试矩阵确认；任务拆分 |
| C1 | Module、CLI 骨架、TOML 加载/默认值/校验、两 listener 装配 | E1 | 2.0 | P0 | `run/check/token/version`；非法配置退出 2；两个端口绑定 |
| C2 | 运行时快照、token 格式/哈希索引、启停/过期、配额解析 | E1 | 2.0 | C1 | 配置驱动快照；鉴权单测；`SIGHUP` 基础替换 |
| C3 | 测试夹具：fake clock、fake RoundTripper、临时配置、capture log | QA/Sec | 1.5 | C1 | 可复用的测试替身；无真实外网 |
| N1 | netguard：Transport、SSRF IP 校验、重定向检查、文件 ghcr 阻断 | E2 | 3.0 | P0 | 拨号/IP/重定向单测；环境代理禁用 |
| L1 | limiter：QPS、日请求/字节、单 token/全局并发、Lease | E2 | 2.0 | C2 | fake clock 测试；释放/幂等；日切 |
| H1 | httpx/logging：头白名单、安全头、错误 JSON/纯文本、请求 id | E2 | 1.5 | P0 | 头清洗单测；日志脱敏；公共错误映射 |
| F1 | 文件 URL 容错解析、站点改写、规则匹配、路径安全 | E1 | 3.0 | C2 | 表驱动解析/改写/规则测试；`ghcr.io` 拒绝 |
| F2 | 文件入口 handler：鉴权/规则/配额/上游/流式/Range/HEAD/302/错误 | E1 | 3.0 | F1、N1、L1、H1 | 文件测试矩阵核心项通过 |
| R1 | Registry 路径解析、token 位置、repository/operation 校验 | E2 | 1.5 | C2 | 路径/操作/穿越/超长测试；405/404 |
| R2 | GHCR token broker：获取、缓存、单飞、401 刷新、错误映射 | E2 | 3.0 | N1、H1 | fake token endpoint 测试；无 token 泄漏 |
| R3 | Registry handler：`/v2/`、manifest/blob/tags/referrers、Link、错误、配额 | E2 | 3.0 | R1、R2、L1、H1 | Registry 测试矩阵核心项通过 |
| I1 | 两个 listener 共享运行时、SIGHUP 原子替换、启动/关闭、CLI 汇总 | E1+E2 | 2.0 | F2、R3 | 双入口隔离；热加载；优雅退出；共享配额 |
| D1 | `config.example.toml`、README、systemd、nginx/Caddy、部署检查 | E2 | 2.0 | C1、I1 | 可复制部署；`merge_slashes off`；日志脱敏 |
| T1 | 全量测试矩阵、集成/进程级测试、race、缺口补齐 | QA/Sec | 4.0 | F2、R3、I1 | 测试矩阵通过；无跳过/伪造 |
| S1 | 安全审查：SSRF/token/头/路径/日志/GHCR broker；修复 | QA/Sec | 2.0 | T1 | 安全检查单通过；P0/P1 清零 |
| A1 | staging/手工验收、发布构建、文档同步、发布检查 | 全员 | 2.0 | S1、D1 | M4 门禁通过；发布记录 |
| B1 | 缓冲：环境问题、协议差异、评审等待、缺陷修复 | 全员 | 4.0 | 全程 | 不挤占质量门禁 |

计划实现与验证任务约 38 人日（不含 B1 的 4 人日缓冲）；总排期约 42 人日。4 周容量约 50 人日，B1 与日常协调、评审、演示占用剩余容量。

## 4. 周/日排期

### Week 1（D1–D5）：基础与接口

| 工作日 | E1 | E2 | QA/Sec | 里程碑 |
|---|---|---|---|---|
| D1 | P0、C1 骨架 | P0、N1 设计确认、H1 头表 | P0、C3 夹具设计 | M0 结束 |
| D2 | C1 TOML/校验；共享接口 | N1 Transport/IP 校验；L1 骨架 | C3 fake transport | 接口冻结 |
| D3 | C2 快照/鉴权/token | N1 重定向；L1 日计数 | C3 fake clock；CFG 单测 | — |
| D4 | C2 配额解析；F1 解析器 | N1 ghcr 阻断；H1 错误/日志 | C1/C2/N1/L1 测试审计 | — |
| D5 | F1 改写/规则；CLI 汇总 | H1 收尾；N1/L1 单测 | M1 测试证据；演示 | **M1** |

M1 出口：`devproxy check` 可运行；两个 listener 可绑定；配置/鉴权/网络/限流核心单测通过；`make check` 通过。

### Week 2（D6–D10）：双入口功能

| 工作日 | E1 | E2 | QA/Sec | 里程碑 |
|---|---|---|---|---|
| D6 | F2 文件 handler 骨架 | R1 Registry 路径解析 | RW/RULE 测试补齐 | — |
| D7 | F2 上游/头/Range/HEAD | R2 token broker + fake endpoint | FILE 测试补齐 | — |
| D8 | F2 302/配额/错误 | R2 缓存/单飞/401；R3 骨架 | REG 路径/token 测试 | — |
| D9 | F2 集成；文件 ghcr 阻断 | R3 manifest/blob/tags/Link | 双入口隔离测试 | — |
| D10 | 修复文件缺口 | R3 错误/配额/REFERRERS | M2 测试审计；演示 | **M2** |

M2 出口：文件 raw/改写/Range/HEAD/302 在 fake upstream 下通过；Registry `/v2/`、manifest/blob/tags、token broker、Link 重写在 fake 下通过；核心测试矩阵通过。

### Week 3（D11–D15）：集成、安全、staging

| 工作日 | E1 | E2 | QA/Sec | 里程碑 |
|---|---|---|---|---|
| D11 | I1 两 listener/SIGHUP/关闭 | I1 共享运行时/CLI 汇总 | 进程级测试骨架 | — |
| D12 | I1 配额共享/错误 | D1 config/README/systemd/nginx | OPS 测试 | — |
| D13 | 修复集成缺陷 | D1 staging 部署；staging 文件验收 | staging 文件/配额验收 | — |
| D14 | 安全相关文件修复 | staging Registry 验收；Link 验证 | 安全审查：SSRF/token/头/日志 | — |
| D15 | 修复 P0/P1 | 部署/协议修复 | M3 门禁；演示 | **M3** |

M3 出口：两个入口共享配额/热加载/优雅退出；systemd + 两个域名反向代理可用；文件与 GHCR staging 手工验收通过；安全审查 P0/P1 清零。

### Week 4（D16–D20）：全量验证与发布

| 工作日 | 内容 | 里程碑 |
|---|---|---|
| D16 | T1 全量矩阵：配置/鉴权/改写/规则/SSRF/限流/文件/Registry/日志/运维 | — |
| D17 | `make race`、`make build`、手工 GHCR pull、文件 Release、双域名/日志/回滚演练 | — |
| D18 | 文档同步、发布检查、staging token 轮换、最终缺陷修复 | M4 预备 |
| D19 | M4 门禁、PO 验收、生产部署/冒烟 | **M4** |
| D20 | 缓冲/收尾：已知限制记录、任务板关闭、复盘 | — |

## 5. 依赖与关键路径

```text
P0 → C1 → C2 → F1 → F2 ─┐
        └→ N1 ──────────┤
        └→ L1 ──────────┼→ I1 → D1 → S1 → A1 → M4
        └→ H1 ──────────┤
C2 → R1 → R2 → R3 ──────┘
QA: C3 → T1（贯穿 F2/R3/I1）
```

- 关键路径：P0 → C1 → C2 → F1 → F2 → I1 → T1/S1 → A1。
- 并行前提：M1 冻结共享接口（Snapshot、Token、Rule、FileTarget、RegistryRequest、Lease、HTTPError）；接口变更单独 PR，双方评审。
- E1 的 F2 依赖 N1/L1/H1 的接口，不依赖其内部实现；E2 的 R3 依赖 R1/R2。
- D1 可在 I1 期间并行编写文档/示例，但 staging 部署必须等 I1 完成。
- QA 的 T1 从 D6 开始按测试矩阵逐项补，不等到 D16 才开始。

## 6. 测试与里程碑映射

| 里程碑 | 必过测试组 | 证据 |
|---|---|---|
| M1 | CFG-01..12、AUTH-01..07、NET-01..10（单元）、LIM-01..09、LIM-11、OPS-01/02 | `go test` 输出；check 摘要 |
| M2 | RW-01..15、RULE-01..10、FILE-01..20、REG-01..24、REG-26、LOG-01..06 | 表驱动/集成测试；fake 请求捕获 |
| M3 | CFG-13..15、LIM-10、REG-25、REG-27、NET/FILE/REG 安全项、OPS-03..08、staging 手工 | staging 记录；安全审查单 |
| M4 | 全矩阵 + `make race` + `make build` + 手工验收 | 发布检查单；PO 验收记录 |

- 测试 ID 与用例定义见 [测试与验收](testing.md)。
- 单元测试随任务提交；集成测试在 M2 前覆盖两个 handler；进程级测试在 M3 前覆盖双监听/信号/热加载。
- 不用真实外网做 `make test`；真实 GitHub/GHCR 只在 staging/手工验收。
- 每个修复必须带回归测试；不把失败测试标记 skip 来过关。

## 7. 发布与回滚

### 发布前

- `make check`、`make race`、`make build` 全绿。
- staging 双域名验收：文件 raw/改写/Release、Docker pull、tags `Link`、配额、热加载、日志脱敏。
- 配置权限 `0640`/`0600`；两个域名访问日志关闭/脱敏；`registry_public_url` 正确；`merge_slashes off` 生效。
- 保留上一版二进制与配置；准备回滚命令。

### 发布

1. 构建静态二进制；记录版本与校验和。
2. 备份当前配置与二进制。
3. 安装新二进制/配置；`devproxy check` 通过。
4. `systemctl restart devproxy`；检查两个端口、`/healthz`、`/v2/`。
5. 冒烟：文件 raw、GitHub blob、Range；Docker pull 公开镜像；日志无 token。
6. 观察错误率/429/502；确认后轮换 staging token。

### 回滚

- 停止服务，恢复上一版二进制与配置，重启；无数据库迁移，无内容缓存，回滚是文件替换。
- 回滚后验证两个 listener、healthz、文件与 Registry 冒烟。
- 记录回滚原因与后续修复任务。

## 8. 容量与人员伸缩

| 编制 | 调整 |
|---|---|
| 1 名工程师 + 0.5 QA | 6–7 周；F/R 串行；先完成文件入口，再 Registry；安全审查后移但不可省略 |
| 2 名工程师 + 0.5 QA | 4 周基准；按本计划 |
| 3 名工程师 + 0.5 QA | 3 周；E3 承担 D1/T1/S1/A1，E1/E2 保留核心实现；接口冻结提前到 D1 |
| 无 QA | 2 名工程师各承担一半测试；M3 外部安全评审或 PO 加严验收；周期 +1 周 |

## 9. 风险、变更与升级

- 风险清单与应对见 [团队开发方案](team-development.md) 第 10 节；本计划在 D2/D5/D10/D15/D18 设检查点。
- GHCR 协议 spike 必须在 D7 前完成；若与设计不符，暂停 R3，更新设计文档并请 PO 批准，不静默改契约。
- Docker 客户端兼容性必须在 D13 前用真实客户端验证；失败则回退到 challenge 方案评审，不临时放宽安全边界。
- 任何 URL/token/config/Registry 语义变更：更新对应设计文档 + 测试矩阵 + 重估排期，PO 批准后执行。
- 范围蔓延（UI/DB/缓存/PAT/私有/其他 registry/push）拒绝进入本计划；需要新计划与明确授权。

## 10. 完成标准

- M4 门禁通过；所有里程碑出口条件有记录。
- 详细设计文档与实现一致；测试矩阵通过；手工验收记录完整。
- 两个域名、两个端口、单配置、共享 token/规则/配额、GHCR token broker 行为符合设计。
- 无 P0/P1 缺陷；已知限制与残余风险有记录；staging token 已轮换。
- PO 完成最终验收，发布/回滚路径已验证。
