# 独立指标管线

Minion 每 15 秒错峰采集，主机审核后只采主机和 Agent，实例确认并绑定后才采实例。采集账号只读，不扫描业务 Key。Gateway 验证主机、会话和绑定，拒绝未来时间偏差超过 60 秒的批次并上报时钟异常。通过独立 remote write 写入专用 VictoriaMetrics，初始保留 30 天。原始点不写入元库。

| 指标族示例 | 类型、单位 | 来源与例外 |
| --- | --- | --- |
| `host_cpu_seconds_total`、`host_memory_available_bytes` | counter 秒、gauge 字节 | Linux 受控接口，计数器重置处不计算负速率 |
| `host_fs_available_bytes`、`host_network_receive_bytes_total` | gauge、counter 字节 | 仅批准挂载点和网卡，限制设备标签数量 |
| `instance_up`、`instance_memory_used_bytes`、`instance_memory_limit_bytes` | gauge 布尔或字节 | 协议探测和 INFO；无权限不是 0，limit=0 不计算比例 |
| `instance_commands_total`、`instance_evicted_keys_total`、`instance_clients` | counter 次数、gauge 个数 | 每实例求速率再聚合，区分重启和实际回落 |
| `replica_link_up`、`replica_lag_bytes` | gauge 布尔或字节 | 比较同一复制来源的偏移，主节点不产出副本指标 |
| `cluster_slots_ok`、`cluster_healthy` | gauge 个数或布尔 | 同一集群多视图不求和，取最差值并标示冲突 |
| `proxy_up`、`proxy_process_cpu_seconds_total` | gauge、counter | 进程加协议探测，版本不支持的扩展指标标记 unsupported |
| `agent_dropped_batches_total`、`platform_queue_depth` | counter、gauge | 本机丢批与平台队列；时序库不可用时由控制面直接生成管理事件 |

标签仅允许稳定资源 ID、IDC、引擎及受限枚举。禁止 IP 变化造成新身份，禁止将原始 Key、错误文本、命令参数和任务 ID 作为标签。API 只允许目录中的指标；服务端先约束目标再查询。默认跨度 1 小时、单次上限 30 天、100 条序列和每序列 2000 点；超界要求缩小范围或增加步长。

缺样、过期、无权限、不支持、真实零值分开呈现。超过三个周期未收到有效样本标记 stale；区间缺口返回 null。只在同一次身份绑定内计算趋势。采集失败与指标存储写入失败分开计数，连续失败汇总成独立事件，不触发对所有实例的宕机推断。
