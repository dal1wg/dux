<script setup lang="ts">
import { computed } from 'vue';
import type { RunDetail, StepRun, TargetResult } from '@/api/schema';
import { formatUtc } from '@/shared/format';
import {
  STEP_STATE_BADGE,
  STEP_STATE_TEXT,
  TARGET_STATE_BADGE,
  TARGET_STATE_TEXT,
  errorCategoryText,
  stepTitle,
  targetTypeText,
} from './runLabels';

const props = defineProps<{
  detail: RunDetail;
}>();

const orderedSteps = computed<StepRun[]>(() =>
  [...props.detail.steps].sort((a, b) => a.position - b.position),
);

function resultsForStep(stepKey: string): TargetResult[] {
  return props.detail.target_results.filter((target) => target.step_key === stepKey);
}

const SENSITIVE_KEY = /(password|passwd|secret|token|private[_-]?key|process_args|requirepass|raw_config)/i;

function sanitizeResult(value: unknown, depth = 0): unknown {
  if (depth > 8) return '[truncated]';
  if (Array.isArray(value)) return value.map((item) => sanitizeResult(item, depth + 1));
  if (value && typeof value === 'object') {
    const out: Record<string, unknown> = {};
    for (const [key, item] of Object.entries(value as Record<string, unknown>)) {
      if (SENSITIVE_KEY.test(key)) continue;
      out[key] = sanitizeResult(item, depth + 1);
    }
    return out;
  }
  if (typeof value === 'string') {
    if (/--requirepass|AUTH\s+\S+|password=/i.test(value)) return '[redacted]';
    return value.length > 2000 ? `${value.slice(0, 2000)}…` : value;
  }
  return value;
}

function resultJson(result: unknown): string {
  if (result === undefined || result === null) return '';
  try {
    return JSON.stringify(sanitizeResult(result), null, 2);
  } catch {
    return '';
  }
}
</script>

<template>
  <div class="stack" data-testid="run-results">
    <section class="panel" data-testid="run-target-summary">
      <h2 class="panel-title">目标结果汇总</h2>
      <dl class="kv-list">
        <div>
          <dt>总数</dt>
          <dd data-testid="summary-total">{{ detail.summary.total }}</dd>
        </div>
        <div>
          <dt>未完成</dt>
          <dd data-testid="summary-pending">{{ detail.summary.pending }}</dd>
        </div>
        <div>
          <dt>成功</dt>
          <dd data-testid="summary-succeeded">{{ detail.summary.succeeded }}</dd>
        </div>
        <div>
          <dt>失败</dt>
          <dd data-testid="summary-failed">{{ detail.summary.failed }}</dd>
        </div>
        <div>
          <dt>结果未知</dt>
          <dd data-testid="summary-unknown">{{ detail.summary.unknown }}</dd>
        </div>
      </dl>
      <p class="muted" data-testid="summary-scope-note">汇总仅统计当前账号可见的目标结果。</p>
    </section>

    <section
      v-for="step in orderedSteps"
      :key="step.id"
      class="panel"
      :data-testid="`run-step-${step.step_key}`"
    >
      <div class="row" style="justify-content: space-between">
        <div class="row">
          <h2 class="panel-title" style="margin: 0">{{ stepTitle(step.step_key) }}</h2>
          <span class="mono muted">{{ step.step_key }}</span>
          <span class="muted">第 {{ step.attempt }} 次尝试</span>
        </div>
        <span class="badge" :class="STEP_STATE_BADGE[step.state]">
          {{ STEP_STATE_TEXT[step.state] }}
        </span>
      </div>
      <p class="muted" style="margin-top: 6px">
        开始：{{ formatUtc(step.started_at) }} · 结束：{{ formatUtc(step.completed_at) }}
      </p>
      <div v-if="resultsForStep(step.step_key).length === 0" class="muted" style="margin-top: 8px">
        该步骤暂无逐目标结果
      </div>
      <div v-else class="table-wrap" style="margin-top: 8px">
        <table class="data-table" data-testid="target-results-table">
          <thead>
            <tr>
              <th>目标</th>
              <th>动作</th>
              <th>结果状态</th>
              <th>结果/错误</th>
              <th>受限结果内容</th>
              <th>尝试</th>
              <th>时间（UTC）</th>
            </tr>
          </thead>
          <tbody>
            <tr
              v-for="target in resultsForStep(step.step_key)"
              :key="`${target.step_key}:${target.job_id}`"
              :data-testid="`target-result-${target.target_id}`"
              :data-job-id="target.job_id"
            >
              <td>
                <strong>{{ targetTypeText(target.target_type) }}</strong>
                <div class="mono muted">{{ target.target_id }}</div>
              </td>
              <td class="mono">{{ target.action_key }}</td>
              <td>
                <span
                  class="badge"
                  :class="TARGET_STATE_BADGE[target.state]"
                  :data-testid="`target-state-${target.target_id}`"
                >
                  {{ TARGET_STATE_TEXT[target.state] }}
                </span>
              </td>
              <td>
                <div v-if="target.outcome" data-testid="target-outcome">{{ target.outcome }}</div>
                <div v-if="target.error_code" class="error-text" data-testid="target-error-code">
                  {{ errorCategoryText(target.error_code) }}（{{ target.error_code }}）
                </div>
                <div v-if="target.result_id" class="mono muted">结果 {{ target.result_id }}</div>
                <span v-if="!target.outcome && !target.error_code && !target.result_id" class="muted">—</span>
              </td>
              <td>
                <pre v-if="resultJson(target.result)" class="result-json" data-testid="target-result-json">{{
                  resultJson(target.result)
                }}</pre>
                <span v-else class="muted">无</span>
                <div v-if="target.evidence_digest" class="mono muted" style="word-break: break-all">
                  证据摘要 {{ target.evidence_digest }}
                </div>
              </td>
              <td>{{ target.attempt }}</td>
              <td>
                <div v-if="target.dispatched_at">派发：{{ formatUtc(target.dispatched_at) }}</div>
                <div v-if="target.completed_at">完成：{{ formatUtc(target.completed_at) }}</div>
                <span v-if="!target.dispatched_at && !target.completed_at" class="muted">—</span>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>
    <div v-if="orderedSteps.length === 0" class="muted">运行尚未生成步骤。</div>
  </div>
</template>

<style scoped>
.result-json {
  margin: 0;
  max-width: 360px;
  max-height: 160px;
  overflow: auto;
  white-space: pre-wrap;
  word-break: break-word;
  font-size: 12px;
  background: #fafafa;
  padding: 6px;
  border-radius: 4px;
}
</style>
