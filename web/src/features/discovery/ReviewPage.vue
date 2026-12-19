<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue';
import { useRoute, useRouter } from 'vue-router';
import { api } from '@/api';
import { isApiError } from '@/api/client';
import type { Candidate, RecheckRequest } from '@/api/schema';
import { classifyError, errorCopy } from '@/shared/errors';
import { formatCountdown, formatUtc } from '@/shared/format';
import { useSessionStore } from '@/stores/session';
import StateBlock from '@/shared/StateBlock.vue';
import { useSubmit } from '@/shared/useSubmit';
import ConfirmPanel from './ConfirmPanel.vue';

const route = useRoute();
const router = useRouter();
const session = useSessionStore();

const candidateId = computed(() => String(route.params.id ?? ''));

const candidate = ref<Candidate | null>(null);
const loading = ref(true);
const error = ref<unknown>(null);
const requestId = ref('');
let controller: AbortController | null = null;
let seq = 0;

const staleFromServer = ref<unknown>(null);
const recheckNotice = ref('');
const recheckConflict = ref('');

const now = ref(Date.now());
let tickTimer: ReturnType<typeof setInterval> | undefined;

const canConfirm = computed(
  () => session.can('candidate.confirm') && session.capabilities.discovery === true,
);
const canRecheck = computed(
  () => session.can('candidate.recheck') && session.capabilities.discovery === true,
);

async function loadCandidate(options: { clear?: boolean } = {}) {
  if (!session.capabilities.discovery) return;
  controller?.abort();
  const mySeq = ++seq;
  const myController = new AbortController();
  controller = myController;
  if (options.clear) {
    candidate.value = null;
    error.value = null;
    requestId.value = '';
  }
  loading.value = true;
  error.value = null;
  try {
    const data = await api.getCandidate(candidateId.value, myController.signal);
    if (mySeq !== seq) return;
    candidate.value = data;
    requestId.value = data.request_id;
    now.value = Date.now();
  } catch (raw) {
    if (mySeq !== seq) return;
    if (isApiError(raw) && raw.code === 'CANCELED') return;
    error.value = raw;
  } finally {
    if (mySeq === seq) loading.value = false;
  }
}

onMounted(() => {
  void loadCandidate();
  tickTimer = setInterval(() => {
    now.value = Date.now();
  }, 1000);
});

onBeforeUnmount(() => {
  seq += 1;
  controller?.abort();
  if (tickTimer) clearInterval(tickTimer);
});

watch(candidateId, () => {
  staleFromServer.value = null;
  recheckNotice.value = '';
  recheckConflict.value = '';
  void loadCandidate({ clear: true });
});

watch(
  () => [session.scopeKey, session.scopeEpoch].join('|'),
  () => {
    if (!session.authenticated) return;
    staleFromServer.value = null;
    void loadCandidate({ clear: true });
  },
);

const expiryRaw = computed<string | null>(() => {
  if (!candidate.value) return null;
  return candidate.value.expires_at ?? candidate.value.review_expires_at ?? null;
});

const expiresMs = computed(() => {
  if (!expiryRaw.value) return null;
  const parsed = new Date(expiryRaw.value).getTime();
  return Number.isNaN(parsed) ? null : parsed;
});

const expired = computed(() => {
  if (expiresMs.value === null) return false;
  return now.value >= expiresMs.value;
});

const remainingText = computed(() => {
  if (expiresMs.value === null) return '尚未复核';
  return formatCountdown(expiresMs.value - now.value);
});

const confirmableTopology = computed(() => {
  const topology = candidate.value?.topology;
  return topology === 'standalone' || topology === 'replication' || topology === 'cluster';
});

const blockers = computed<string[]>(() => {
  const current = candidate.value;
  if (!current) return [];
  const reasons: string[] = [];
  if (loading.value) reasons.push('正在刷新候选，请稍候');
  if (error.value) reasons.push('候选刷新失败，请先重新加载');
  for (const conflict of current.conflicts ?? []) {
    if (conflict.blocking) {
      reasons.push(`${conflict.code}：${conflict.message}`);
    }
  }
  if (current.missing_members.length > 0) {
    reasons.push(`存在 ${current.missing_members.length} 个缺失成员，需补扫`);
  }
  const incomplete = current.members.filter(
    (member) => !member.observed || member.completeness !== 'complete',
  );
  if (incomplete.length > 0) {
    reasons.push('部分成员缺少直接观测证据或字段不完整，不能确认');
  }
  if (!confirmableTopology.value) {
    reasons.push(`候选拓扑为 ${current.topology}，不能确认纳管`);
  }
  if (current.status === 'confirmed') {
    reasons.push('候选已确认');
  } else if (current.status === 'pending_review') {
    reasons.push('候选尚未完成复核，请先重新扫');
  } else if (current.status === 'reviewed' && current.review_status !== 'passed') {
    reasons.push(`复核状态不可确认（${REVIEW_STATUS_TEXT[current.review_status] ?? current.review_status}）`);
  }
  if (expiresMs.value === null) {
    reasons.push('复核缺少到期时间，请先重新扫');
  } else if (expired.value) {
    reasons.push('复核已过期（超过 5 分钟），请重新扫');
  }
  return [...new Set(reasons)];
});

const proxyWarnings = computed(() =>
  (candidate.value?.proxies ?? []).filter(
    (proxy) => proxy.completeness !== 'complete' || !proxy.backends || proxy.backends.length === 0,
  ),
);

const hasProxyUnassociated = computed(() =>
  (candidate.value?.conflicts ?? []).some((conflict) => conflict.code === 'PROXY_UNASSOCIATED'),
);

function onStaleReview(err: unknown) {
  staleFromServer.value = err;
  void loadCandidate();
}

function onConfirmed(clusterId: string) {
  void router.push(`/clusters/${encodeURIComponent(clusterId)}`);
}

const recheckCtrl = useSubmit({
  intent: () => ({ id: candidateId.value, version: candidate.value?.version ?? null }),
  execute: (intent, ctx) => {
    if (intent.version === null || !Number.isInteger(intent.version) || intent.version < 1) {
      throw new Error('候选缺少有效观测版本');
    }
    const body: RecheckRequest = { version: intent.version };
    return api.recheckCandidate(intent.id, body, { signal: ctx.signal, idempotencyKey: ctx.idempotencyKey });
  },
  onSuccess: async (result) => {
    recheckNotice.value = '已发起重新扫，正在跳转到新的运行…';
    await router.push({
      name: 'discovery-detail', params: { id: result.run_id }, query: { candidate_id: candidateId.value },
    });
  },
  onConflict: async (failure) => {
    recheckConflict.value = errorCopy(failure);
    await loadCandidate();
  },
});

const recheckDisabled = computed(() => !candidate.value || candidate.value.status === 'confirmed' ||
  candidate.value.review_status === 'pending' ||
  !Number.isInteger(candidate.value.version) || candidate.value.version < 1 ||
  loading.value || Boolean(error.value) || recheckCtrl.submitting);

async function recheck() {
  if (!canRecheck.value || recheckDisabled.value) return;
  recheckCtrl.reconfirm();
  recheckConflict.value = '';
  recheckNotice.value = '';
  await recheckCtrl.submit();
}

const errorKind = computed(() => (error.value ? classifyError(error.value) : null));
const forbidden = computed(() => errorKind.value === 'forbidden' || errorKind.value === 'not_found');

const TOPOLOGY_TEXT: Record<Candidate['topology'], string> = {
  standalone: '单机',
  replication: '主从',
  cluster: '原生 Cluster',
  proxy: '代理',
  unknown: '未知',
};
const ENGINE_TEXT: Record<string, string> = {
  redis: 'Redis',
  valkey: 'Valkey',
};
const ROLE_TEXT: Record<string, string> = {
  master: '主',
  replica: '从',
  standalone: '单机',
  proxy: '代理',
  unknown: '未知',
};
const STATUS_TEXT: Record<Candidate['status'], string> = {
  pending_review: '待复核',
  reviewed: '已复核',
  confirmed: '已确认',
};
const REVIEW_STATUS_TEXT: Record<string, string> = {
  '': '未复核',
  passed: '复核通过',
  changed: '复核变化',
  failed: '复核未通过',
  pending: '复核中',
};
const COMPLETENESS_TEXT: Record<string, string> = {
  complete: '完整',
  incomplete: '不完整',
};

function onConflictReload() {
  void loadCandidate();
}
</script>

<template>
  <div class="page" data-testid="review-page">
    <div class="page-header">
      <div>
        <h1 class="page-title">拓扑复核与确认</h1>
        <p class="page-subtitle mono">候选 {{ candidateId }}</p>
      </div>
      <div class="inline-actions">
        <button
          type="button"
          class="btn"
          data-testid="review-refresh"
          :disabled="loading"
          @click="loadCandidate()"
        >
          刷新
        </button>
        <button
          v-if="canRecheck"
          type="button"
          class="btn btn-primary"
          data-testid="recheck-button"
          :disabled="recheckDisabled"
          @click="recheck"
        >
          {{ recheckCtrl.submitting ? '发起中…' : '重新扫' }}
        </button>
      </div>
    </div>

    <p v-if="recheckNotice" class="success-text" role="status" data-testid="recheck-notice">{{ recheckNotice }}</p>
    <p v-if="recheckConflict" class="error-text" role="alert" data-testid="recheck-conflict">{{ recheckConflict }}</p>
    <StateBlock
      v-else-if="recheckCtrl.error"
      kind="error"
      compact
      :error="recheckCtrl.error"
      :message="recheckCtrl.errorMessage"
    />

    <StateBlock v-if="loading && !candidate" kind="loading" title="加载候选复核" />
    <StateBlock
      v-else-if="error && forbidden"
      kind="forbidden"
      title="无法查看候选"
      :message="errorCopy(error)"
      :request-id="isApiError(error) ? error.requestId : ''"
      :code="isApiError(error) ? error.code : ''"
    />
    <StateBlock
      v-else-if="error && !candidate"
      kind="error"
      :error="error"
      :retryable="true"
      @retry="loadCandidate()"
    />

    <template v-else-if="candidate">
      <div v-if="error" class="panel" data-testid="review-refresh-error">
        <p class="error-text">候选刷新失败：{{ errorCopy(error) }}</p>
      </div>

      <div
        v-if="staleFromServer"
        class="panel"
        data-testid="review-stale-banner"
        role="alert"
        style="border-color: #e6a23c; background: #fdf6ec"
      >
        <h2 class="panel-title">复核已失效，需重新扫</h2>
        <p>
          {{ isApiError(staleFromServer) ? staleFromServer.message : '复核已过期或拓扑已变化' }}。
          旧确认已被服务端拒绝（{{ isApiError(staleFromServer) ? staleFromServer.code : 'STALE_REVIEW' }}），
          请点击“重新扫”获取新观测；本页不提供强制提交。
        </p>
      </div>

      <section class="panel" data-testid="review-summary">
        <div class="row" style="justify-content: space-between">
          <div class="row">
            <h2 class="panel-title" style="margin: 0">
              {{ candidate.name_suggest || '未命名候选' }} · {{ ENGINE_TEXT[candidate.engine] ?? candidate.engine }} ·
              {{ TOPOLOGY_TEXT[candidate.topology] }}
            </h2>
            <span class="badge badge-info" data-testid="review-version">观测版本 v{{ candidate.version }}</span>
            <span class="badge" :class="expired ? 'badge-danger' : expiresMs === null ? 'badge-warn' : 'badge-ok'" data-testid="review-validity">
              {{ expiresMs === null ? '尚未复核' : expired ? '复核已过期' : `复核有效剩余 ${remainingText}` }}
            </span>
            <span class="badge">{{ candidate.primary_idc_id }}</span>
          </div>
          <span class="muted">
            观测：{{ formatUtc(candidate.reviewed_at || candidate.updated_at) }} · 过期：{{ formatUtc(expiryRaw) }}
          </span>
        </div>
        <dl class="kv-list" style="margin-top: 12px">
          <div>
            <dt>候选状态</dt>
            <dd>{{ STATUS_TEXT[candidate.status] }}（{{ candidate.status }}）</dd>
          </div>
          <div>
            <dt>复核状态</dt>
            <dd>{{ REVIEW_STATUS_TEXT[candidate.review_status] ?? candidate.review_status }}（{{ candidate.review_status || 'empty' }}）</dd>
          </div>
          <div>
            <dt>主 IDC</dt>
            <dd>{{ candidate.primary_idc_id }}</dd>
          </div>
          <div v-if="candidate.review_run_id">
            <dt>复核运行</dt>
            <dd class="mono">{{ candidate.review_run_id }}</dd>
          </div>
          <div>
            <dt>复核请求 / 完成时间</dt>
            <dd>{{ formatUtc(candidate.review_requested_at) }} / {{ formatUtc(candidate.reviewed_at) }}</dd>
          </div>
          <div>
            <dt>快照摘要</dt>
            <dd class="mono">{{ candidate.snapshot_digest }}</dd>
          </div>
          <div v-if="requestId">
            <dt>请求编号</dt>
            <dd class="mono">{{ requestId }}</dd>
          </div>
        </dl>
      </section>

      <section
        v-if="proxyWarnings.length > 0 || hasProxyUnassociated"
        class="panel"
        data-testid="proxy-warning-panel"
        style="border-color: #e6a23c; background: #fdf6ec"
      >
        <h2 class="panel-title">代理关联提示（不阻断后端确认）</h2>
        <ul>
          <li v-for="proxy in proxyWarnings" :key="`${proxy.host_id}:${proxy.port}`">
            {{ proxy.host_name || proxy.host_id }}:{{ proxy.port }}（{{ proxy.endpoint }}）状态：
            {{ COMPLETENESS_TEXT[proxy.completeness] ?? proxy.completeness }}，后端：{{ proxy.backends && proxy.backends.length ? proxy.backends.join('、') : '未关联' }}。
            代理不明不阻塞后端集群确认，可后续单独关联或解除。
          </li>
          <li v-if="hasProxyUnassociated">检测到未唯一匹配后端的代理，保持未关联，不阻断确认。</li>
        </ul>
      </section>

      <section class="panel" data-testid="review-members">
        <h2 class="panel-title">成员、角色与观测证据</h2>
        <div class="table-wrap">
          <table class="data-table">
            <thead>
              <tr>
                <th>主机</th>
                <th>地址 / 端口</th>
                <th>角色</th>
                <th>引擎 / 版本</th>
                <th>目录</th>
                <th>完整性</th>
                <th>观测</th>
                <th>问题 / 说明</th>
              </tr>
            </thead>
            <tbody>
              <tr v-if="candidate.members.length === 0">
                <td colspan="8" class="muted">没有成员观测</td>
              </tr>
              <tr v-for="member in candidate.members" :key="`${member.host_id}:${member.port}`" :data-testid="`review-member-${member.host_id}-${member.port}`">
                <td>
                  <strong>{{ member.host_name || member.host_id }}</strong>
                  <div class="mono muted">{{ member.host_id }}</div>
                </td>
                <td class="mono">{{ member.endpoint || member.probe_addr || '—' }}:{{ member.port }}</td>
                <td>
                  <span class="badge">{{ ROLE_TEXT[member.role] ?? member.role }}</span>
                </td>
                <td>{{ member.engine }} {{ member.version || '—' }}</td>
                <td class="mono">{{ member.data_dir || '—' }}</td>
                <td>
                  <span class="badge" :class="member.completeness === 'complete' ? 'badge-ok' : 'badge-warn'">
                    {{ COMPLETENESS_TEXT[member.completeness] ?? member.completeness }}
                  </span>
                </td>
                <td>
                  <span class="badge" :class="member.observed ? 'badge-ok' : 'badge-warn'">
                    {{ member.observed ? '已观测' : '未观测' }}
                  </span>
                  <div v-if="member.process_start_time" class="muted" data-testid="review-process-start">
                    进程启动标识：{{ member.process_start_time }}
                  </div>
                </td>
                <td>
                  <ul v-if="member.issues && member.issues.length" style="margin: 0; padding-left: 16px; font-size: 12px">
                    <li v-for="(item, index) in member.issues" :key="index">{{ item }}</li>
                  </ul>
                  <span v-else class="muted">无</span>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </section>

      <section
        v-if="candidate.missing_members && candidate.missing_members.length > 0"
        class="panel"
        data-testid="review-missing"
      >
        <h2 class="panel-title">缺失成员</h2>
        <ul>
          <li v-for="missing in candidate.missing_members" :key="missing">
            <span class="mono">{{ missing }}</span> · 未找到对应成员
          </li>
        </ul>
      </section>

      <section
        v-if="candidate.slot_ranges && candidate.slot_ranges.length > 0"
        class="panel"
        data-testid="review-slots"
      >
        <h2 class="panel-title">Slot 覆盖</h2>
        <p class="mono">{{ candidate.slot_ranges.map((range) => `${range.start}-${range.end}`).join('、') }}</p>
      </section>

      <section
        v-if="candidate.conflicts && candidate.conflicts.length > 0"
        class="panel"
        data-testid="review-conflicts"
      >
        <h2 class="panel-title">冲突与缺口</h2>
        <ul class="stack" style="list-style: none; padding: 0; margin: 0">
          <li
            v-for="(conflict, index) in candidate.conflicts"
            :key="`${conflict.code}-${index}`"
            class="row"
            :data-testid="`review-conflict-${conflict.code}`"
          >
            <span class="badge" :class="conflict.blocking ? 'badge-danger' : 'badge-warn'">
              {{ conflict.blocking ? '阻断' : '提示' }}
            </span>
            <strong>{{ conflict.code }}</strong>
            <span>{{ conflict.message }}</span>
            <span v-if="conflict.detail" class="muted">{{ conflict.detail }}</span>
          </li>
        </ul>
      </section>

      <section v-if="blockers.length > 0" class="panel" data-testid="review-blockers">
        <h2 class="panel-title">阻断确认的原因</h2>
        <ul>
          <li v-for="reason in blockers" :key="reason">{{ reason }}</li>
        </ul>
      </section>

      <ConfirmPanel
        :candidate="candidate"
        :expired="expired"
        :blocked-reasons="blockers"
        :can-confirm="canConfirm"
        @confirmed="onConfirmed"
        @stale-review="onStaleReview"
        @conflict="onConflictReload"
      />
    </template>
  </div>
</template>
