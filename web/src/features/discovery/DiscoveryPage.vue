<script setup lang="ts">
import { computed, ref, watch } from 'vue';
import { RouterLink, useRoute } from 'vue-router';
import { api } from '@/api';
import { ApiError } from '@/api/client';
import { isUuid } from '@/api/validation';
import type { Candidate, Host, TargetResult } from '@/api/schema';
import { errorCopy } from '@/shared/errors';
import { formatUtc } from '@/shared/format';
import { useCursorList } from '@/shared/useCursorList';
import { useSessionStore } from '@/stores/session';
import StateBlock from '@/shared/StateBlock.vue';
import { useRun, isTerminalRunState } from '@/features/runs/useRun';
import RunResults from '@/features/runs/RunResults.vue';
import {
  RUN_STATE_BADGE,
  RUN_STATE_TEXT,
  TARGET_STATE_TEXT,
  errorCategoryText,
} from '@/features/runs/runLabels';
import StartPanel from './StartPanel.vue';

const route = useRoute();
const session = useSessionStore();
const runId = computed(() => String(route.params.id ?? ''));
const reviewCandidateId = computed(() => isUuid(route.query.candidate_id) ? route.query.candidate_id : null);

const scope = computed(() => session.scopeEpoch);
const { run: detail, loading, error, refresh } = useRun(runId, {
  enabled: computed(() => session.authenticated && session.capabilities.discovery === true && session.can('discovery.read')),
  scope,
  waitForDiscoveryFinalization: true,
});
const run = computed(() => detail.value?.run ?? null);
const candidatesReady = computed(() => isTerminalRunState(run.value?.state) && Boolean(run.value?.discovery_finalized_at));

const canDiscover = computed(
  () => session.can('discovery.submit') && session.capabilities.discovery === true,
);
const canReadCandidates = computed(
  () => session.can('candidate.read') && session.capabilities.discovery === true,
);

const candidatesList = useCursorList<Candidate>({
  fetchPage: async (cursor, signal) => {
    if (reviewCandidateId.value) {
      const reviewRunId = runId.value;
      const candidate = await api.getCandidate(reviewCandidateId.value, signal);
      if (candidate.review_run_id !== reviewRunId) {
        throw new ApiError({
          status: 404, code: 'NOT_FOUND', message: '指定候选不属于本次复核运行', requestId: candidate.request_id,
        });
      }
      return { items: [candidate], next_cursor: null, request_id: candidate.request_id };
    }
    const data = await api.listCandidates(
      { run_id: runId.value, cursor, limit: 50 },
      signal,
    );
    return { items: data.items, next_cursor: data.next_cursor, request_id: data.request_id };
  },
  resetKey: () => `${runId.value}:${reviewCandidateId.value ?? ''}`,
  auto: false,
});

const knownHosts = ref<Record<string, Host>>({});
const focusedTargetId = ref('');

async function loadCandidates() {
  if (!canReadCandidates.value || !runId.value) return;
  const currentRunId = runId.value;
  const currentScope = scope.value;
  const currentCandidateId = reviewCandidateId.value;
  await candidatesList.reload({ clear: true });
  const isCurrent = () => canReadCandidates.value && runId.value === currentRunId && scope.value === currentScope &&
    reviewCandidateId.value === currentCandidateId;
  if (isCurrent() && session.can('host.read')) {
    try {
      const data = await api.listHosts({ limit: 200 });
      if (!isCurrent()) return;
      const map: Record<string, Host> = {};
      for (const host of data.items) map[host.id] = host;
      knownHosts.value = map;
    } catch {
      // Missing-member authorization falls back to run targets.
    }
  }
}

watch([runId, scope, canReadCandidates, reviewCandidateId], () => {
  candidatesList.clear();
  focusedTargetId.value = '';
  knownHosts.value = {};
});

watch(
  [candidatesReady, reviewCandidateId, canReadCandidates],
  ([ready, , canRead]) => {
    if (ready && canRead) {
      void loadCandidates();
    }
  },
);

async function refreshAll() {
  const wasReady = candidatesReady.value;
  await refresh();
  if (wasReady && candidatesReady.value && canReadCandidates.value) {
    await loadCandidates();
  }
}

const allTargets = computed<TargetResult[]>(() => detail.value?.target_results ?? []);
const failedTargets = computed(() =>
  allTargets.value.filter((target) => target.state === 'failed' || target.state === 'unknown'),
);
const focusedTarget = computed(
  () => allTargets.value.find((target) => target.target_id === focusedTargetId.value) ?? null,
);

interface RescanHost {
  id: string;
  label: string;
  authorized: boolean;
  reason: string;
}

const rescanHosts = computed<RescanHost[]>(() => {
  const map = new Map<string, RescanHost>();
  const failedIds = new Set<string>();
  for (const target of failedTargets.value) {
    const id = target.target_id;
    if (!id) continue;
    failedIds.add(id);
    map.set(id, {
      id,
      label: knownHosts.value[id]?.name || target.target_id,
      authorized: true,
      reason: target.error_code ? errorCategoryText(target.error_code) : target.outcome || '执行失败',
    });
  }
  for (const candidate of candidatesList.items.value) {
    for (const missing of candidate.missing_members ?? []) {
      if (map.has(missing)) continue;
      const known = knownHosts.value[missing];
      const authorized = Boolean(known) || failedIds.has(missing);
      map.set(missing, {
        id: missing,
        label: known?.name || missing,
        authorized,
        reason: '成员缺失',
      });
    }
  }
  return [...map.values()];
});

const rescanAuthorizedIds = computed(() =>
  rescanHosts.value
    .filter((host) => host.authorized)
    .map((host) => host.id)
    .sort(),
);
const rescanUnauthorized = computed(() => rescanHosts.value.filter((host) => !host.authorized));

function candidateIncomplete(candidate: Candidate): boolean {
  return (
    candidate.missing_members.length > 0 ||
    candidate.members.some(
      (member) => !member.observed || member.completeness !== 'complete',
    )
  );
}

function candidateBlocking(candidate: Candidate): boolean {
  return candidate.conflicts.some((conflict) => conflict.blocking);
}

function candidateExpires(candidate: Candidate): string | null {
  return candidate.expires_at ?? candidate.review_expires_at ?? null;
}

function candidateCanReview(candidate: Candidate): boolean {
  return (
    candidate.status !== 'confirmed' &&
    !candidateIncomplete(candidate) &&
    !candidateBlocking(candidate)
  );
}

function candidateBlockReason(candidate: Candidate): string {
  if (candidate.status === 'confirmed') return '候选已确认';
  if (candidateIncomplete(candidate)) return '部分成员缺少直接观测证据或成员缺失，需补扫，不能确认';
  if (candidateBlocking(candidate)) return '存在阻断性冲突，需处理或重扫，不能确认';
  return '';
}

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

const candidatesErrorKindForbidden = computed(() => {
  const err = candidatesList.error.value;
  return Boolean(err && typeof err === 'object' && 'status' in err && (err as { status: number }).status === 403);
});

function locateTarget(target: TargetResult) {
  focusedTargetId.value = target.target_id;
}

function candidateRefresh() {
  void refreshAll();
}
</script>

<template>
  <div class="page" data-testid="discovery-page">
    <div class="page-header">
      <div>
        <h1 class="page-title">发现结果与候选</h1>
        <p class="page-subtitle mono">运行 {{ runId }}</p>
      </div>
      <div class="inline-actions">
        <RouterLink :to="`/runs/${encodeURIComponent(runId)}`" class="btn" data-testid="discovery-open-run">
          查看运行详情
        </RouterLink>
        <button
          type="button"
          class="btn"
          data-testid="discovery-refresh"
          :disabled="loading"
          @click="refreshAll"
        >
          刷新
        </button>
      </div>
    </div>

    <StateBlock v-if="loading && !run" kind="loading" title="加载发现运行" />
    <StateBlock
      v-else-if="error && !run"
      kind="error"
      :error="error"
      retryable
      @retry="refreshAll"
    />

    <template v-else-if="run">
      <StateBlock v-if="error" kind="error" :error="error" retryable @retry="refreshAll" />
      <section class="panel" data-testid="discovery-run-summary">
        <div class="row">
          <span class="badge" :class="RUN_STATE_BADGE[run.state]" data-testid="discovery-run-state">
            {{ RUN_STATE_TEXT[run.state] }}
          </span>
          <span class="muted">创建：{{ formatUtc(run.created_at) }}</span>
          <span class="muted">更新：{{ formatUtc(run.updated_at) }}</span>
          <span v-if="!isTerminalRunState(run.state)" class="muted">运行中，每 2 秒轮询…</span>
        </div>
        <section v-if="run.state === 'partial'" class="state-block state-partial" data-testid="discovery-partial-banner" style="margin-top: 12px">
          <h3 class="state-title">部分失败</h3>
          <p class="state-hint">
            部分主机未成功，其他目标结果仍有效。可定位失败主机并仅对获准目标补扫。
          </p>
        </section>
        <section
          v-if="run.state === 'needs_review'"
          class="state-block state-partial"
          data-testid="discovery-needs-review-banner"
          style="margin-top: 12px"
        >
          <h3 class="state-title">结果未知，需要现场核验</h3>
          <p class="state-hint">系统不会自动重放，请核验现场状态后另行处置。</p>
        </section>
      </section>

      <section v-if="failedTargets.length > 0" class="panel" data-testid="failed-hosts-panel">
        <h2 class="panel-title">失败主机定位</h2>
        <div class="table-wrap">
          <table class="data-table">
            <thead>
              <tr>
                <th>主机</th>
                <th>结果状态</th>
                <th>失败类别</th>
                <th>说明</th>
                <th>操作</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="target in failedTargets" :key="target.job_id" :data-testid="`failed-host-${target.target_id}`">
                <td>
                  <strong>{{ target.target_id }}</strong>
                  <div class="mono muted">{{ target.target_type }} · {{ target.step_key }}</div>
                </td>
                <td>{{ TARGET_STATE_TEXT[target.state] }}</td>
                <td>{{ errorCategoryText(target.error_code) }}</td>
                <td>{{ target.outcome || '—' }}</td>
                <td>
                  <button
                    type="button"
                    class="btn-link"
                    :data-testid="`locate-target-${target.target_id}`"
                    @click="locateTarget(target)"
                  >
                    定位主机
                  </button>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
        <div v-if="focusedTarget" class="panel" data-testid="focused-target" style="margin-top: 12px">
          <h3 class="panel-title">已定位目标：{{ focusedTarget.target_id }}</h3>
          <dl class="kv-list">
            <div>
              <dt>目标 ID</dt>
              <dd class="mono">{{ focusedTarget.target_id }}</dd>
            </div>
            <div>
              <dt>目标类型</dt>
              <dd>{{ focusedTarget.target_type }}</dd>
            </div>
            <div>
              <dt>状态</dt>
              <dd>{{ TARGET_STATE_TEXT[focusedTarget.state] }}</dd>
            </div>
            <div>
              <dt>失败类别</dt>
              <dd>{{ errorCategoryText(focusedTarget.error_code) }}</dd>
            </div>
            <div>
              <dt>结果</dt>
              <dd>{{ focusedTarget.outcome || '—' }}</dd>
            </div>
          </dl>
        </div>
      </section>

      <RunResults v-if="detail" :detail="detail" />

      <p v-if="isTerminalRunState(run.state) && !candidatesReady" role="status" data-testid="discovery-finalizing">
        运行已结束，候选或复核结果正在生成。
      </p>
      <template v-if="candidatesReady">
        <section v-if="canReadCandidates" class="panel" data-testid="candidates-panel">
          <div class="row" style="justify-content: space-between">
            <h2 class="panel-title" style="margin: 0">候选拓扑</h2>
            <button type="button" class="btn" data-testid="candidates-refresh" @click="candidateRefresh">
              刷新候选
            </button>
          </div>

          <StateBlock
            v-if="candidatesList.loading.value && candidatesList.items.value.length === 0"
            kind="loading"
            compact
          />
          <StateBlock
            v-else-if="candidatesList.error.value && candidatesErrorKindForbidden"
            kind="forbidden"
            title="无权查看候选"
            :message="errorCopy(candidatesList.error.value)"
          />
          <StateBlock
            v-else-if="candidatesList.error.value"
            kind="error"
            compact
            :error="candidatesList.error.value"
            :retryable="true"
            @retry="loadCandidates"
          />
          <StateBlock
            v-else-if="candidatesList.items.value.length === 0"
            kind="empty"
            compact
            title="暂无候选"
            message="本次发现未生成可复核的候选，请查看逐机结果中的失败原因"
          />

          <div v-else class="stack">
            <article
              v-for="candidate in candidatesList.items.value"
              :key="candidate.id"
              class="panel"
              :data-testid="`candidate-${candidate.id}`"
            >
              <div class="row" style="justify-content: space-between">
                <div class="row">
                  <h3 class="panel-title" style="margin: 0">
                    {{ candidate.name_suggest || '未命名候选' }} · {{ ENGINE_TEXT[candidate.engine] ?? candidate.engine }} ·
                    {{ TOPOLOGY_TEXT[candidate.topology] }}
                  </h3>
                  <span class="badge badge-info">版本 v{{ candidate.version }}</span>
                  <span class="badge">{{ candidate.primary_idc_id }}</span>
                  <span class="badge" :class="candidate.status === 'confirmed' ? 'badge-ok' : candidate.status === 'pending_review' ? 'badge-warn' : 'badge-info'">
                    {{ STATUS_TEXT[candidate.status] }}
                  </span>
                  <span class="badge">{{ REVIEW_STATUS_TEXT[candidate.review_status] ?? candidate.review_status }}</span>
                </div>
                <div>
                  <RouterLink
                    v-if="candidate.status === 'confirmed' && candidate.confirmed_cluster_id"
                    :to="`/clusters/${encodeURIComponent(candidate.confirmed_cluster_id)}`"
                    class="btn"
                    :data-testid="`candidate-cluster-link-${candidate.id}`"
                  >
                    查看集群
                  </RouterLink>
                  <RouterLink
                    v-else-if="candidateCanReview(candidate)"
                    :to="`/candidates/${encodeURIComponent(candidate.id)}`"
                    class="btn btn-primary"
                    :data-testid="`candidate-review-link-${candidate.id}`"
                  >
                    复核并确认
                  </RouterLink>
                  <span v-else class="muted" :data-testid="`candidate-blocked-${candidate.id}`">
                    {{ candidateBlockReason(candidate) }}
                  </span>
                </div>
              </div>

              <p class="muted" style="margin-top: 8px">
                观测时间：{{ formatUtc(candidate.reviewed_at || candidate.updated_at) }} ·
                复核有效期至：{{ formatUtc(candidateExpires(candidate)) }} ·
                快照：<span class="mono">{{ candidate.snapshot_digest }}</span>
              </p>

              <h4 style="margin: 12px 0 6px; font-size: 13px">成员与观测证据</h4>
              <div class="table-wrap">
                <table class="data-table" :data-testid="`candidate-members-${candidate.id}`">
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
                    <tr v-for="member in candidate.members" :key="`${member.host_id}:${member.port}`">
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
                      </td>
                      <td>
                        <ul v-if="member.issues && member.issues.length" class="evidence-list">
                          <li v-for="(item, index) in member.issues" :key="index">{{ item }}</li>
                        </ul>
                        <span v-else class="muted">无</span>
                      </td>
                    </tr>
                  </tbody>
                </table>
              </div>

              <div
                v-if="candidate.proxies.length > 0"
                class="panel"
                :data-testid="`candidate-proxies-${candidate.id}`"
                style="margin-top: 12px"
              >
                <h4 style="margin: 0 0 6px; font-size: 13px">代理</h4>
                <ul style="margin: 0; padding-left: 18px">
                  <li v-for="proxy in candidate.proxies" :key="`${proxy.host_id}:${proxy.port}`">
                    {{ proxy.host_name || proxy.host_id }}:{{ proxy.port }} · {{ proxy.engine }} {{ proxy.version || '—' }}
                    <span class="badge" :class="proxy.completeness === 'complete' ? 'badge-ok' : 'badge-warn'">
                      {{ COMPLETENESS_TEXT[proxy.completeness] ?? proxy.completeness }}
                    </span>
                    <span v-if="proxy.backends && proxy.backends.length" class="muted">· 后端 {{ proxy.backends.join('、') }}</span>
                    <span v-else class="muted">· 后端未关联</span>
                  </li>
                </ul>
              </div>

              <div
                v-if="candidate.missing_members && candidate.missing_members.length > 0"
                class="panel"
                data-testid="missing-members-panel"
                style="margin-top: 12px"
              >
                <h4 style="margin: 0 0 6px; font-size: 13px">缺失成员（定位待补扫主机）</h4>
                <ul style="margin: 0; padding-left: 18px">
                  <li
                    v-for="missing in candidate.missing_members"
                    :key="missing"
                    :data-testid="`missing-member-${missing}`"
                  >
                    {{ knownHosts[missing]?.name || missing }}
                    <span class="mono muted">{{ missing }}</span>
                    <span class="muted">· 成员缺失</span>
                    <span class="badge" :class="knownHosts[missing] ? 'badge-info' : 'badge-warn'">
                      {{ knownHosts[missing] ? '可补扫' : '无权重扫' }}
                    </span>
                  </li>
                </ul>
              </div>

              <div
                v-if="candidate.conflicts && candidate.conflicts.length > 0"
                class="stack"
                data-testid="candidate-conflicts"
                style="margin-top: 12px"
              >
                <div
                  v-for="(conflict, index) in candidate.conflicts"
                  :key="`${conflict.code}-${index}`"
                  class="row"
                  :data-testid="`conflict-${conflict.code}`"
                >
                  <span class="badge" :class="conflict.blocking ? 'badge-danger' : 'badge-warn'">
                    {{ conflict.blocking ? '阻断' : '提示' }}
                  </span>
                  <span>{{ conflict.message }}</span>
                  <span class="mono muted">{{ conflict.code }}</span>
                  <span v-if="conflict.detail" class="muted">{{ conflict.detail }}</span>
                </div>
              </div>
            </article>
          </div>

          <div class="pagination-bar">
            <span class="muted">已加载 {{ candidatesList.items.value.length }} 个候选</span>
            <button
              v-if="candidatesList.nextCursor.value"
              type="button"
              class="btn"
              data-testid="candidates-load-more"
              :disabled="candidatesList.loadingMore.value"
              @click="candidatesList.loadMore()"
            >
              {{ candidatesList.loadingMore.value ? '加载中…' : '加载更多候选' }}
            </button>
          </div>
        </section>
        <StateBlock
          v-else
          kind="forbidden"
          title="无权查看候选"
          message="当前账号缺少查看候选拓扑的权限"
        />

        <StartPanel
          v-if="canDiscover && rescanHosts.length > 0"
          :host-ids="rescanAuthorizedIds"
          title="补扫失败或缺失主机"
          submit-label="补扫获准目标"
          empty-message="没有获准补扫的目标主机"
        />
        <p
          v-if="canDiscover && rescanUnauthorized.length > 0"
          class="muted"
          data-testid="rescan-unauthorized"
        >
          无权重扫主机：{{ rescanUnauthorized.map((host) => host.label).join('、') }}
        </p>
      </template>
    </template>
  </div>
</template>

<style scoped>
.evidence-list {
  margin: 0;
  padding-left: 16px;
  font-size: 12px;
}
</style>
