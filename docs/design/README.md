# 详细设计索引

详细设计描述可直接落地的契约、算法、状态与失败语义。阅读顺序按依赖关系排列：

1. [配置详细设计](config.md)：单一 TOML 的字段、默认值、token 格式、规则、校验与热加载。
2. [组件与运行时详细设计](components.md)：共享运行时、核心类型、并发不变量、启动/关闭与包落点。
3. [文件入口详细设计](file-entry.md)：文件 URL 解析、站点改写、规则、上游传输、Range/HEAD/302 与错误。
4. [Registry 入口详细设计](registry-entry.md)：GHCR V2 路由、token broker/缓存、Link 重写、Registry 头与错误。
5. [安全详细设计](security.md)：威胁模型、SSRF、凭证、响应隔离、配置与残余风险。
6. [CLI、运行与部署详细设计](operations.md)：命令、退出码、信号、systemd、两个域名的 nginx/Caddy 配置。

测试与验收独立维护：[测试与验收](../testing.md)。

开发与协作约束见 [AGENTS.md](../../AGENTS.md)。本目录只描述稳态设计，不记录进度、阶段计划或方案选型过程。
