<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue';
import { useRoute, useRouter } from 'vue-router';
import { api } from '@/api';
import { isApiError } from '@/api/client';
import type { AuditEvent, RoleView } from '@/api/schema';
import { classifyError, errorCopy } from '@/shared/errors';
import { formatUtc } from '@/shared/format';
import { useCursorList } from '@/shared/useCursorList';
import { useSessionStore } from '@/stores/session';
import StateBlock from '@/shared/StateBlock.vue';
import RoleEditDialog from './RoleEditDialog.vue';

const session = useSessionStore();
const route = useRoute();
const router = useRouter();

const canRoles = computed(() => session.can('roles.read'));
const canManageRole = computed(() => session.can('roles.manage'));
const canAudit = computed(() => session.can('audit.read'));

function grantsSummary(role: RoleView): string {
  if (!role.grants || role.grants.length === 0) return '无授权范围';
  return role.grants
    .map((grant) => {
      const parts = [grant.action || '*'];
      if (grant.project_id) parts.push(`项目 ${grant.project_id}`);
      if (grant.idc_id) parts.push(`IDC ${grant.idc_id}`);
      if (grant.target_id) parts.push(`目标 ${grant.target_id}`);
      if (grant.expires_at) parts.push(`至 ${formatUtc(grant.expires_at)}`);
      return parts.join(' · ');
    })
    .join('；');
}

// ---------- Roles ----------
const roles = ref<RoleView[]>([]);
const rolesLoading = ref(false);
const rolesError = ref<unknown>(null);
const rolesRequestId = ref('');
const rolesNotice = ref('');
const editingRole = ref<RoleView | null>(null);
let rolesController: AbortController | null = null;
let rolesSeq = 0;

async function loadRoles() {
  if (!canRoles.value) return;
  rolesController?.abort();
  const mySeq = ++rolesSeq;
  const controller = new AbortController();
  rolesController = controller;
  rolesLoading.value = true;
  rolesError.value = null;
  try {
    const data = await api.listRoles(controller.signal);
    if (mySeq !== rolesSeq) return;
    roles.value = data.items;
    rolesRequestId.value = data.request_id;
  } catch (raw) {
    if (mySeq !== rolesSeq || (isApiError(raw) && raw.code === 'CANCELED')) return;
    rolesError.value = raw;
  } finally {
    if (mySeq === rolesSeq) rolesLoading.value = false;
  }
}

function onRoleSaved() {
  editingRole.value = null;
  rolesNotice.value = '角色已保存，授权版本 auth_version 已更新。';
  void loadRoles();
}

function onRoleConflict() {
  editingRole.value = null;
  rolesNotice.value = '角色已被其他人修改（版本冲突），已重新加载最新版本，请核对后再编辑。';
  void loadRoles();
}

// ---------- Audit ----------
const initialRequestId = typeof route.query.request_id === 'string' ? route.query.request_id : '';
const initialTargetId = typeof route.query.target_id === 'string' ? route.query.target_id : '';
const requestIdInput = ref(initialRequestId);
const requestIdFilter = ref(initialRequestId);
const targetIdInput = ref(initialTargetId);
const targetIdFilter = ref(initialTargetId);
const refreshCounter = ref(0);

const auditEnabled = computed(() => canAudit.value);

const auditList = useCursorList<AuditEvent>({
  fetchPage: async (cursor, signal) => {
    const data = await api.listAuditEvents(
      {
        request_id: requestIdFilter.value || undefined,
        target_id: targetIdFilter.value || undefined,
        cursor,
        limit: 50,
      },
      signal,
    );
    return { items: data.items, next_cursor: data.next_cursor, request_id: data.request_id };
  },
  resetKey: () =>
    [
      session.scopeKey,
      session.scopeEpoch,
      requestIdFilter.value,
      targetIdFilter.value,
      refreshCounter.value,
    ].join('|'),
  auto: false,
});

// Guard against stale scope content even if a response arrives late.
watch(
  () => [session.scopeKey, session.scopeEpoch] as const,
  () => {
    if (auditEnabled.value) void auditList.reload({ clear: true });
  },
);

onMounted(() => {
  if (canRoles.value) void loadRoles();
  if (auditEnabled.value) void auditList.reload({ clear: true });
});

onBeforeUnmount(() => {
  rolesSeq += 1;
  rolesController?.abort();
});

function applyAuditFilter() {
  requestIdFilter.value = requestIdInput.value.trim();
  targetIdFilter.value = targetIdInput.value.trim();
  const query = { ...route.query };
  if (requestIdFilter.value) query.request_id = requestIdFilter.value;
  else delete query.request_id;
  if (targetIdFilter.value) query.target_id = targetIdFilter.value;
  else delete query.target_id;
  void router.replace({ path: route.path, query });
  refreshCounter.value += 1;
  void auditList.reload({ clear: true });
}

function clearAuditFilter() {
  requestIdInput.value = '';
  targetIdInput.value = '';
  applyAuditFilter();
}

function eventInScope(event: AuditEvent): boolean {
  const current = session.currentScope;
  if (!current) return true;
  if (event.project_id && current.project_id && event.project_id !== current.project_id) return false;
  if (event.idc_id && current.idc_id && event.idc_id !== current.idc_id) return false;
  return true;
}

const visibleEvents = computed(() => auditList.items.value.filter(eventInScope));

const auditErrorKind = computed(() => (auditList.error.value ? classifyError(auditList.error.value) : null));
const auditForbidden = computed(() => auditErrorKind.value === 'forbidden' || auditErrorKind.value === 'unauthorized');
const auditErrorCode = computed(() =>
  isApiError(auditList.error.value) ? auditList.error.value.code : '',
);
const auditErrorRequestId = computed(() =>
  isApiError(auditList.error.value) ? auditList.error.value.requestId : '',
);

function resultBadge(result: AuditEvent['result']): string {
  if (result === 'success') return 'badge-ok';
  if (result === 'denied') return 'badge-danger';
  return 'badge-warn';
}

function resultText(result: AuditEvent['result']): string {
  if (result === 'success') return '成功';
  if (result === 'denied') return '拒绝';
  return String(result);
}
</script>

<template>
  <div class="page">
    <div class="page-header">
      <div>
        <h1 class="page-title">角色与审计</h1>
        <p class="page-subtitle">角色绑定、授权版本（auth_version）与脱敏审计记录；审计检索仅显示当前授权范围内的事件。</p>
      </div>
    </div>

    <section v-if="canRoles" class="panel" data-testid="roles-panel">
      <div class="row" style="justify-content: space-between">
        <h2 class="panel-title" style="margin: 0">角色</h2>
        <button type="button" class="btn" data-testid="roles-refresh" :disabled="rolesLoading" @click="loadRoles">
          刷新角色
        </button>
      </div>
      <p v-if="rolesNotice" class="success-text" role="status" data-testid="roles-notice">{{ rolesNotice }}</p>
      <StateBlock v-if="rolesLoading && roles.length === 0" kind="loading" compact />
      <StateBlock
        v-else-if="rolesError"
        kind="error"
        compact
        :error="rolesError"
        retryable
        @retry="loadRoles"
      />
      <StateBlock
        v-else-if="roles.length === 0"
        kind="empty"
        compact
        title="暂无角色"
        message="服务端未返回角色绑定"
      />
      <div v-else class="table-wrap">
        <table class="data-table" data-testid="roles-table">
          <thead>
            <tr>
              <th>用户名</th>
              <th>角色</th>
              <th>授权范围（grants）</th>
              <th>授权版本</th>
              <th>账号状态</th>
              <th>更新时间（UTC）</th>
              <th v-if="canManageRole">操作</th>
            </tr>
          </thead>
          <tbody>
            <tr
              v-for="role in roles"
              :key="role.id"
              :data-testid="`role-row-${role.username}`"
              :data-role-id="role.id"
            >
              <td>
                <strong>{{ role.username }}</strong>
                <div class="mono muted">{{ role.account_id }}</div>
              </td>
              <td><span class="badge badge-info">{{ role.role }}</span></td>
              <td data-testid="role-grants">{{ grantsSummary(role) }}</td>
              <td data-testid="role-auth-version">v{{ role.auth_version }}</td>
              <td>
                <span class="badge" :class="role.account_disabled ? 'badge-danger' : 'badge-ok'">
                  {{ role.account_disabled ? '已禁用' : '正常' }}
                </span>
              </td>
              <td>{{ formatUtc(role.updated_at) }}</td>
              <td v-if="canManageRole">
                <button
                  type="button"
                  class="btn-link"
                  :data-testid="`edit-role-${role.id}`"
                  @click="editingRole = role"
                >
                  编辑
                </button>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
      <p v-if="rolesRequestId" class="muted">请求编号：{{ rolesRequestId }}</p>
    </section>

    <section v-if="canAudit" class="panel" data-testid="audit-panel">
      <h2 class="panel-title">审计检索</h2>
      <form class="toolbar" data-testid="audit-filter-form" @submit.prevent="applyAuditFilter">
        <div class="field">
          <label for="audit-request-id">请求编号</label>
          <input
            id="audit-request-id"
            v-model="requestIdInput"
            type="text"
            placeholder="例如 req-discovery-01"
            data-testid="audit-request-id-input"
          />
        </div>
        <div class="field">
          <label for="audit-target-id">目标 ID</label>
          <input
            id="audit-target-id"
            v-model="targetIdInput"
            type="text"
            placeholder="目标对象 ID"
            data-testid="audit-target-id-input"
          />
        </div>
        <button type="submit" class="btn btn-primary" data-testid="audit-search">查询</button>
        <button type="button" class="btn" data-testid="audit-clear" @click="clearAuditFilter">清除条件</button>
        <button type="button" class="btn" data-testid="audit-refresh" @click="auditList.reload({ clear: true })">
          刷新
        </button>
      </form>

      <StateBlock v-if="auditList.loading.value && visibleEvents.length === 0" kind="loading" compact />
      <StateBlock
        v-else-if="auditList.error.value && auditForbidden"
        kind="forbidden"
        title="无权查看审计"
        :message="errorCopy(auditList.error.value)"
        :request-id="auditErrorRequestId"
        :code="auditErrorCode"
      />
      <StateBlock
        v-else-if="auditList.error.value"
        kind="error"
        compact
        :error="auditList.error.value"
        :retryable="!auditForbidden"
        @retry="auditList.reload({ clear: true })"
      />
      <StateBlock
        v-else-if="auditList.loaded.value && visibleEvents.length === 0"
        kind="empty"
        compact
        title="暂无审计记录"
        message="当前筛选条件下没有可见的审计事件"
      />
      <div v-else-if="visibleEvents.length > 0" class="table-wrap">
        <table class="data-table" data-testid="audit-table">
          <thead>
            <tr>
              <th>时间（UTC）</th>
              <th>请求编号</th>
              <th>操作者</th>
              <th>动作</th>
              <th>对象</th>
              <th>结果</th>
              <th>原因码</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="event in visibleEvents" :key="event.id" data-testid="audit-row">
              <td>{{ formatUtc(event.occurred_at) }}</td>
              <td class="mono">{{ event.request_id }}</td>
              <td>{{ event.actor_name }}</td>
              <td class="mono">{{ event.action }}</td>
              <td>
                {{ event.target_type }}
                <span class="mono">{{ event.target_id || '—' }}</span>
              </td>
              <td>
                <span class="badge" :class="resultBadge(event.result)">{{ resultText(event.result) }}</span>
              </td>
              <td data-testid="audit-reason-code">{{ event.reason_code || '—' }}</td>
            </tr>
          </tbody>
        </table>
      </div>
      <div class="pagination-bar">
        <span class="muted" data-testid="audit-count">当前显示 {{ visibleEvents.length }} 条</span>
        <button
          v-if="auditList.nextCursor.value"
          type="button"
          class="btn"
          data-testid="audit-load-more"
          :disabled="auditList.loadingMore.value"
          @click="auditList.loadMore()"
        >
          {{ auditList.loadingMore.value ? '加载中…' : '加载更多' }}
        </button>
      </div>
    </section>

    <RoleEditDialog
      v-if="editingRole"
      :role="editingRole"
      :can-submit="canManageRole"
      @saved="onRoleSaved"
      @conflict="onRoleConflict"
      @cancel="editingRole = null"
    />
  </div>
</template>
