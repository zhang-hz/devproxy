# devproxy 文档

## 软件概念

- [软件概念](concept.md)

## 架构设计

按概念依赖顺序阅读：

1. [系统全景与运行时](architecture/overview.md)

## 详细设计

从配置与组件开始，再按两个入口、安全与运行部署展开：

1. [详细设计索引](design/README.md)
2. [配置详细设计](design/config.md)
3. [组件与运行时详细设计](design/components.md)
4. [文件入口详细设计](design/file-entry.md)
5. [Registry 入口详细设计](design/registry-entry.md)
6. [安全详细设计](design/security.md)
7. [CLI、运行与部署详细设计](design/operations.md)

## 验证

- [测试与验收](testing.md)

## 执行计划

- [团队开发方案](team-development.md)
- [开发计划](development-plan.md)

执行计划是独立的执行文档，不属于概念/架构/详细设计等知识型文档；可包含角色、阶段、估算与计划。

## 约束

开发与协作约束见 [AGENTS.md](../AGENTS.md)。概念、架构、详细设计与测试文档只描述稳态设计，不记录开发进度、阶段计划或方案选型过程。
