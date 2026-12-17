# Master–Minion 协议 v1

`contracts/minion/v1/agent.proto` 定义 `OpenControl(stream AgentFrame) returns (stream MasterFrame)` 和 `PushMetrics(stream MetricBatch) returns (stream BatchAck)`；客户端均为 Minion。分开建立 HTTP/2 连接、背压队列和限额。消息采用 Protobuf；版本号和枚举零值不可当成功，删除字段保留原编号。

| 方向 | 消息 | 必要字段与处理 |
| --- | --- | --- |
| 上行 | Hello | host_id、boot_id、agent_version、protocol_major/minor、capabilities、未确认回执列表；身份匹配证书 SAN |
| 下行 | Welcome / Reject | session_epoch、心跳周期、服务端时间或拒绝原因；未审核仅能获取注册状态，主版本不兼容不得派单 |
| 上行 | Heartbeat | session_epoch、seq、当前任务数、队列深度、采集延迟；按服务端接收时间续期 |
| 下行 | Dispatch | job_id、attempt、action、params_digest、typed_params、deadline、resource_fence、binding_version；不传口令、不接收命令字符串 |
| 上行 | Accepted / Progress | job_id、attempt、seq、阶段、脱敏摘要；本地落盘后才 Accepted，过期进度不覆盖终态 |
| 上行 | Result | job_id、attempt、params_digest、result_id、outcome、error_code、evidence_digest、受限结果；重连补报保留相同 result_id |
| 下行 | ResultAck | result_id、committed 或 duplicate；只有提交成功才发送。冲突记录隔离，不能确认成成功 |
| 双向 | MetricBatch / BatchAck | host_id、epoch、batch_id、采样时间、资源 ID、绑定版本、指标族；回执表示写入或丢弃原因，不复用 Job 回执 |

## 连接和重放

首次登记由 DBA 预置主机 ID 和短期注册证书。核准后签发运行证书，轮换验证新旧身份一致；撤销即使现有会话失效。每次成功握手在元库递增代次，旧 Gateway 不能续期或派发；Minion 忽略旧代次帧。心跳 30 秒，连续 90 秒未到标为失联；退避 1–60 秒加全抖动。不触发主从切换。

`session_epoch` 标识连接，`attempt` 标识投递尝试，`resource_fence` 标识资源执行权，三者不能替代。断线不取消已执行动作。新连接补报旧结果时验证原主机、原摘要与 Job 证据，过期回执只参与对账，不逆转新终态。相同 Job 和摘要不得重复执行；同 ID 异摘要为冲突。只读任务明确失败后重新执行须生成有父引用的新 Job 或新步骤运行，不能把网络重投当作业务重试。

指标按批次限 1 MiB，单机最多缓冲 60 秒或 32 MiB，先到即丢最旧批并计数；控制结果超过 1 MiB 仅回传错误和摘要，不截断拓扑后冒充完整。磁盘不可写拒接新任务，仍报健康异常。V1.3 数据预览走独立短时授权流，不进入可重放消息。
