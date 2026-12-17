# REST v1 联调契约

所有路径相对 `/api/v1`；UTF-8 JSON、snake_case、UUID 字符串、RFC3339 UTC 时间。`{id}` 为路径资源 ID。列表 `?limit=50&cursor=...`，范围 1–200，按时间和 ID 稳定排序，游标绑定过滤条件与授权主体。跨域默认关闭；登录使用安全 Cookie，变更附 `X-CSRF-Token`，除会话建立、销毁及纯查询外，提交附 `Idempotency-Key`。仅保存摘要和资源引用，重发先验权，再回相同引用。资源编辑要求 `If-Match` 版本，确认操作使用请求内的 `version`。

成功 `200 {"data":...}`；创建 201；异步 202 返回 `data.run_id`；列表 `data.items` 和可空 `data.next_cursor`。所有响应带 `request_id`。404 用于不存在或不可见对象，403 用于已知范围内的动作拒绝，409 用于幂等冲突、版本过期或资源冲突，422 参数错误，429 限流，503 依赖不可用。失败形状：

```json
{"error":{"code":"STALE_REVIEW","message":"复核已过期","fields":{"version":"需重新复核"},"retryable":false},"request_id":"req-13"}
```

## 接口目录

同一行多个路径均相对于 v1，列出核心请求与返回，不把内部 SQL 字段自动暴露到浏览器。`run` 代表上述异步返回类型。

| 领域 | 方法与路径 | 请求 → 返回 |
| --- | --- | --- |
| 会话 | `POST /sessions`、`GET /me`、`DELETE /sessions/current` | username/password → user、actions、scopes、csrf_token；退出吊销服务端会话 |
| 系统 | `GET /system/status`、`GET /audit-events`、`GET /roles`、`PUT /roles/{id}` | 功能开关、依赖状态；按 request_id 查询脱敏审计；管理员更新授权版本 |
| 资源 | `GET/POST /idcs`、`GET/POST /hosts`、`POST /hosts/{id}/approve`、`POST /hosts/{id}/certificates`、`POST /hosts/{id}/disable` | idc_id、name、cert_fingerprint；证书用途与有效期 → id、status、epoch、last_seen |
| 纳管 | `POST /discoveries`、`GET /runs/{id}`、`GET /candidates` | host_ids → run；查询 state、steps、target_results；候选支持 run_id 过滤 |
| 复核 | `POST /candidates/{id}/recheck`、`GET /candidates/{id}`、`POST /candidates/{id}/confirm` | 重扫 → run；查询 version、members、conflicts、expires_at；确认 → cluster_id |
| 资产 | `GET /clusters`、`GET /clusters/{id}`、`POST /clusters/{id}/detach` | 项目和 IDC 过滤 → topology、shards、proxies、differences、binding_version；解除只改平台绑定 |
| 指标 | `GET /metrics/catalog`、`POST /metrics/query` | metric、target_ids、start、end、step_seconds → series[{target_id,points,freshness}]；缺样为 null |
| 规则 | `GET/POST /alert-rules`、`POST /alert-rules/preview`、`POST /alert-rules/{id}/publish` | mode、scope、condition、window_seconds、for_seconds、recover、interval_seconds → 版本或试算命中序列 |
| 事件 | `GET /alerts`、`POST /alerts/{id}/ack`、`POST /silences` | 状态、级别、资源过滤；reason、scope、ends_at → 静默记录；确认不等于恢复 |
| 通知 | `GET/POST /channels`、`POST /channels/{id}/test`、`GET/POST /contact-groups`、`GET/POST /routes`、`GET /deliveries`、`POST /deliveries/{id}/retry` | 渠道、凭据引用、路由与模板 → 脱敏配置、逐目标投递状态 |
| 部署 | `GET/POST /artifacts`、`GET/POST /templates`、`GET/POST /pools`、`POST /placements/preview`、`POST /deployments` | 规格与约束 → plan_id、version、placements、rejections；提交计划版本 → run |
| 运维 | `POST /handovers`、`POST /operations/preview`、`POST /operations`、`POST /approvals/{id}/decide` | 动作、目标、预期版本 → 影响面、摘要、审批；核准的 plan_id → run |
| 诊断 | `GET /clusters/{id}/timeline`、`GET /instances/{id}/diagnostics` | 时间、section → 关联事件、脱敏 INFO、配置差异或慢日志摘要 |
| 数据 | `POST /data/inspect`、`POST /data/read`、`POST /data/intents`、`POST /data/execute`、`POST /data/transfers` | cluster_id、db、action、受限参数 → 游标页、脱敏预览、审批引用或结果；禁止缓存 |
| 自动化 | `GET/POST /scripts`、`GET/POST /workflows`、`POST /workflows/{id}/runs`、`POST /schedules`、`POST /runs/{id}/control` | 固定版本、targets、输入引用 → run；控制仅 pause/resume/cancel/reconcile |
| 自助 | `GET/POST /projects`、`PUT /projects/{id}/quota`、`GET/POST /service-requests` | 项目额度、申请规格 → approval_id、run_id、交付引用 |

## 可直接复用的联调场景

```http
POST /api/v1/discoveries
Content-Type: application/json
Idempotency-Key: discover-batch-a
X-CSRF-Token: test-fixture

{"host_ids":["10000000-0000-4000-8000-000000000001"]}
```

```json
{"data":{"run_id":"20000000-0000-4000-8000-000000000001"},"request_id":"req-11"}
```

按运行轮询，终态后 `GET /candidates?run_id=...`，触发复核并读取最新候选，最后提交 `POST /candidates/{id}/confirm`：

```json
{"version":4,"name":"cache-a","topology":"standalone","expected_members":["10000000-0000-4000-8000-000000000001:6379"]}
```

同键同体重放返回同一 cluster_id；同键异体报 `IDEMPOTENCY_CONFLICT`；新键引用失效版本报 `STALE_REVIEW`，前端必须重新复核。实现时在 `contracts/openapi.yaml` 固化以上操作以及各模块新增的详情、禁用、修订端点，按变更版本生成 TS 客户端。不得仅凭前端类型假定运行时返回合法。
