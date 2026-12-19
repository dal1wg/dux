# Redis / Valkey 物理机管理平台 · Vue 控制台

本目录交付 **V1.0a 前端任务 FE-01 至 FE-07**（对应 S01–S07），并已对齐并列工作树 `../../claude-backend/contracts/openapi.yaml` 的完整 **27 路径真实合同**（含强制改密、发现、候选复核确认、集群资产、代理组解除与实例对账）。V1.0b 及之后页面（FE-08 至 FE-24）不在本迭代范围，未注册路由。仅修改 `web/`；后端合同、后端示例与根目录文档均只读引用，未修改、未启动生产连接、未提交或合并。

产品代码与类型全部使用真实后端合同；Mock 仅用于本地演示与 Vitest/MSW 测试，并在真实合同缺失时作为生成器回退（不进入产品合同假设）。`CONTRACT_COVERAGE.appTypes.mockOnly` 当前为空，`pinnedDespiteRealSchema` 为空。

## 技术栈与结构

- Vue 3 + Vite + 严格 TypeScript（`vue-tsc --noEmit`）+ Pinia + Vue Router + Element Plus + ECharts（依赖已声明，趋势图用于 FE-08 之后）。
- `src/api/client.ts`：统一 `/api/v1` 请求层。`normalizeApiPath` 将 `/api/v1/system/status`、`/system/status` 以及意外重复前缀都规范为单一 `/api/v1`（不会出现 `/api/v1/api/v1`）；处理 `request_id`、`X-CSRF-Token`、`Idempotency-Key`、`If-Match`、UTC JSON、取消、客户端超时与 401/403/404/409/422/429/503，解析真实 `ErrorEnvelope { error:{code,message,fields?,retryable}, request_id }`；403 `PASSWORD_CHANGE_REQUIRED` 触发强制改密流程。
- `src/api/index.ts`：按真实合同封装 FE-01..07 全部端点，包括 `createDiscovery`、`listCandidates`、`getCandidate`、`recheckCandidate`、`confirmCandidate`、`listClusters`、`getCluster`、`detachCluster`、`detachProxyGroup`、`reconcileInstance`。
- `src/api/real-schema.ts` / `src/api/mock-schema.ts` / `src/api/schema.ts`：由 `npm run api:generate` 生成。真实合同类型在 `real-schema.ts`，供演示/测试的 Mock 合同类型在 `mock-schema.ts`；`schema.ts` 聚合导出 `SYSTEM_STATUS_PATH`、`CONTRACT_ROLE_ACTIONS`、`CONTRACT_CAPABILITIES`、`CONTRACT_COVERAGE` 与 49 个真实应用 DTO。
- `src/stores/session.ts`：从 `SessionView` 取得用户、授权动作、CSRF、改密要求和发现开关。`scopes` 从 `Grant` 派生，`clearScope()` 取消在途请求、清缓存并递增范围代次。
- `src/router.ts`：按服务端功能开关动态注册/移除页面路由，同时按真实动作校验；`/change-password` 为静态路由，强制改密期间只允许该页与注销。
- `src/shared`：`useSubmit`（意图摘要 + 幂等键 + 超时保留原键 + 409 重新确认 + `needs_review` 禁止重放）、`useCursorList`、`ConfirmDialog`、`StateBlock`。
- `src/features/<domain>`：`auth`（登录、强制改密）、`system`、`hosts`、`runs`、`discovery`、`clusters`（含 `ReconcileDialog`）。
- `mocks/examples/`：从后端 `contracts/examples/` 原样只读复制的 29 个真实样例，含新增 `discovery-accepted.json`、`candidates.json`、`candidate.json`、`candidate-recheck.json`、`candidate-confirm.json`、`error-stale-review.json`、`error-validation-failed.json`、`clusters.json`、`cluster.json`、`detach-cluster.json`、`detach-proxy-group.json`、`reconcile-same.json`、`reconcile-replacement.json`；FE-01..07 测试直接消费真实样例。
- `src/mocks`：MSW 状态机与夹具，响应形状/枚举/请求校验对齐真实 27 路径合同；仅用于本地演示和测试，不是生产连接，也不作为产品合同依据。
- `tests/`：Vitest 交互/合同/生成器/安全门禁测试（MSW + 合同样例 + 静态审计，**不是真实网络 E2E**）与 Playwright 真实 API E2E（默认 skipped）。

## 真实合同覆盖

`../../claude-backend/contracts/openapi.yaml` 当前包含 27 个路径；FE-01..07 全部对齐真实 DTO、枚举、授权动作与请求体：

| 范围 | 真实端点 | 关键对齐点 |
| --- | --- | --- |
| FE-01 系统状态 | `GET /api/v1/system/status` | `version/role/roles/started_at/uptime_seconds/ready/features`（对象）/`dependencies`（对象）/`migrations`；路径来自 `SYSTEM_STATUS_PATH`，客户端避免双前缀 |
| FE-02 登录与授权 | `POST /sessions`、`GET /me`、`POST /me/password`、`DELETE /sessions/current`、`GET /roles`、`PUT /roles/{id}`、`GET /audit-events` | `SessionView` 提供发现开关；角色变更使用 `If-Match: auth_version` 与 `{role?, grants?}`；首次改密提交 `{current_password,new_password}` 和 CSRF |
| FE-03 IDC 与主机 | `GET/POST /hosts`、`GET /hosts/{id}`、`POST /hosts/{id}/approve`、`POST /hosts/{id}/certificates`、`POST /hosts/{id}/disable` | 主机 `status` 与 `connection` 分离；筛选只含 `pending_approval/approved/disabled`；创建仅 `idc_id/rack_id/name/mode`；证书 `purpose=register\|runtime`、`fingerprint`、`not_after`，登记后重新 GET 主机详情 |
| FE-04 运行详情 | `GET /runs/{id}` | 真实 `RunDetail { run, steps, target_results, summary }`；覆盖 `queued/running/succeeded/partial/failed/needs_review/paused/canceled`；`needs_review` 不提供重试/重放 |
| FE-05 批量发现 | `POST /discoveries`、`GET /runs/{id}`、`GET /candidates` | 请求体仅 `{host_ids}`（UUID、1–200、不重复）+ `Idempotency-Key` + CSRF；202 返回 `{run_id}`；候选使用真实 `Candidate`/`CandidateMember`/`CandidateProxy`/`CandidateConflict`（`blocking`、`observed`、`completeness`、`missing_members: string[]`、`slot_ranges`、`status=pending_review\|reviewed\|confirmed`） |
| FE-06 拓扑复核与确认 | `GET /candidates/{id}`、`POST /candidates/{id}/recheck`、`POST /candidates/{id}/confirm` | 重扫必须提交 `{version}`、`Idempotency-Key` 和 CSRF，202 返回 `{run_id}`。确认提交 `{version,name,topology,expected_members}`，单机须先明确声明。409 刷新版本后等待用户确认，过期候选必须重扫 |
| FE-07 资产与差异 | `GET /clusters`、`GET /clusters/{id}`、`POST /clusters/{id}/detach`、`POST /proxy-groups/{id}/detach`、`POST /instances/{id}/reconcile` | 真实 `ClusterSummary`/`ClusterDetail`/`ClusterShard`/`ClusterInstance`/`ProxyGroup`/`ClusterDifference`；`freshness.state=fresh\|stale\|unknown`；身份隔离由 `instance.management_state=isolated` + `isolation_reason` 派生；`reconcile` 提交 `{decision:same_instance\|replacement,version,reason?}` 并区分恢复/退役新建；集群解除仅 `{reason?}` 返回 `{cluster_id,detached}`；代理组解除独立路径返回 `{proxy_group_id,detached}`；退役实例按 `management_state=retired` 独立展示 |

## 生成器

```bash
# 指定真实后端合同（显式路径相对当前工作目录，无效则失败且不写入任何生成文件）
npm run api:generate -- --contract ../../claude-backend/contracts/openapi.yaml

# 默认：合并后优先 ../contracts/openapi.yaml；当前不存在时回退到 mocks/openapi.v1a.yaml
npm run api:generate
```

- 显式 `--contract <path>`（或 `--contract=<path>`）必须是存在、非空、可解析为 OpenAPI 的文件；否则命令非零退出，错误输出 `[api:generate] ERROR`，不修改任何输出。
- `--out-dir <path>` 可把生成结果写到隔离目录（用于生成器验证，默认仍为 `src/api`）。
- 真实合同当前覆盖 **49 个应用 DTO**，`CONTRACT_COVERAGE.appTypes.mockOnly` 为 `[]`。
- 回退 Mock 合同 `mocks/openapi.v1a.yaml` 是真实 27 路径合同的只读镜像，仅用于无真实合同时的本地演示/单测；`mock-schema.ts` 文件头明确标注 TEMPORARY MOCK CONTRACT。真实合同存在时不会用 Mock schema 覆盖任何产品 DTO。
- 生成器同时输出 `SYSTEM_STATUS_PATH`、`CONTRACT_ROLE_ACTIONS`（含 `cluster.detach`、`instance.reconcile`、`candidate.confirm` 等）、`CONTRACT_CAPABILITIES` 与 `CONTRACT_COVERAGE`。

## 已修复的真实合同差异

1. **系统状态**：替换为真实 `version/role/roles/started_at/uptime_seconds/ready/features`（对象）/`dependencies`（对象）/`migrations`；功能开关与 `x-role-actions` 分别判断。
2. **会话与范围**：`scopes` 按 `project_id + idc_id` 从 `Grant` 去重派生，角色可用 `grants: []` 撤销最后一条授权。登录及 `GET /api/v1/me` 的 `data.features.discovery` 必须为 `true` 才开放发现和复核，动作权限独立校验。注销失败立即清除页面和会话数据，仅暂存一个非敏感的待注销标记以阻止刷新恢复旧会话，提供显式重试。
3. **动作名称**：统一为真实 `x-role-actions`，包括 `discovery.submit/read`、`candidate.read/recheck/confirm`、`cluster.read/detach`、`instance.read/reconcile`、`run.read` 等。
4. **CSRF、幂等与并发**：变更请求携带 `X-CSRF-Token`，主机登记、发现、重扫、确认、解除关联与实例对账携带 `Idempotency-Key`，角色编辑携带 `If-Match: auth_version`。主机登记超时可用原请求键重试。客户端区分非 JSON 或信封无效、范围取消、超时和网络错误。
5. **主机与证书**：`Host.status` 与 `Host.connection.status` 分离；证书 `purpose=register|runtime`、`fingerprint`、`not_after`，页面不接收/展示私钥；证书不符由活动运行证书指纹与连接指纹对比派生。
6. **运行详情**：展示 `summary`、逐目标状态/失败码/证据摘要及可选 `deadline_at`，时间统一显示 UTC。终态停止轮询，前端以服务端状态为准。
7. **审计**：展示真实 `AuditEvent` 字段与 `reason_code`，支持 `request_id`/`target_id` 过滤。
8. **强制改密**：`POST /me/password` 仅提交 `{current_password,new_password}` + CSRF；强制期间只显示改密页与注销；改密成功清除本地会话回登录；密码字段不进入 Pinia/URL/存储，Mock 请求日志脱敏。
9. **发现与候选**：候选改用真实字段 `name_suggest`、`primary_idc_id`、`observed/observed_at`、`completeness`、`issues`、`conflicts[].blocking`、`missing_members: string[]`、`slot_ranges`；删除旧 `observed_at`/`unrecognized`/`address`/`evidence` 等 Mock 形状；缺失成员通过主机列表确定可补扫性，不读取/展示原始进程参数或凭据。
10. **复核确认**：确认提交 `version`、`name`、`topology`、`expected_members`，重扫提交 `{version}`，两者均携带幂等键。409 刷新观测但不会自动重投。候选显示可选 `process_start_time` 作为进程启动标识。
11. **集群资产与对账**：分别显示 `process_start_time` 和 `observed_process_start_time`，分别表示已确认与观测的进程启动标识。集群或代理实例进入隔离时，禁止两类解绑并关闭已打开的解绑弹窗。隔离实例通过 `POST /instances/{id}/reconcile` 做 `same_instance`/`replacement` 对账，退役实例在独立页签展示。
12. **样例适配**：`mocks/examples/` 29 个真实样例全部由测试消费或校验，`contract.spec.ts` 还验证与后端 `contracts/examples/` 内容一致。

## 路由（V1.0a）

| 路由 | 页面与门禁 |
| --- | --- |
| `/login` | 登录 |
| `/change-password` | 强制/主动改密；`must_change_password` 为真时其它路由均重定向到此页 |
| `/system` | 系统状态（`system.status.read`；功能开关与权限分别展示） |
| `/system/access` | 角色与审计（`roles.read` 或 `audit.read`；编辑需 `roles.manage`） |
| `/hosts` | IDC 与主机、登记（`host.manage`）、审核（`host.approve`）、证书（`host.cert.manage`）、禁用（`host.disable`）、勾选发现（`discovery.submit` 且 `discovery` 开关开启） |
| `/discoveries/:id`、`/candidates/:id` | 真实发现结果、候选、复核、重扫与确认（`discovery` 开关 + `candidate.read`/`recheck`/`confirm`） |
| `/runs/:id` | 运行详情（`run.read`；2 秒轮询、失败退避至 30 秒、后台暂停、终态停止） |
| `/clusters`、`/clusters/:id` | 真实集群列表/详情、拓扑/实例/差异/退役记录、集群/代理组解除（`cluster.read`/`cluster.detach`）与实例对账（`instance.reconcile`） |

## 命令

在 `web/` 下执行：

```bash
npm install
npm run api:generate -- --contract ../../claude-backend/contracts/openapi.yaml
npm run typecheck
npm run test
npm run build
npm run e2e              # 未配置 E2E_BASE_URL 时明确 skipped，不标记为通过
```

本地 Mock 演示（MSW Service Worker，已复制 `public/mockServiceWorker.js`）：

```bash
VITE_USE_MOCK=true npm run dev
```

演示账号（仅 Mock）：`admin/admin-pass`、`dba/dba-pass`、`readonly/readonly-pass`；强制改密演示账号 `must-change/initial-pass`。真实后端联调时不要设置 `VITE_USE_MOCK`，开发代理默认转发 `/api` 到 `API_PROXY_TARGET`（默认 `http://127.0.0.1:8080`）。

## 真实 E2E 安全门禁、隔离夹具与会话清理

真实 Playwright E2E 默认未配置 `E2E_BASE_URL` 时全部 skipped，绝不以 Mock 代替真实验收。所有真实运行不连接默认/外部环境，只在隔离环境中提供显式夹具：

- **变更门禁**：主机登记/审核、发起发现、候选重扫、单机确认和首次改密在打开变更入口前检查 `E2E_ALLOW_MUTATION=true` 并加载显式隔离夹具。Playwright 拦截业务写请求，每个用例只放行已声明的同源方法和路径。主机登记与批量发现还验证请求体中的隔离目标。解绑用例只打开并取消对话框，始终保留零写断言。
- **明确夹具**（使用下面的清单入口自动解析，已有夹具也可显式提供原变量）：
  - 通用账号/只读：`E2E_USERNAME`、`E2E_PASSWORD`、`E2E_READONLY_USERNAME`、`E2E_READONLY_PASSWORD`、`E2E_AUDIT_REQUEST_ID`、`E2E_CLUSTER_ID`。
  - 写入和解绑取消场景（均需 `E2E_ALLOW_MUTATION=true`）：主机登记 `E2E_IDC_ID`、`E2E_HOST_NAME_PREFIX`，省略可选机架；发现 `E2E_HOST_ID`；重扫 `E2E_RECHECK_CANDIDATE_ID`；确认 `E2E_STANDALONE_CANDIDATE_ID`、`E2E_STANDALONE_CLUSTER_NAME_PREFIX`；解绑取消 `E2E_DETACHABLE_CLUSTER_ID`；首次改密 `E2E_MUST_CHANGE_USERNAME`、`E2E_MUST_CHANGE_PASSWORD`、`E2E_MUST_CHANGE_NEW_PASSWORD`，改密账号须专用且可重置。
  - 关键只读场景显式夹具：`E2E_UNKNOWN_RUN_ID` 须为未知结果；`E2E_CONFLICT_CLUSTER_ID` 须有隔离实例，`E2E_CONFLICT_PROXY_GROUP_ID` 为该集群中的活跃代理组；`E2E_EXPIRED_CANDIDATE_ID` 须已过期。其它只读夹具包括 `E2E_PARTIAL_RUN_ID`、`E2E_CANDIDATE_ID`、`E2E_RUN_ID`。未提供夹具时明确报错，实际状态不符时核心断言失败。
- **IDC 不默认选中**：`HostRegisterDialog` 默认 `idcId=''` 并显示“请选择 IDC”，未选择时本地校验拦截且不发请求；FE-03 E2E 断言选择框初始为空并显式 `selectOption(E2E_IDC_ID)`，验收测试覆盖“默认空值 + 未选择不提交”。
- **凭据与会话清理**：Playwright 关闭 trace、截图、视频和 Service Worker。用例夹具拒绝启用截图、trace 或视频的配置。登录/改密后在 `finally` 清空凭据字段，结束时通过会话接口注销并清除 Cookie 和浏览器存储。首次改密验证强制页限制、用旧 Cookie 验证服务端拒绝旧会话，并用新密码重新登录、注销。
- **无授权零业务写请求**：
  - `tests/e2e/policy.ts` 将 `/api/v1` 的 `POST`、`PUT`、`PATCH`、`DELETE` 作为写请求处理。只有与方法匹配的登录、注销请求可走会话例外。拦截器拒绝未经许可的请求并阻止写请求跟随重定向，记录仅含方法和路径。
  - E2E 只读场景通过 `trackBusinessWrites` 断言遍历主机、集群、集群详情、受限页与发现详情不发出业务写请求；解除对话框取消也断言零写请求。
  - `npm run test -- tests/acceptance/e2e-safety.spec.ts` 在本地模拟未开启变更、未放行具体请求、错误夹具和重定向，验证拦截后零网络转发。MSW 用例另外验证只读账号浏览主机、集群、发现和复核时零业务写请求。

### 隔离联调准备

1. 为本轮联调准备专用本地 MySQL 或 PostgreSQL 库，按后端 `master migrate`、`master bootstrap-admin`、`master server --role=all` 的顺序启动。将 `server.listen` 绑定回环地址，打开 `features.discovery`，从受限文件读取 DSN 和启动凭据。管理员先完成首次改密。后端种子使用 `ProvisionAccount` 建立独立只读账号和专用首次改密账号，并授予只读账号访问共享夹具 IDC 中的主机、集群所需的范围。
2. 由隔离种子或真实隔离接口准备下表中的场景。主机登记和发现等接口返回生成的 ID，运行种子则记录它创建的 `run_id`。从这些回执取值，当前没有按名称查询运行的 API。后端集成测试中的发现、复核和身份隔离用例可用于确认数据形状。`contracts/examples` 中的 UUID 只演示契约。
3. 在 `web/` 启动连接本地后端的前端，例如在 PowerShell 设置 `$env:API_PROXY_TARGET = 'http://127.0.0.1:8080'` 后运行 `npm run dev -- --host 127.0.0.1 --strictPort`。保持 `VITE_USE_MOCK` 未设置。在另一个 shell 中通过环境变量提供管理员和只读账号凭据，并设置 `$env:E2E_BASE_URL = 'http://127.0.0.1:5173'`。准备 Chromium 后执行 `npm run e2e:isolated -- .\fixtures.json.local`。
4. 首轮保持 `E2E_ALLOW_MUTATION` 未设置，写入用例会跳过。另轮准备可丢弃的夹具、专用改密账号和写入字段后，再设置 `$env:E2E_ALLOW_MUTATION = 'true'`。有有效期的候选在执行前生成，过期场景使用单独快照。完成后重置隔离夹具和账号。

| 清单字段 | 取值来源与状态 |
| --- | --- |
| `idcName`、`sharedClusterName` | 隔离 IDC 与共享集群的精确名称。两种账号均可读取共享集群 |
| `conflictClusterName`、`conflictProxyGroupName` | 有隔离数据库实例的活跃集群及其中的活跃代理组 |
| `auditRequestId` | 夹具操作响应里的 `request_id` 或 `X-Request-ID`，且可从审计查询到 |
| `runs.detail`、`runs.unknown`、`runs.partial` | 后端种子或实际响应记录的运行 UUID。未知结果为 `needs_review`，部分失败为 `partial` 且已物化可见候选 |
| `candidates.valid`、`candidates.expired` | 各自填 `{ "runId": "原始发现回执 UUID", "name": "精确候选建议名称" }`。复核会更新同一候选，查询列表仍用原始发现 ID。两者须复核通过，分别在有效期内和已过期 |
| `discoveryHostName`、`hostNamePrefix` | 写入轮专用字段。已批准、在线且会返回观测的隔离 Minion 主机精确名称，以及本轮新登记主机前缀 |
| `candidates.recheck`、`candidates.standalone` | 写入轮专用字段，形状同上。重扫和单机确认使用独立候选，单机为已通过复核的单成员、无阻断快照 |
| `standaloneClusterNamePrefix`、`detachableClusterName` | 写入轮专用字段。确认后集群前缀和无隔离实例的活跃集群精确名称。解绑用例检查取消路径 |

`.local` 文件已忽略，只存上表字段。预检通过登录会话和只读 API 分页查找名称、验证回执与状态并注销会话，向 Playwright 传入解析后的夹具。名称重复、记录不可见或状态不符会在用例前失败。`npm run e2e:list` 仅列用例，无需启动服务。

## 验证记录与未验项

- `npm run api:generate -- --contract ../../claude-backend/contracts/openapi.yaml` 从并列工作树生成真实类型，覆盖 49 个应用 DTO，Mock-only 0 个。显式无效路径失败，默认路径缺失时回退至 Mock 合同。
- `npm run typecheck`、`npm run build`：通过。
- `npm run test`：11 个测试文件、100 个用例通过。另用回环 Mock 验证夹具预检能解析名称和回执，且只提交登录与注销请求，业务写入为零。
- `npm run e2e:list` 枚举 17 个用例，未配置 `E2E_BASE_URL` 时 `npm run e2e` 全部跳过。**真实后端 E2E 未执行，跳过不计通过。**

### 剩余阻塞与待联调

1. **真实网络 E2E 未执行**：联调时在隔离环境准备 `E2E_BASE_URL`、隔离账号、上述夹具与浏览器。写操作需要 `E2E_ALLOW_MUTATION=true` 和可重置的夹具。核对后端启用 `features.discovery` 后再运行相关发现、重扫和确认用例。
2. **真实环境复验项**：登录、会话恢复与改密，`If-Match` 并发更新、CSRF 与幂等冲突，分页与跨范围过滤，证书轮换与指纹冲突，运行轮询与后台任务更新候选，确认 409 `STALE_REVIEW`/`VALIDATION_FAILED`，以及解绑和对账在数据库事务下的版本与幂等语义。
3. **合同演进**：`../../claude-backend/contracts/openapi.yaml` 仍在演进；合并后默认改为 `../contracts/openapi.yaml`，届时需重新执行生成、typecheck、test、build 并核对新增 schema。
4. **后续范围**：FE-08 至 FE-24（V1.0b 及以后）未实现、未注册路由。
