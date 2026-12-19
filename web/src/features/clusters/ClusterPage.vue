<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue';
import { useRoute } from 'vue-router';
import { api } from '@/api';
import { isApiError } from '@/api/client';
import type {
  ClusterDetail,
  ClusterInstance,
  ProxyGroup,
  ReconcileResponse,
} from '@/api/schema';
import { classifyError, errorCopy } from '@/shared/errors';
import { formatUtc } from '@/shared/format';
import { useSessionStore } from '@/stores/session';
import StateBlock from '@/shared/StateBlock.vue';
import TopologyPanel from './TopologyPanel.vue';
import DriftPanel from './DriftPanel.vue';
import DetachDialog from './DetachDialog.vue';
import ReconcileDialog from './ReconcileDialog.vue';

const route = useRoute();
const session = useSessionStore();

const clusterId = computed(() => String(route.params.id ?? ''));

type ClusterDetailWithMeta = ClusterDetail & { request_id?: string };
const detail = ref<ClusterDetailWithMeta | null>(null);
const loading = ref(true);
const error = ref<unknown>(null);
let controller: AbortController | null = null;
let seq = 0;

async function loadDetail(options: { clear?: boolean } = {}) {
  controller?.abort();
  const mySeq = ++seq;
  const myController = new AbortController();
  controller = myController;
  if (options.clear) {
    detail.value = null;
    error.value = null;
  }
  loading.value = true;
  error.value = null;
  try {
    const data = await api.getCluster(clusterId.value, myController.signal);
    if (mySeq !== seq) return;
    detail.value = data;
    isolationRejected.value = false;
  } catch (raw) {
    if (mySeq !== seq) return;
    if (isApiError(raw) && raw.code === 'CANCELED') return;
    error.value = raw;
  } finally {
    if (mySeq === seq) loading.value = false;
  }
}

type TabKey = 'topology' | 'instances' | 'differences' | 'retired';
const tab = ref<TabKey>('topology');
const tabs: Array<{ key: TabKey; label: string; testid: string }> = [
  { key: 'topology', label: '拓扑', testid: 'tab-topology' },
  { key: 'instances', label: '实例', testid: 'tab-instances' },
  { key: 'differences', label: '配置差异', testid: 'tab-differences' },
  { key: 'retired', label: '退役记录', testid: 'tab-retired' },
];

function onTabKeydown(event: KeyboardEvent, index: number) {
  if (event.key !== 'ArrowRight' && event.key !== 'ArrowLeft') return;
  event.preventDefault();
  const delta = event.key === 'ArrowRight' ? 1 : -1;
  const next = tabs[(index + delta + tabs.length) % tabs.length]!;
  tab.value = next.key;
}

const notice = ref('');
const actionError = ref<unknown>(null);
const isolationRejected = ref(false);
type DetachState =
  | { scope: 'cluster' }
  | { scope: 'proxy'; group: ProxyGroup };
const detachState = ref<DetachState | null>(null);
const reconcileTarget = ref<ClusterInstance | null>(null);

onMounted(() => {
  void loadDetail();
});

onBeforeUnmount(() => {
  seq += 1;
  controller?.abort();
});

watch(clusterId, () => {
  tab.value = 'topology';
  detachState.value = null;
  reconcileTarget.value = null;
  notice.value = '';
  actionError.value = null;
  isolationRejected.value = false;
  void loadDetail({ clear: true });
});

watch(
  () => [session.scopeKey, session.scopeEpoch].join('|'),
  () => {
    if (!session.authenticated) return;
    detachState.value = null;
    reconcileTarget.value = null;
    void loadDetail({ clear: true });
  },
);

const canDetach = computed(() => session.can('cluster.detach'));
const canReconcile = computed(() => session.capabilities.discovery === true && session.can('instance.reconcile'));

watch(canReconcile, (allowed) => {
  if (!allowed) reconcileTarget.value = null;
});

const isolatedInstances = computed(() =>
  (detail.value?.instances ?? []).filter((instance) => instance.management_state === 'isolated'),
);
const isolatedProxyIds = computed(() => (detail.value?.proxies ?? []).flatMap((group) =>
  group.instances.filter((instance) => instance.management_state === 'isolated').map((instance) => instance.id),
));
const conflictActive = computed(() => isolatedInstances.value.length > 0 || isolatedProxyIds.value.length > 0);
const conflictReason = computed(() => {
  if (!conflictActive.value) return '';
  const reasons = isolatedInstances.value
    .map((instance) => instance.isolation_reason)
    .filter((value): value is string => Boolean(value));
  return reasons.length > 0 ? reasons.join('；') : '检测到实例身份冲突并已隔离';
});
const conflictDetectedAt = computed(() => {
  const times = isolatedInstances.value
    .map((instance) => instance.observed_at)
    .filter((value): value is string => Boolean(value))
    .sort();
  return times.length > 0 ? times[times.length - 1]! : '';
});
const conflictSources = computed(() =>
  [...new Set([...isolatedInstances.value.map((instance) => instance.id), ...isolatedProxyIds.value])].join('、'),
);

const detachDisabledReason = computed(() => {
  if (!detail.value) return '详情尚未加载';
  if (!canDetach.value) return '当前账号没有解除关联权限';
  if (conflictActive.value || isolationRejected.value) return '存在隔离实例，需先完成实例身份对账';
  if (detail.value.status === 'detached') return '集群已解除平台关联';
  return '';
});

watch(detachDisabledReason, (reason) => {
  if (reason) detachState.value = null;
});

function openClusterDetach() {
  if (detachDisabledReason.value) return;
  actionError.value = null;
  detachState.value = { scope: 'cluster' };
}

function openProxyDetach(group: ProxyGroup) {
  if (detachDisabledReason.value || group.status !== 'active') return;
  actionError.value = null;
  detachState.value = { scope: 'proxy', group };
}

function openReconcile(instance: ClusterInstance) {
  if (!canReconcile.value || instance.management_state !== 'isolated') return;
  actionError.value = null;
  reconcileTarget.value = instance;
}

async function onDetached(_response: unknown) {
  const scope = detachState.value?.scope;
  detachState.value = null;
  notice.value =
    scope === 'proxy'
      ? '已解除代理组平台关联；实例继续运行，未发送停止指令。'
      : '已解除集群平台关联；实例继续运行，未删除文件或历史，未发送停止指令。';
  await loadDetail();
}

async function onIsolationConflict(failure: unknown) {
  actionError.value = failure;
  isolationRejected.value = true;
  detachState.value = null;
  await loadDetail();
}

async function onReconciled(response: ReconcileResponse) {
  reconcileTarget.value = null;
  notice.value =
    response.decision === 'replacement'
      ? `已确认实例替换：旧实例退役，新实例 ${response.new_instance_id ?? ''} 已建立绑定。`
      : '已完成同一实例身份对账，隔离已解除。';
  await loadDetail();
}

const FRESHNESS_TEXT: Record<string, string> = {
  fresh: '新鲜',
  stale: '过期',
  unknown: '未知',
};
const FRESHNESS_BADGE: Record<string, string> = {
  fresh: 'badge-ok',
  stale: 'badge-warn',
  unknown: 'badge-danger',
};
const TOPOLOGY_TEXT: Record<ClusterDetail['topology'], string> = {
  standalone: '单机',
  replication: '主从',
  cluster: '原生 Cluster',
};
const ENGINE_TEXT: Record<string, string> = {
  redis: 'Redis',
  valkey: 'Valkey',
};
const STATUS_TEXT: Record<ClusterDetail['status'], string> = {
  active: '活跃',
  detached: '已解除平台关联',
};
const STATUS_BADGE: Record<ClusterDetail['status'], string> = {
  active: 'badge-ok',
  detached: 'badge-warn',
};
const MANAGEMENT_STATE_TEXT: Record<string, string> = {
  active: '正常',
  isolated: '已隔离',
  retired: '已退役',
};
const MANAGEMENT_STATE_BADGE: Record<string, string> = {
  active: 'badge-ok',
  isolated: 'badge-danger',
  retired: 'badge-warn',
};
const ROLE_TEXT: Record<string, string> = {
  master: '主',
  replica: '从',
  standalone: '单机',
  proxy: '代理',
  unknown: '未知',
};

const currentInstances = computed(() => {
  const d = detail.value;
  if (!d) return [];
  return d.instances.filter((instance) => instance.management_state !== 'retired');
});
const retiredInstances = computed(() => {
  const d = detail.value;
  if (!d) return [];
  return d.instances.filter((instance) => instance.management_state === 'retired');
});

const errorKind = computed(() => (error.value ? classifyError(error.value) : null));
const forbiddenLike = computed(() => {
  if (errorKind.value === 'forbidden') return true;
  if (isApiError(error.value) && error.value.status === 404) return true;
  return false;
});
</script>

<template>
  <div class="page" data-testid="cluster-page">
    <div class="page-header">
      <div>
        <h1 class="page-title">
          {{ detail ? detail.name : '集群详情' }}
        </h1>
        <p class="page-subtitle">
          集群 ID：<span class="mono">{{ clusterId }}</span>
        </p>
      </div>
      <div class="inline-actions">
        <button
          type="button"
          class="btn"
          data-testid="cluster-refresh"
          :disabled="loading"
          @click="loadDetail()"
        >
          刷新
        </button>
        <button
          v-if="detail"
          type="button"
          class="btn btn-danger"
          data-testid="detach-open"
          :disabled="Boolean(detachDisabledReason)"
          :title="detachDisabledReason"
          @click="openClusterDetach"
        >
          解除平台关联
        </button>
      </div>
    </div>

    <StateBlock v-if="loading && !detail" kind="loading" title="加载集群详情" />
    <StateBlock
      v-else-if="error && !detail && forbiddenLike"
      kind="forbidden"
      title="无法查看集群"
      :message="errorCopy(error)"
      :request-id="isApiError(error) ? error.requestId : ''"
      :code="isApiError(error) ? error.code : ''"
    />
    <StateBlock
      v-else-if="error && !detail"
      kind="error"
      :error="error"
      :retryable="true"
      @retry="loadDetail()"
    />

    <template v-else-if="detail">
      <div v-if="error" class="panel" data-testid="cluster-refresh-error">
        <p class="error-text">刷新失败：{{ errorCopy(error) }}</p>
      </div>
      <p v-if="notice" class="success-text" role="status" data-testid="cluster-notice">{{ notice }}</p>
      <StateBlock
        v-if="actionError"
        kind="error"
        compact
        :error="actionError"
        :message="errorCopy(actionError)"
      />

      <section
        v-if="conflictActive"
        class="panel"
        data-testid="identity-conflict-banner"
        role="alert"
        style="border-color: #f5c2c0; background: #fef2f2"
      >
        <h2 class="panel-title">身份冲突：存在隔离实例，禁止后续变更操作</h2>
        <p>
          {{ conflictReason }}。隔离实例已停止归入新样本并暂停变更。
          <span v-if="isolatedInstances.length">请通过“实例”页签完成身份对账（同一实例或确认替换）。</span>
          <span v-if="isolatedProxyIds.length">请核验隔离代理的身份。</span>
        </p>
        <dl class="kv-list">
          <div>
            <dt>最近检测/观测时间（UTC）</dt>
            <dd data-testid="conflict-detected-at">{{ formatUtc(conflictDetectedAt) }}</dd>
          </div>
          <div>
            <dt>隔离实例</dt>
            <dd data-testid="conflict-sources" class="mono">{{ conflictSources || '未知' }}</dd>
          </div>
        </dl>
      </section>

      <section class="panel" data-testid="cluster-summary">
        <div class="row" style="justify-content: space-between">
          <div class="row">
            <span class="badge badge-info">{{ ENGINE_TEXT[detail.engine] ?? detail.engine }}</span>
            <span class="badge">{{ TOPOLOGY_TEXT[detail.topology] }}</span>
            <span class="badge">{{ detail.idc_id }}</span>
            <span class="badge">项目 {{ detail.project_id || '—' }}</span>
            <span class="badge" :class="FRESHNESS_BADGE[detail.freshness.state]" data-testid="cluster-freshness">
              {{ FRESHNESS_TEXT[detail.freshness.state] ?? detail.freshness.state }}
            </span>
            <span class="badge" :class="STATUS_BADGE[detail.status]" data-testid="cluster-status">
              {{ STATUS_TEXT[detail.status] }}
            </span>
          </div>
          <span class="muted">绑定版本 v{{ detail.binding_version }}</span>
        </div>
        <dl class="kv-list" style="margin-top: 12px">
          <div>
            <dt>数据新鲜度</dt>
            <dd data-testid="cluster-freshness-detail">
              {{ FRESHNESS_TEXT[detail.freshness.state] ?? detail.freshness.state }}
              <span v-if="detail.freshness.state === 'unknown'" class="muted">（失联或观测过期，不推断数据库状态，原资产保留）</span>
              <span v-else-if="detail.freshness.state === 'stale'" class="muted">（观测已过期，保留原资产与已确认事实）</span>
              <span v-else class="muted">
                · 观测于 {{ formatUtc(detail.freshness.last_observed_at) }}
              </span>
            </dd>
          </div>
          <div>
            <dt>最近观测时间（UTC）</dt>
            <dd data-testid="cluster-last-observed">{{ formatUtc(detail.freshness.last_observed_at) }}</dd>
          </div>
          <div>
            <dt>请求编号</dt>
            <dd class="mono" data-testid="cluster-request-id">{{ detail.request_id || '—' }}</dd>
          </div>
          <div>
            <dt>分片 / 实例</dt>
            <dd>{{ detail.shard_count }} 分片 / {{ detail.instance_count }} 实例</dd>
          </div>
          <div>
            <dt>身份状态</dt>
            <dd>
              <span v-if="conflictActive" class="badge badge-danger">冲突（已隔离）</span>
              <span v-else class="badge badge-ok">正常</span>
            </dd>
          </div>
          <div v-if="detail.status === 'detached'">
            <dt>解除平台关联</dt>
            <dd data-testid="cluster-detached-info">
              {{ formatUtc(detail.detached_at) }}
              <span v-if="detail.detach_reason"> · {{ detail.detach_reason }}</span>
            </dd>
          </div>
        </dl>
        <p v-if="detachDisabledReason" class="muted" data-testid="detach-disabled-reason">
          解除关联不可用：{{ detachDisabledReason }}
        </p>
      </section>

      <div class="cluster-tabs" role="tablist" aria-label="集群详情页签" data-testid="cluster-tabs">
        <button
          v-for="(item, index) in tabs"
          :key="item.key"
          type="button"
          role="tab"
          class="tab-button"
          :class="{ active: tab === item.key }"
          :aria-selected="tab === item.key"
          :data-testid="item.testid"
          @click="tab = item.key"
          @keydown="onTabKeydown($event, index)"
        >
          {{ item.label }}
        </button>
      </div>

      <div v-if="tab === 'topology'" role="tabpanel" data-testid="tabpanel-topology">
        <TopologyPanel
          :shards="detail.shards"
          :proxies="detail.proxies"
          :can-detach-proxy="canDetach && detail.status === 'active'"
          :detach-disabled-reason="detachDisabledReason"
          @detach-proxy="openProxyDetach"
        />
      </div>

      <div v-else-if="tab === 'instances'" role="tabpanel" data-testid="tabpanel-instances">
        <section class="panel">
          <h2 class="panel-title">当前实例</h2>
          <p v-if="retiredInstances.length > 0" class="muted" data-testid="retired-instance-note">
            有 {{ retiredInstances.length }} 条已退役实例记录，请查看“退役记录”页签。
          </p>
          <StateBlock
            v-if="currentInstances.length === 0"
            kind="empty"
            compact
            title="暂无当前实例"
            message="当前集群没有活跃或隔离实例记录"
          />
          <div v-else class="table-wrap">
            <table class="data-table" data-testid="instances-table">
              <thead>
                <tr>
                  <th>实例 ID</th>
                  <th>主机</th>
                  <th>端口</th>
                  <th>角色 / 观测角色</th>
                  <th>管理状态</th>
                  <th>绑定版本</th>
                  <th>引擎 / 版本</th>
                  <th>数据目录</th>
                  <th>进程启动标识</th>
                  <th>新鲜度 / 最近观测（UTC）</th>
                  <th>操作</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="instance in currentInstances" :key="instance.id" :data-testid="`instance-row-${instance.id}`">
                  <td class="mono">{{ instance.id }}</td>
                  <td>
                    {{ instance.host_name || instance.host_id }}
                    <div class="mono muted">{{ instance.host_id }}</div>
                  </td>
                  <td class="mono">{{ instance.port }}</td>
                  <td>
                    {{ ROLE_TEXT[instance.role] ?? instance.role }} /
                    {{ ROLE_TEXT[instance.observed_role] ?? instance.observed_role }}
                  </td>
                  <td>
                    <span class="badge" :class="MANAGEMENT_STATE_BADGE[instance.management_state]">
                      {{ MANAGEMENT_STATE_TEXT[instance.management_state] ?? instance.management_state }}
                    </span>
                    <div v-if="instance.isolation_reason" class="muted">{{ instance.isolation_reason }}</div>
                  </td>
                  <td>v{{ instance.binding_version }}</td>
                  <td>{{ instance.engine }} {{ instance.version }}</td>
                  <td class="mono">{{ instance.data_dir || '—' }}</td>
                  <td>
                    <div data-testid="instance-process-start">已确认：{{ instance.process_start_time || '—' }}</div>
                    <div data-testid="instance-observed-process-start">观测：{{ instance.observed_process_start_time || '—' }}</div>
                  </td>
                  <td>
                    <span class="badge" :class="FRESHNESS_BADGE[instance.freshness.state]">
                      {{ FRESHNESS_TEXT[instance.freshness.state] ?? instance.freshness.state }}
                    </span>
                    <div class="muted">{{ formatUtc(instance.observed_at ?? instance.freshness.last_observed_at) }}</div>
                  </td>
                  <td>
                    <button
                      v-if="instance.management_state === 'isolated' && canReconcile"
                      type="button"
                      class="btn btn-primary"
                      :data-testid="`reconcile-open-${instance.id}`"
                      @click="openReconcile(instance)"
                    >
                      实例对账
                    </button>
                    <span v-else-if="instance.management_state === 'isolated'" class="muted">
                      {{ session.capabilities.discovery ? '无对账权限' : '发现与复核未启用，暂不可对账' }}
                    </span>
                    <span v-else class="muted">—</span>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </section>
      </div>

      <div v-else-if="tab === 'differences'" role="tabpanel" data-testid="tabpanel-differences">
        <DriftPanel :differences="detail.differences" :binding-version="detail.binding_version" />
      </div>

      <div v-else role="tabpanel" data-testid="tabpanel-retired">
        <section class="panel">
          <h2 class="panel-title">退役记录</h2>
          <p class="muted">
            退役实例与当前实例隔离，不复用实例 ID，不继承授权；保留原因与最近观测时间。
          </p>
          <StateBlock
            v-if="retiredInstances.length === 0"
            kind="empty"
            compact
            title="暂无退役记录"
            message="当前集群没有已退役实例"
          />
          <div v-else class="table-wrap">
            <table class="data-table" data-testid="retired-table">
              <thead>
                <tr>
                  <th>退役实例 ID</th>
                  <th>主机</th>
                  <th>端口</th>
                  <th>引擎 / 版本</th>
                  <th>数据目录</th>
                  <th>退役原因</th>
                  <th>绑定版本</th>
                  <th>最近观测（UTC）</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="record in retiredInstances" :key="record.id" data-testid="retired-row">
                  <td class="mono">{{ record.id }}</td>
                  <td>
                    {{ record.host_name || record.host_id }}
                    <div class="mono muted">{{ record.host_id }}</div>
                  </td>
                  <td class="mono">{{ record.port }}</td>
                  <td>{{ record.engine }} {{ record.version }}</td>
                  <td class="mono">{{ record.data_dir || '—' }}</td>
                  <td>{{ record.isolation_reason || '—' }}</td>
                  <td>v{{ record.binding_version }}</td>
                  <td>{{ formatUtc(record.observed_at ?? record.freshness.last_observed_at) }}</td>
                </tr>
              </tbody>
            </table>
          </div>
        </section>
      </div>

      <DetachDialog
        v-if="detachState && detail && !detachDisabledReason"
        :cluster-id="detail.id"
        :cluster-name="detail.name"
        :binding-version="detail.binding_version"
        :scope="detachState.scope"
        :proxy-id="detachState.scope === 'proxy' ? detachState.group.id : undefined"
        :proxy-label="detachState.scope === 'proxy' ? detachState.group.name : undefined"
        @detached="onDetached"
        @isolated="onIsolationConflict"
        @cancel="detachState = null"
      />

      <ReconcileDialog
        v-if="reconcileTarget && canReconcile"
        :instance="reconcileTarget"
        @reconciled="onReconciled"
        @cancel="reconcileTarget = null"
      />
    </template>
  </div>
</template>

<style scoped>
.cluster-tabs {
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
  margin-bottom: 12px;
  border-bottom: 1px solid #dcdfe6;
}
.tab-button {
  border: none;
  background: transparent;
  padding: 8px 14px;
  cursor: pointer;
  color: #606266;
  border-bottom: 2px solid transparent;
  min-height: 36px;
}
.tab-button.active {
  color: #2563eb;
  border-bottom-color: #2563eb;
  font-weight: 600;
}
</style>
