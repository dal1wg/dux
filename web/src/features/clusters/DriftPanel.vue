<script setup lang="ts">
import type { ClusterDifference } from '@/api/schema';
import { formatUtc } from '@/shared/format';
import StateBlock from '@/shared/StateBlock.vue';

defineProps<{
  differences: ClusterDifference[];
  bindingVersion: number;
}>();

const FIELD_TEXT: Record<ClusterDifference['field'], string> = {
  role: '角色',
  version: '版本',
  data_dir: '数据目录',
  node_id: '节点 ID',
  engine: '引擎',
};

type DiffState = 'match' | 'changed' | 'missing';

const DIFF_STATUS_TEXT: Record<DiffState, string> = {
  match: '一致',
  changed: '有差异',
  missing: '观测缺失',
};
const DIFF_STATUS_BADGE: Record<DiffState, string> = {
  match: 'badge-ok',
  changed: 'badge-warn',
  missing: 'badge-danger',
};

function diffState(diff: ClusterDifference): DiffState {
  if (diff.observed === '') return 'missing';
  return diff.confirmed === diff.observed ? 'match' : 'changed';
}

function statusText(diff: ClusterDifference): string {
  return DIFF_STATUS_TEXT[diffState(diff)];
}

function statusBadge(diff: ClusterDifference): string {
  return DIFF_STATUS_BADGE[diffState(diff)];
}

function confirmedText(value: string): string {
  return value === '' ? '（空）' : value;
}

function observedText(diff: ClusterDifference): string {
  if (diff.observed === '') return '观测缺失（保留已确认事实）';
  return diff.observed;
}

function fieldLabel(field: ClusterDifference['field']): string {
  return FIELD_TEXT[field] ?? field;
}
</script>

<template>
  <div data-testid="drift-panel">
    <section class="panel">
      <h2 class="panel-title">配置差异（绑定版本 v{{ bindingVersion }}）</h2>
      <p class="muted">
        对照已确认事实与最新观测；每项保留最近观测时间，失联或缺失不删除已确认值。
      </p>
      <StateBlock
        v-if="differences.length === 0"
        kind="empty"
        compact
        title="暂无差异记录"
        message="当前绑定版本没有可对照的差异项"
      />
      <div v-else class="table-wrap">
        <table class="data-table" data-testid="drift-current-table">
          <thead>
            <tr>
              <th>字段</th>
              <th>实例</th>
              <th>已确认值</th>
              <th>最新观测值</th>
              <th>状态</th>
              <th>最近观测时间（UTC）</th>
            </tr>
          </thead>
          <tbody>
            <tr
              v-for="diff in differences"
              :key="`${diff.instance_id}:${diff.field}`"
              :data-testid="`diff-row-${diff.field}`"
            >
              <td>
                <strong>{{ fieldLabel(diff.field) }}</strong>
                <div class="mono muted">{{ diff.field }}</div>
              </td>
              <td>
                <span class="mono">{{ diff.instance_id }}</span>
                <div class="mono muted">{{ diff.host_id }}</div>
              </td>
              <td class="mono">{{ confirmedText(diff.confirmed) }}</td>
              <td class="mono" :data-testid="`diff-observed-${diff.field}`">{{ observedText(diff) }}</td>
              <td>
                <span class="badge" :class="statusBadge(diff)" :data-testid="`diff-status-${diff.field}`">
                  {{ statusText(diff) }}
                </span>
              </td>
              <td :data-testid="`diff-time-${diff.field}`">{{ formatUtc(diff.observed_at) }}</td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>
  </div>
</template>
