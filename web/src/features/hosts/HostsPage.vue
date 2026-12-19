<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue';
import { useRoute, useRouter } from 'vue-router';
import { api } from '@/api';
import { isApiError } from '@/api/client';
import type { Host, IDC } from '@/api/schema';
import { classifyError, errorCopy } from '@/shared/errors';
import { formatUtc } from '@/shared/format';
import { useCursorList } from '@/shared/useCursorList';
import { useSessionStore } from '@/stores/session';
import StateBlock from '@/shared/StateBlock.vue';
import ConfirmDialog from '@/shared/ConfirmDialog.vue';
import CertificatePanel from './CertificatePanel.vue';
import HostRegisterDialog from './HostRegisterDialog.vue';
import StartPanel from '@/features/discovery/StartPanel.vue';
import {
  CONNECTION_STATUS_BADGE,
  CONNECTION_STATUS_TEXT,
  HOST_MODE_TEXT,
  HOST_STATUS_BADGE,
  HOST_STATUS_HINT,
  HOST_STATUS_TEXT,
  isHostInScope,
  isHostSelectable,
} from './hostLabels';

const session = useSessionStore();
const route = useRoute();
const router = useRouter();

const HOST_STATUSES: Host['status'][] = ['pending_approval', 'approved', 'disabled'];

const allIdcs = ref<IDC[]>([]);

const scopeIdcOptions = computed<IDC[]>(() =>
  session.allIdcIds.map((id) => ({
    id,
    name: allIdcs.value.find((idc) => idc.id === id)?.name ?? id,
    created_at: '',
    updated_at: '',
  })),
);

const allowedIdcIds = computed<string[]>(() => {
  const current = session.currentIdcIds;
  if (current.length > 0) return current;
  return session.allIdcIds;
});

const allowedIdcOptions = computed<IDC[]>(() => {
  const allowed = allowedIdcIds.value;
  const source = allIdcs.value.length ? allIdcs.value : scopeIdcOptions.value;
  const filtered = source.filter((idc) => allowed.length === 0 || allowed.includes(idc.id));
  if (filtered.length > 0) return filtered;
  return scopeIdcOptions.value.filter((idc) => allowed.length === 0 || allowed.includes(idc.id));
});

function idcName(id: string): string {
  return (
    allowedIdcOptions.value.find((idc) => idc.id === id)?.name ??
    allIdcs.value.find((idc) => idc.id === id)?.name ??
    id
  );
}

const routeIdc = typeof route.query.idc_id === 'string' ? route.query.idc_id : '';
const initialIdc = (() => {
  if (routeIdc && allowedIdcIds.value.includes(routeIdc)) return routeIdc;
  return allowedIdcIds.value.length === 1 ? allowedIdcIds.value[0]! : '';
})();
const rawInitialStatus = typeof route.query.status === 'string' ? route.query.status : '';
const initialStatus = HOST_STATUSES.includes(rawInitialStatus as Host['status'])
  ? rawInitialStatus
  : '';

const idcFilter = ref(initialIdc);
const statusFilter = ref(initialStatus);
const refreshCounter = ref(0);

const effectiveIdc = computed(() => {
  const allowed = allowedIdcIds.value;
  if (idcFilter.value && allowed.includes(idcFilter.value)) return idcFilter.value;
  return allowed.length === 1 ? allowed[0]! : '';
});

const resetKey = () =>
  [session.scopeKey, session.scopeEpoch, effectiveIdc.value, statusFilter.value, refreshCounter.value].join('|');

const hostsList = useCursorList<Host>({
  fetchPage: async (cursor, signal) => {
    const data = await api.listHosts(
      {
        idc_id: effectiveIdc.value || undefined,
        status: statusFilter.value || undefined,
        cursor,
        limit: 50,
      },
      signal,
    );
    return { items: data.items, next_cursor: data.next_cursor, request_id: data.request_id };
  },
  resetKey,
  auto: true,
  enabled: () => session.authenticated,
});

const visibleHosts = computed(() =>
  hostsList.items.value.filter((host) => isHostInScope(host, allowedIdcIds.value)),
);
const ignoredCount = computed(() => hostsList.items.value.length - visibleHosts.value.length);

const canRegister = computed(() => session.can('host.manage'));
const canApprove = computed(() => session.can('host.approve'));
const canCert = computed(() => session.can('host.cert.manage'));
const canDisable = computed(() => session.can('host.disable'));
const canDiscover = computed(
  () => session.can('discovery.submit') && session.capabilities.discovery === true,
);

const selectedIds = ref<Set<string>>(new Set());

function isSelectable(host: Host): boolean {
  return isHostSelectable(host, allowedIdcIds.value);
}

function selectionDisabledReason(host: Host): string {
  if (!isHostInScope(host, allowedIdcIds.value)) return '不在当前授权范围';
  if (host.status !== 'approved') return '仅已批准主机可勾选';
  if (host.connection.status !== 'online' && host.connection.status !== 'unknown') {
    return '仅已连接的已批准主机可勾选';
  }
  return '';
}

function toggleSelection(host: Host, event: Event) {
  if (!isSelectable(host)) return;
  const checked = (event.target as HTMLInputElement).checked;
  const next = new Set(selectedIds.value);
  if (checked) next.add(host.id);
  else next.delete(host.id);
  selectedIds.value = next;
}

const selectedHostIds = computed(() =>
  visibleHosts.value.filter((host) => selectedIds.value.has(host.id) && isSelectable(host)).map((host) => host.id),
);

watch(
  () => [session.scopeKey, session.scopeEpoch, effectiveIdc.value, statusFilter.value].join('|'),
  () => {
    selectedIds.value = new Set();
  },
);

watch(visibleHosts, (hosts) => {
  const valid = new Set(hosts.filter((host) => isSelectable(host)).map((host) => host.id));
  const next = new Set<string>();
  for (const id of selectedIds.value) {
    if (valid.has(id)) next.add(id);
  }
  if (next.size !== selectedIds.value.size) selectedIds.value = next;
});

watch(
  () => session.scopeKey,
  () => {
    if (!session.authenticated) return;
    const allowed = allowedIdcIds.value;
    idcFilter.value = allowed.length === 1 ? allowed[0]! : '';
    syncUrl();
  },
);

function syncUrl() {
  if (!session.authenticated) return;
  const query = { ...route.query };
  if (effectiveIdc.value) query.idc_id = effectiveIdc.value;
  else delete query.idc_id;
  if (statusFilter.value) query.status = statusFilter.value;
  else delete query.status;
  void router.replace({ path: route.path, query });
}

function onIdcChange(event: Event) {
  idcFilter.value = (event.target as HTMLSelectElement).value;
  syncUrl();
}

function onStatusChange(event: Event) {
  statusFilter.value = (event.target as HTMLSelectElement).value;
  syncUrl();
}

function refresh() {
  refreshCounter.value += 1;
}

// ---------- Host actions ----------
const actionBusy = ref('');
const actionError = ref<unknown>(null);
const actionNotice = ref('');
const showRegister = ref(false);
const certHost = ref<Host | null>(null);
const disableTarget = ref<Host | null>(null);

function mergeHost(updated: Host) {
  const items = hostsList.items.value;
  const index = items.findIndex((host) => host.id === updated.id);
  if (index >= 0) {
    const next = [...items];
    next[index] = updated;
    hostsList.items.value = next;
  }
}

async function refreshHosts() {
  await hostsList.reload();
}

async function approve(host: Host) {
  if (actionBusy.value) return;
  actionBusy.value = `approve:${host.id}`;
  actionError.value = null;
  actionNotice.value = '';
  try {
    const updated = await api.approveHost(host.id);
    mergeHost(updated);
    actionNotice.value = `主机 ${host.name} 已批准；可继续登记注册/运行证书。`;
    await refreshHosts();
  } catch (raw) {
    actionError.value = raw;
  } finally {
    actionBusy.value = '';
  }
}

function askDisable(host: Host) {
  actionError.value = null;
  disableTarget.value = host;
}

async function confirmDisable() {
  const host = disableTarget.value;
  if (!host) return;
  actionBusy.value = `disable:${host.id}`;
  actionError.value = null;
  actionNotice.value = '';
  try {
    const updated = await api.disableHost(host.id);
    mergeHost(updated);
    disableTarget.value = null;
    actionNotice.value = `主机 ${host.name} 已禁用，会话已终止并拒绝重连。`;
    await refreshHosts();
  } catch (raw) {
    disableTarget.value = null;
    actionError.value = raw;
  } finally {
    actionBusy.value = '';
  }
}

function openCertificates(host: Host) {
  certHost.value = host;
}

function onCertificateUpdated(updated: Host) {
  mergeHost(updated);
  certHost.value = updated;
  actionNotice.value = '证书已登记，主机证书与连接信息已刷新。';
  void refreshHosts();
}

function onRegistered(host: Host) {
  showRegister.value = false;
  actionNotice.value = `主机 ${host.name} 已登记，当前为主机状态 pending_approval，等待审核。`;
  void refreshHosts();
}

function certActionLabel(host: Host): string {
  if (host.status === 'pending_approval') return '登记注册证书';
  if (!host.has_runtime_certificate) return '登记运行证书';
  return '查看证书';
}

const listErrorKind = computed(() =>
  hostsList.error.value ? classifyError(hostsList.error.value) : null,
);
const listForbidden = computed(
  () => listErrorKind.value === 'forbidden' || listErrorKind.value === 'unauthorized',
);
const listErrorCode = computed(() =>
  isApiError(hostsList.error.value) ? hostsList.error.value.code : '',
);
const listErrorRequestId = computed(() =>
  isApiError(hostsList.error.value) ? hostsList.error.value.requestId : '',
);

onMounted(async () => {
  try {
    const data = await api.listIdcs();
    allIdcs.value = data.items;
  } catch {
    // Filter options fall back to session grants.
  }
});
</script>

<template>
  <div class="page">
    <div class="page-header">
      <div>
        <h1 class="page-title">IDC 与主机</h1>
        <p class="page-subtitle">
          Minion 注册、审核、证书与连接状态；主机状态与连接状态分开显示，失联不推断数据库状态。
        </p>
      </div>
      <div class="inline-actions">
        <button
          v-if="canRegister"
          type="button"
          class="btn btn-primary"
          data-testid="host-register-open"
          @click="showRegister = true"
        >
          登记主机
        </button>
        <button type="button" class="btn" data-testid="hosts-refresh" :disabled="hostsList.loading.value" @click="refresh">
          刷新
        </button>
      </div>
    </div>

    <section class="panel">
      <div class="toolbar">
        <div class="field">
          <label for="host-idc-filter">IDC</label>
          <select
            id="host-idc-filter"
            data-testid="host-idc-filter"
            :value="effectiveIdc"
            @change="onIdcChange"
          >
            <option v-if="allowedIdcIds.length !== 1" value="">全部 IDC</option>
            <option v-for="idc in allowedIdcOptions" :key="idc.id" :value="idc.id">
              {{ idc.name }}
            </option>
          </select>
        </div>
        <div class="field">
          <label for="host-status-filter">主机状态</label>
          <select
            id="host-status-filter"
            data-testid="host-status-filter"
            :value="statusFilter"
            @change="onStatusChange"
          >
            <option value="">全部状态</option>
            <option value="pending_approval">待审核</option>
            <option value="approved">已批准</option>
            <option value="disabled">已禁用</option>
          </select>
        </div>
        <span v-if="hostsList.requestId.value" class="muted">请求编号：{{ hostsList.requestId.value }}</span>
      </div>

      <p v-if="actionNotice" class="success-text" role="status" data-testid="hosts-notice">{{ actionNotice }}</p>
      <StateBlock
        v-if="actionError"
        kind="error"
        compact
        :error="actionError"
        :message="errorCopy(actionError)"
      />
      <p v-if="ignoredCount > 0" class="muted" data-testid="hosts-ignored-note">
        有 {{ ignoredCount }} 条返回记录不在当前授权范围，已忽略且不可选择。
      </p>

      <StateBlock v-if="hostsList.loading.value && visibleHosts.length === 0" kind="loading" />
      <StateBlock
        v-else-if="hostsList.error.value && listForbidden"
        kind="forbidden"
        title="无权查看主机"
        :message="errorCopy(hostsList.error.value)"
        :request-id="listErrorRequestId"
        :code="listErrorCode"
      />
      <StateBlock
        v-else-if="hostsList.error.value"
        kind="error"
        :error="hostsList.error.value"
        :retryable="true"
        @retry="refresh"
      />
      <StateBlock
        v-else-if="visibleHosts.length === 0"
        kind="empty"
        title="暂无数据"
        message="当前筛选条件下没有可查看的主机记录"
      />
      <div v-else class="table-wrap">
        <table class="data-table" data-testid="hosts-table">
          <thead>
            <tr>
              <th v-if="canDiscover" scope="col">选择</th>
              <th scope="col">主机</th>
              <th scope="col">IDC / 机架</th>
              <th scope="col">主机状态</th>
              <th scope="col">连接状态</th>
              <th scope="col">连接信息</th>
              <th scope="col">证书</th>
              <th scope="col">可用动作</th>
            </tr>
          </thead>
          <tbody>
            <tr
              v-for="host in visibleHosts"
              :key="host.id"
              :data-testid="`host-row-${host.id}`"
              :class="{ selected: selectedIds.has(host.id) }"
            >
              <td v-if="canDiscover">
                <input
                  type="checkbox"
                  :aria-label="`选择主机 ${host.name}`"
                  :data-testid="`host-select-${host.id}`"
                  :checked="selectedIds.has(host.id)"
                  :disabled="!isSelectable(host)"
                  :title="selectionDisabledReason(host)"
                  @change="toggleSelection(host, $event)"
                />
              </td>
              <td>
                <strong>{{ host.name }}</strong>
                <div class="muted">
                  {{ HOST_MODE_TEXT[host.mode] }}<span v-if="host.maintenance"> · 维护中</span>
                </div>
                <div class="mono muted">{{ host.id }}</div>
              </td>
              <td>
                {{ idcName(host.idc_id) }}
                <div class="muted">{{ host.rack_id || '未填写机架' }}</div>
              </td>
              <td>
                <span
                  class="badge"
                  :class="HOST_STATUS_BADGE[host.status]"
                  :data-testid="`host-status-${host.id}`"
                >
                  {{ HOST_STATUS_TEXT[host.status] }}
                </span>
                <div class="muted">{{ HOST_STATUS_HINT[host.status] }}</div>
              </td>
              <td>
                <span
                  class="badge"
                  :class="CONNECTION_STATUS_BADGE[host.connection.status]"
                  :data-testid="`host-connection-${host.id}`"
                >
                  {{ CONNECTION_STATUS_TEXT[host.connection.status] }}
                </span>
                <div class="muted">
                  online={{ host.connection.online ? 'true' : 'false' }}
                  <span v-if="host.connection.last_seen"> · {{ formatUtc(host.connection.last_seen) }}</span>
                </div>
              </td>
              <td>
                <div v-if="host.agent_version">Minion {{ host.agent_version }}</div>
                <div>协议 v{{ host.protocol_major }}.{{ host.protocol_minor }}</div>
                <div v-if="host.connection.gateway_id">网关 {{ host.connection.gateway_id }}</div>
                <div class="muted">会话代次 {{ host.connection.epoch }}</div>
                <div v-if="host.connection.certificate_fingerprint" class="mono muted" style="word-break: break-all">
                  连接指纹 {{ host.connection.certificate_fingerprint }}
                </div>
              </td>
              <td>
                <div data-testid="host-cert-summary">
                  {{ host.has_runtime_certificate ? '已登记运行证书' : '未登记运行证书' }}
                </div>
                <button
                  type="button"
                  class="btn-link"
                  :data-testid="`host-cert-${host.id}`"
                  @click="openCertificates(host)"
                >
                  {{ certActionLabel(host) }}
                </button>
              </td>
              <td>
                <div class="inline-actions">
                  <button
                    v-if="host.status === 'pending_approval' && canApprove"
                    type="button"
                    class="btn btn-primary"
                    :data-testid="`host-approve-${host.id}`"
                    :disabled="actionBusy !== ''"
                    @click="approve(host)"
                  >
                    批准
                  </button>
                  <button
                    v-if="host.status !== 'disabled' && canDisable"
                    type="button"
                    class="btn btn-danger"
                    :data-testid="`host-disable-${host.id}`"
                    :disabled="actionBusy !== ''"
                    @click="askDisable(host)"
                  >
                    禁用
                  </button>
                  <span v-if="host.status === 'disabled'" class="muted">无可用动作</span>
                  <span
                    v-else-if="!canApprove && !canDisable && host.status === 'pending_approval'"
                    class="muted"
                  >
                    只读
                  </span>
                </div>
              </td>
            </tr>
          </tbody>
        </table>
      </div>

      <div class="pagination-bar">
        <span class="muted">共显示 {{ visibleHosts.length }} 台主机</span>
        <button
          v-if="hostsList.nextCursor.value"
          type="button"
          class="btn"
          data-testid="hosts-load-more"
          :disabled="hostsList.loadingMore.value"
          @click="hostsList.loadMore()"
        >
          {{ hostsList.loadingMore.value ? '加载中…' : '加载更多' }}
        </button>
      </div>
    </section>

    <StartPanel
      v-if="canDiscover"
      :host-ids="selectedHostIds"
      title="对所选主机执行批量发现"
      submit-label="开始批量发现"
    />

    <HostRegisterDialog
      v-if="showRegister"
      :idcs="allowedIdcOptions"
      :can-submit="canRegister"
      @registered="onRegistered"
      @cancel="showRegister = false"
    />

    <ConfirmDialog
      v-if="certHost"
      :open="true"
      :title="`主机证书：${certHost.name}`"
      cancel-text="关闭"
      :show-confirm="false"
      @cancel="certHost = null"
    >
      <CertificatePanel
        :host="certHost"
        :can-write="canCert"
        @updated="onCertificateUpdated"
        @close="certHost = null"
      />
    </ConfirmDialog>

    <ConfirmDialog
      v-if="disableTarget"
      :open="true"
      title="禁用主机"
      :description="`确认禁用主机 ${disableTarget.name}？禁用后立即断开会话并拒绝重连，资产与历史记录保留。`"
      confirmation-hint="禁用不会删除主机资产，也不会停止被管数据库实例。"
      confirm-text="确认禁用"
      cancel-text="取消"
      :danger="true"
      :busy="actionBusy === `disable:${disableTarget.id}`"
      @confirm="confirmDisable"
      @cancel="disableTarget = null"
    />
  </div>
</template>
