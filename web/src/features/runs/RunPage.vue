<script setup lang="ts">
import { computed } from 'vue';
import { RouterLink, useRoute } from 'vue-router';
import { errorCopy } from '@/shared/errors';
import { formatUtc } from '@/shared/format';
import { useSessionStore } from '@/stores/session';
import StateBlock from '@/shared/StateBlock.vue';
import { useRun, isTerminalRunState } from './useRun';
import {
  RUN_STATE_BADGE,
  RUN_STATE_TEXT,
  errorCategoryText,
  stepTitle,
} from './runLabels';
import RunResults from './RunResults.vue';

const route = useRoute();
const session = useSessionStore();
const runId = computed(() => String(route.params.id ?? ''));

const { run: detail, loading, error, consecutiveFailures, refresh } = useRun(runId, {
  enabled: computed(() => session.authenticated && session.can('run.read')),
  scope: computed(() => session.scopeEpoch),
});

const run = computed(() => detail.value?.run ?? null);
const summary = computed(() => detail.value?.summary ?? null);
const targetResults = computed(() => detail.value?.target_results ?? []);

const isPartial = computed(() => run.value?.state === 'partial');
const isNeedsReview = computed(() => run.value?.state === 'needs_review');

const failedTargets = computed(() =>
  targetResults.value.filter((target) => target.state === 'failed' || target.state === 'unknown'),
);
const unknownTargets = computed(() => failedTargets.value.filter((target) => target.state === 'unknown'));

const looksDiscovery = computed(() => {
  const current = detail.value;
  if (!current) return false;
  return (
    current.steps.some((step) => step.step_key.includes('discover')) ||
    current.target_results.some((target) => target.action_key.includes('discover'))
  );
});

const canOpenDiscovery = computed(
  () => looksDiscovery.value && session.can('discovery.read') && session.capabilities.discovery === true,
);

const showPollNotice = computed(() => Boolean(error.value) && detail.value !== null);
</script>

<template>
  <div class="page" data-testid="run-page">
    <div class="page-header">
      <div>
        <h1 class="page-title">运行详情</h1>
        <p class="page-subtitle mono">{{ runId }}</p>
      </div>
      <div class="inline-actions">
        <RouterLink
          v-if="run && canOpenDiscovery"
          :to="`/discoveries/${encodeURIComponent(run.id)}`"
          class="btn"
          data-testid="run-open-discovery"
        >
          查看发现与候选
        </RouterLink>
        <button
          type="button"
          class="btn"
          data-testid="run-refresh"
          :disabled="loading"
          @click="refresh"
        >
          刷新
        </button>
      </div>
    </div>

    <StateBlock v-if="loading && !detail" kind="loading" title="加载运行状态" />
    <StateBlock
      v-else-if="error && !detail"
      kind="error"
      :error="error"
      :retryable="true"
      retry-label="重新加载"
      @retry="refresh"
    />

    <template v-else-if="detail && run">
      <div v-if="showPollNotice" class="panel" data-testid="run-poll-error" role="alert">
        <p class="error-text">
          状态刷新失败（{{ errorCopy(error) }}），连续失败 {{ consecutiveFailures }} 次，将自动退避重试。
        </p>
      </div>

      <section class="panel" data-testid="run-summary">
        <div class="row" style="justify-content: space-between">
          <div class="row">
            <h2 class="panel-title" style="margin: 0">运行 {{ run.id }}</h2>
            <span
              class="badge"
              :class="RUN_STATE_BADGE[run.state]"
              data-testid="run-state"
            >
              {{ RUN_STATE_TEXT[run.state] }}
            </span>
            <span v-if="run.allowed_partial" class="badge badge-info" data-testid="run-allowed-partial">
              允许部分完成
            </span>
            <span v-if="!isTerminalRunState(run.state)" class="muted" data-testid="run-polling">
              后台每 2 秒轮询中（进入后台暂停）
            </span>
          </div>
          <span class="muted">最近更新：{{ formatUtc(run.updated_at) }}</span>
        </div>
        <dl class="kv-list" style="margin-top: 12px">
          <div>
            <dt>模板</dt>
            <dd class="mono" data-testid="run-template">{{ run.template_id }} v{{ run.template_version }}</dd>
          </div>
          <div>
            <dt>创建人</dt>
            <dd class="mono" data-testid="run-created-by">{{ run.created_by }}</dd>
          </div>
          <div>
            <dt>创建时间（UTC）</dt>
            <dd>{{ formatUtc(run.created_at) }}</dd>
          </div>
          <div>
            <dt>开始时间（UTC）</dt>
            <dd data-testid="run-started-at">{{ formatUtc(run.started_at) }}</dd>
          </div>
          <div>
            <dt>完成时间（UTC）</dt>
            <dd data-testid="run-completed-at">{{ formatUtc(run.completed_at) }}</dd>
          </div>
          <div>
            <dt>截止时间（UTC）</dt>
            <dd data-testid="run-deadline-at">{{ formatUtc(run.deadline_at) }}</dd>
          </div>
          <div v-if="summary">
            <dt>目标汇总</dt>
            <dd data-testid="run-summary-counts">
              共 {{ summary.total }} · 未完成 {{ summary.pending }} · 成功 {{ summary.succeeded }} ·
              失败 {{ summary.failed }} · 未知 {{ summary.unknown }}
            </dd>
          </div>
          <div v-if="detail.request_id">
            <dt>请求编号</dt>
            <dd class="mono" data-testid="run-request-id">{{ detail.request_id }}</dd>
          </div>
        </dl>
      </section>

      <section
        v-if="isPartial"
        class="panel"
        data-testid="run-partial-banner"
        role="status"
      >
        <h2 class="panel-title">部分失败</h2>
        <p>
          有 {{ failedTargets.length }} 个目标未成功（其中 {{ unknownTargets.length }} 个结果未知）。
          独立目标部分失败，其余成功目标不受影响；请按目标查看原因后仅对获准目标补扫。
        </p>
        <ul>
          <li v-for="target in failedTargets" :key="target.job_id">
            {{ target.target_id }}（{{ stepTitle(target.step_key) }}）：
            {{ target.error_code ? errorCategoryText(target.error_code) : target.outcome || '目标未成功' }}
          </li>
        </ul>
      </section>

      <section
        v-if="isNeedsReview"
        class="panel"
        data-testid="needs-review-banner"
        role="alert"
        style="border-color: #e6a23c; background: #fdf6ec"
      >
        <h2 class="panel-title">结果未知，需要现场核验</h2>
        <p>
          执行结果无法确认，系统不会自动重放，也不提供直接重放或重试按钮。请在现场核验实际状态后另行处置。
        </p>
        <p class="muted">请勿重复提交同一操作；如已有新任务，请以服务端状态为准。</p>
        <ul v-if="failedTargets.length">
          <li v-for="target in failedTargets" :key="target.job_id">
            {{ target.target_id }}：结果未知，需核验（{{ target.error_code || target.outcome || 'unknown' }}）
          </li>
        </ul>
      </section>

      <RunResults :detail="detail" />
    </template>
  </div>
</template>
