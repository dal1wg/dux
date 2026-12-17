# 系统边界与工程结构

面向千台以上 Linux 物理机、数百套单 IDC 集群。控制面中断不能中断 Redis、Valkey、Proxy 数据面。默认只纳管，不代管进程。设计基线见[总体架构](../superpowers/specs/2026-12-17-redis-valkey-platform-design.md)。

```mermaid
flowchart LR
  UI[Vue] -->|HTTPS| API
  API --> SQL[(MySQL 或 PostgreSQL)]
  Controller --> SQL
  Worker --> SQL
  Worker -->|异步投递| Dest[Webhook / SMTP]
  Minion -->|主动 mTLS 控制流| Gateway
  Gateway --> SQL
  Minion -->|独立指标流| Gateway
  Gateway --> VM[(VictoriaMetrics)]
  Controller --> VM
  API --> VM
  Minion -->|本机白名单操作| DB[Redis / Valkey / Proxy]
```

## 源码布局约定（实施时创建）

| 位置 | 责任 | 禁止依赖 |
| --- | --- | --- |
| `cmd/master`、`cmd/minion` | 参数、依赖装配、退出信号 | 不写业务规则 |
| `internal/master` | HTTP、控制器、执行器、连接网关 | API 不寻址具体 Agent；Worker 不直连业务实例 |
| `internal/domain` | 身份、资产、工作流、规则、授权决策 | 不依赖 HTTP、数据库方言、Vue |
| `internal/store` | 事务、仓储实现、方言及版本检查 | 不决定状态转换的合法性 |
| `internal/minion` | 本地发现、采集、执行、回执 | 不读平台元库；不替 DBA 调度其他主机 |
| `contracts` | REST 描述、Protobuf、脱敏样例 | 生成物禁止手改 |
| `web/src` | 类型客户端、路由、功能页面、可复用组件 | 不访问 SQL、时序库或 Minion |

## 运行与依赖

开发环境 `master server --role=all` 与生产角色使用同一套仓储和租约。生产将 API 与 Gateway 分别挂到支持 HTTPS、HTTP/2 长连接的入口；Controller 和 Worker 仅出站。每角色可以多副本，持久工作不靠进程内单例。Minion 由系统服务管理；现存数据库进程不随其停止。生产启用独立监控时另配 VictoriaMetrics，Minion 仅需访问 Gateway 和批准的制品源。

配置按内置安全默认值、配置文件、显式环境覆盖依次合并。私钥和密码用文件引用，启动时校验访问权限；未知字段、角色冲突、库版本不支持直接失败。`/livez` 仅检查进程，`/readyz` 检查本角色必需依赖，指标库故障不得摘除健康的资产 API。灰度开关作用域为版本、IDC、集群，关闭后后端也拒绝该动作。

容量从 `活跃序列数 ÷ 采样周期`、`主机数 ÷ 心跳周期` 估算平均负载，另测重连峰值和副本切换。不把计划容量视为已达 SLA。发布、降级与故障演练见[验证设计](../testing/verification.md)。
