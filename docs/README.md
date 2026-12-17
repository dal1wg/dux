# Redis / Valkey 物理机管理平台 · 文档入口

本仓库当前交付设计、验收规格和实施任务，尚未交付运行程序。面向 DBA，先覆盖只读纳管与独立监控，再逐步开放部署、变更、业务数据访问和项目自助服务。

## 阅读顺序

1. **理解设计**：[总体设计 v1.0](superpowers/specs/2026-12-17-redis-valkey-platform-design.md) 定义边界、选型及版本路线，下表提供模块细节。
2. **确定验收**：[产品 Spec](spec/README.md) 包含 24 项规格及 72 条验收条件。规则或范围调整先改 Spec，再同步设计和任务。
3. **分配工作**：[依赖与追踪矩阵](roadmap/traceability.md) → [后端 24 项](superpowers/plans/2026-12-17-backend.md) / [前端 24 项](superpowers/plans/2026-12-17-frontend.md)。编号相同即联调对。首个里程碑是 S01–S07，不要求首先完成整个平台。

## 详细设计索引

| 设计主题 | 文档 | 对应规格 |
| --- | --- | --- |
| 架构及运行 | [系统边界](architecture/system.md) · [Master 协作](master/control-plane.md) | S01–S07、S12 |
| 存储与身份 | [元数据模型](database/model.md) · [访问与凭据](security/access.md) | S01–S03、S16、S20–S24 |
| Agent | [通信协议](protocol/minion.md) · [Minion 运行](minion/runtime.md) | S03–S08、S15 |
| 前后端合同 | [REST v1](api/rest.md) · [Vue 页面](frontend/console.md) | 全部 |
| 独立监控 | [指标](monitoring/metrics.md) · [规则](alerting/rules.md) · [通知](notification/delivery.md) | S08–S12 |
| 部署运维 | [排布](scheduler/placement.md) · [部署](deployment/provision.md) · [变更与数据](operations/change.md) | S13–S21、S24 |
| 自动化与质量 | [工作流](workflow/engine.md) · [夹具、压测和发布](testing/verification.md) | S04、S12、S22–S23 及所有发布门禁 |

## 使用约定

需求以 Spec 的可观察行为为准，字段和状态分别以 REST、Agent 协议和领域状态机为准。任何冲突先按更严格的权限边界停止执行并修正文档。任务中提到的 `cmd/`、`internal/`、`web/`、`contracts/` 等路径是未来实现目标，不是现有源码。所有验收数据均为设计目标或测试输入，不是生产现状。
