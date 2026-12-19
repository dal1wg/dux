<script setup lang="ts">
import { computed, ref } from 'vue';
import { problemInfo } from '@/api/client';
import { errorCopy, STATE_COPY, type StateKind } from '@/shared/errors';

export type BlockKind = StateKind | 'error' | 'loading';

const props = withDefaults(
  defineProps<{
    kind: BlockKind;
    title?: string;
    message?: string;
    error?: unknown;
    requestId?: string;
    code?: string;
    retryLabel?: string;
    retryable?: boolean;
    compact?: boolean;
  }>(),
  {
    title: '',
    message: '',
    error: undefined,
    requestId: '',
    code: '',
    retryLabel: '重新加载',
    retryable: false,
    compact: false,
  },
);

const emit = defineEmits<{
  (e: 'retry'): void;
}>();

const copied = ref(false);

const resolved = computed(() => {
  if (props.kind === 'error') {
    const copy = props.error ? errorCopy(props.error) : (props.message || '加载失败，请稍后重试');
    const info = problemInfo(props.error);
    return {
      title: props.title || '加载失败',
      hint: props.message || copy,
      requestId: props.requestId || info.requestId,
      code: props.code || info.code,
    };
  }
  if (props.kind === 'loading') {
    return { title: props.title || '加载中', hint: props.message || '正在获取服务端数据…', requestId: props.requestId, code: props.code };
  }
  const copy = STATE_COPY[props.kind];
  return {
    title: props.title || copy.title,
    hint: props.message || copy.hint,
    requestId: props.requestId,
    code: props.code,
  };
});

const showProblem = computed(
  () => props.kind === 'error' || props.kind === 'forbidden' || props.kind === 'unknown' || props.kind === 'partial',
);

const problemText = computed(() => {
  if (props.error) return problemInfo(props.error).text;
  return `请求编号：${resolved.value.requestId || '无'}\n错误码：${resolved.value.code || 'NO_DETAIL'}`;
});

async function copyProblem() {
  try {
    await navigator.clipboard?.writeText(problemText.value);
    copied.value = true;
    setTimeout(() => {
      copied.value = false;
    }, 1500);
  } catch {
    copied.value = false;
  }
}

function retry() {
  emit('retry');
}
</script>

<template>
  <section
    class="state-block"
    :class="[`state-${kind}`, { compact }]"
    :data-testid="`state-${kind}`"
    :data-kind="kind"
    role="status"
    :aria-live="kind === 'loading' ? 'polite' : 'assertive'"
  >
    <h3 class="state-title" data-testid="state-title">{{ resolved.title }}</h3>
    <p class="state-hint" data-testid="state-hint">{{ resolved.hint }}</p>
    <p v-if="resolved.requestId || resolved.code" class="state-meta">
      <span v-if="resolved.code">错误码：{{ resolved.code }}</span>
      <span v-if="resolved.requestId">请求编号：{{ resolved.requestId }}</span>
    </p>
    <div class="state-actions">
      <button
        v-if="kind === 'error' && retryable"
        type="button"
        class="btn"
        data-testid="state-retry"
        @click="retry"
      >
        {{ retryLabel }}
      </button>
      <button
        v-if="showProblem"
        type="button"
        class="btn btn-ghost"
        data-testid="copy-problem"
        @click="copyProblem"
      >
        {{ copied ? '已复制问题信息' : '复制问题信息' }}
      </button>
    </div>
  </section>
</template>

<style scoped>
.state-block {
  border: 1px solid #dcdfe6;
  border-radius: 8px;
  padding: 16px;
  background: #ffffff;
  color: #303133;
}
.state-block.compact {
  padding: 10px 12px;
}
.state-block[data-kind='error'],
.state-block[data-kind='partial'] {
  border-color: #f5c2c0;
  background: #fef2f2;
}
.state-block[data-kind='forbidden'] {
  border-color: #e6a23c;
  background: #fdf6ec;
}
.state-block[data-kind='empty'] {
  background: #fafafa;
}
.state-title {
  margin: 0 0 6px;
  font-size: 15px;
}
.state-hint {
  margin: 0 0 8px;
  color: #606266;
}
.state-meta {
  display: flex;
  gap: 16px;
  flex-wrap: wrap;
  font-size: 12px;
  color: #909399;
  margin: 0 0 8px;
}
.state-actions {
  display: flex;
  gap: 8px;
  flex-wrap: wrap;
}
</style>
