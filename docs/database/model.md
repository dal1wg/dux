# 元数据与存储契约

每套平台只选一个写入后端。Go `database/sql` + MySQL InnoDB 或 PostgreSQL；不做双写。以下为逻辑模型，`U()` 是唯一键，`I()` 是查询索引；跨库使用应用生成的 UUID、UTC 微秒时间、显式非空和外键。业务字段用可索引列，版本快照才用 JSON。关系删除受限，身份、审批与审计不级联清除。

| 表族 | 主要字段与约束 |
| --- | --- |
| `account,session,role,grant_scope` | 登录名规范化后唯一；session 仅存令牌摘要、到期时间及授权版本；授权记录主体、动作、项目、IDC、目标和有效期 |
| `project,idc,rack,pool,host` | 主机绑定 IDC、机架、资源池、模式、维护状态；机架、池和主机 IDC 必须一致；主机 ID 不用 IP |
| `minion_session` | PK(host_id)，证书指纹、epoch、gateway_id、last_seen、status；I(gateway_id,status,last_seen) |
| `discovery_run,observation,candidate` | U(run_id,host_id,endpoint)，字段级证据、采集时间、指纹；候选记录版本、成员摘要、冲突原因和复核到期时间 |
| `cluster,shard,instance,endpoint_binding` | U(project_id,idc_id,name_norm)；实例关联分片和主机，角色是观测值；活动绑定 U(host_id,port)、U(instance_id)，持久化 binding_version；退役释放绑定，不复用实例 ID |
| `proxy_group,proxy_instance,slot_range` | 每组一个后端，代理端口与数据端口共享唯一占用域；区间按拓扑版本排序验无重叠并覆盖 0–16383 |
| `workflow_template,workflow_run,step_run,job` | U(template_id,version)、U(run_id,step_key)、U(step_id,target_id,action_key)；job 存状态、lease_owner、epoch、expires_at、attempt；I(host_id,state,next_at,id) |
| `request_dedup,audit_event` | U(actor_id,operation,idem_key)，请求摘要和引用；审计 I(target_id,occurred_at,id)，I(request_id)，独立追加权限 |
| `artifact,config_version,reservation,resource_lock` | 制品摘要唯一；模板版本不可变；资源锁主键为规范化资源键，记录持有者、代次、过期时间；活动预占与绑定使用同一端口占用表 `port_claim`，U(host_id,port) |
| `rule_version,evaluation,active_alert,alert_event` | U(rule_id,version)，U(rule_id,target_id,dimension_hash) 保存最后窗口和状态；活动表 PK(fingerprint)，事件按 ID 保留，I(project_id,state,opened_at) |
| `contact_group,channel,route,silence,delivery` | 渠道只存 secret_ref；U(event_id,kind,round_no,channel_id,target_hash)，I(state,next_at,id)；记录载荷模板版本、脱敏错误和受理时间 |
| `handover,approval,execution_intent,script_version` | 保存动作、资源快照、摘要、策略版本、审批人、失效与消费时间；一次令牌 U(token_hash)，禁止保存业务明文 |
| `quota,service_request` | U(project_id,pool_id,resource_kind)，已用与预占分列；申请唯一关联工作流；失败释放需有现场证据 |

## 写入与恢复

1. 先验证身份与参数，再在事务内复核授权版本、资源版本和唯一键。幂等碰撞回读原引用并重新授权；摘要不符报 409。拒绝事件使用单独审计事务，不能因业务回滚丢失。回滚后不可见任何成功事件或待投递记录。
2. 领取队列使用 READ COMMITTED、条件索引、按 `next_at,id` 排序的 `FOR UPDATE SKIP LOCKED`，更新 owner、代次和数据库时钟计算的过期时间后提交。网络操作在事务外执行。写回须匹配 owner、epoch、有效租约和预期状态；影响零行即失去所有权。死锁仅重试纯数据库事务，最多 3 次。
3. `migrations/{mysql,postgres}/NNNN_name.sql` 版本一一对应。单独 `master migrate` 持迁移锁，记录校验和与 running/applied 状态；失败停止，检查 MySQL 隐式提交后的真实结构再修复。旧版本先兼容新增列，回填后再切读，最后收缩。严禁多角色启动自动改表。
4. MySQL 用 `DATETIME(6)`、`utf8mb4`，身份键用二进制比较；PostgreSQL 用 `timestamptz(6)`，应用层统一规范化。唯一键不依赖 NULL 行为、部分索引、JSON 运算符。双库种同一数据集，比较去掉随机 ID 和时间后的结果及并发冲突数。

指标原始点仅进时序库；SQLite 仅存 Minion 去重与受限回执。审计、工作流和通知历史按项目保留策略归档，未决任务和未送达记录绝不按普通 TTL 清理。备份恢复后先冻结调度、轮换会话代次、对账外部投递和 Agent 日志，再逐类解冻。
