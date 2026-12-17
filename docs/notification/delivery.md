# 通知中心

来源为告警、工作流和系统事件。规则匹配项目、IDC、目标类型、级别和事件种类，合并命中路由并按渠道和最终目标去重。不同授权范围不合并。默认首次立即、活动 30 分钟提醒一次，可设聚合窗口；静默、人工确认及依赖抑制不修改指标事实。无有效路由时显示异常，不递归发送自身失败消息。

## 传输契约

Webhook 使用 HTTPS POST，`Content-Type: application/json`，`X-Delivery-ID` 重试不变。启用签名时发送 Unix 秒 `X-Timestamp` 和 `X-Signature: sha256=<hex>`，对时间戳、换行、原始 UTF-8 请求体依次连接后做 HMAC-SHA256；接收端按投递 ID 去重。重试更新时间戳和签名。模板不允许代码执行。

```json
{"event_id":"30000000-0000-4000-8000-000000000001","kind":"firing","severity":"P1","resource":"cache-a","observed_at":"2026-12-17T02:05:00Z","value":93,"threshold":90,"unit":"percent"}
```

邮件使用 SMTP TLS 或强制 STARTTLS，校验证书，不回退明文。纯文本和转义 HTML 共用字段，按收件人独立记录，使用稳定 Message-ID。调试发送仅向获准测试目标发送固定样例，测试也记录审计。禁止模板含真实凭据或业务值。

## 投递状态

`queued → sending → accepted / retry_wait / failed / cancelled / unknown`。每次投递前复核范围、目标和事件状态。Webhook 2xx 表示受理，超时、429、5xx 和 SMTP 4xx 可按 5 秒、30 秒、120 秒重试三次，尊重更长的 Retry-After；其他 HTTP 4xx、重定向、证书失败和 SMTP 5xx 不自动重试。超时或崩溃可能已受理，记录不确定性，不能承诺外部恰好一次。永久失败需授权手工补发并关联原记录。

恢复时取消未发触发及提醒，向已接收或可能接收过触发且当前获准的目标发一次恢复。静默期内发生且恢复、从未触达的事件不补发。撤销目标时取消在途队列，已发消息不能撤回。渠道之间隔离工作池、限速和熔断。
