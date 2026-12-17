# Redis / Valkey 平台 · 产品与验收 Spec 1.0

本目录定义可观察行为，区别于[总体设计](../superpowers/specs/2026-12-17-redis-valkey-platform-design.md)中的实现理由和后续任务清单。范围包括只读纳管、独立告警、自动化运维、独立数据权限和自助服务，不含跨 IDC 容灾、容器部署、旧监控集成或计费。后续版本不属于首期上线条件。

| 规格 | 交付版本 | 业务验收人视角 |
| --- | --- | --- |
| [S01–S07 控制面与资产](01-control.md) | V1.0a | DBA 无需改动现有数据库，即可确认真实资产及差异 |
| [S08–S12 监控及可靠性](02-observability.md) | V1.0b | 值班人员能解释每次告警、恢复、漏采和通知结果 |
| [S13–S18 部署与变更](03-lifecycle.md) | V1.1–V1.2 | 运维人员知道将改什么、在哪里停止、如何核验 |
| [S19–S24 数据与自动化](04-governance.md) | V1.3–V2 | 申请人只获得明确批准的对象、动作和时限 |

## 规范性约束

1. Linux 物理机；Redis、Valkey 的单机、主从、原生 Cluster；Valkey Proxy 只关联原生 Cluster。单套集群不可跨 IDC，同分片主从不可同主机新建。历史冲突只显示，不自动更正。
2. 元库 MySQL 8.0+ 或 PostgreSQL 14+，同一部署使用同一逻辑库。Go Master 支持 all/api/controller/worker/gateway；Go Minion 主动 mTLS 连接。Vue 3 控制台只连接 REST API。独立时序存储、Webhook 和 SMTP 不依赖旧监控。
3. 以 [REST v1](../api/rest.md) 为联调合同，[Agent v1](../protocol/minion.md) 为控制流合同。每个 ID 内的 AC 必须全部通过。下文 AC1、AC2、AC3 的完整编号为 `Sxx.AC1` 等。所有数值为默认配置下验收值，不代表实测能力。F1–F6 对应[测试夹具](../testing/verification.md)。
4. 全部写入必须校验权限、版本、审计与幂等；已知范围动作拒绝 403，范围外对象 404，冲突 409，参数错误 422，依赖不可用 503。无权读取时不返回资源内容。撤权须在执行及投递前复核；失败或未知不得伪报成功。
5. 每条规格对应同号 `BE-xx` 和 `FE-xx`。后端负责最终约束，前端负责可理解的反馈与交互保护。合并验收需要两侧测试、真实联调和脱敏证据，不以页面截图、Mock 或单库结果替代。任务及顺序见[追踪矩阵](../roadmap/traceability.md)。
