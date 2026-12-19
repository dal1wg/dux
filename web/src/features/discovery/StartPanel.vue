<script setup lang="ts">
import { computed } from 'vue';
import { useRouter } from 'vue-router';
import { api } from '@/api';
import type { DiscoveryAcceptedResponse } from '@/api/schema';
import { useSubmit } from '@/shared/useSubmit';
import { errorCopy } from '@/shared/errors';
import StateBlock from '@/shared/StateBlock.vue';

const props = withDefaults(
  defineProps<{
    hostIds: string[];
    title?: string;
    submitLabel?: string;
    emptyMessage?: string;
    canSubmit?: boolean;
  }>(),
  {
    title: '批量发现',
    submitLabel: '开始批量发现',
    emptyMessage: '请先勾选至少一台在线或失联的已授权主机',
    canSubmit: true,
  },
);

const emit = defineEmits<{
  (e: 'created', runId: string): void;
}>();

const router = useRouter();

const uniqueHostIds = computed(() => [...new Set(props.hostIds)].sort());

const submitCtrl = useSubmit<{ host_ids: string[] }, DiscoveryAcceptedResponse>({
  intent: () => ({ host_ids: uniqueHostIds.value }),
  execute: (intent, ctx) =>
    api.createDiscovery(
      { host_ids: intent.host_ids },
      { signal: ctx.signal, idempotencyKey: ctx.idempotencyKey, timeoutMs: 0 },
    ),
  onSuccess: async (result) => {
    emit('created', result.run_id);
    await router.push(`/discoveries/${encodeURIComponent(result.run_id)}`);
  },
});

async function start() {
  if (!props.canSubmit || uniqueHostIds.value.length === 0) return;
  await submitCtrl.submit();
}
</script>

<template>
  <section class="panel" data-testid="start-panel">
    <h2 class="panel-title">{{ title }}</h2>
    <p class="muted" data-testid="start-panel-summary">
      已选择 {{ uniqueHostIds.length }} 台主机{{ uniqueHostIds.length ? `：${uniqueHostIds.join('、')}` : '' }}
    </p>
    <p v-if="!canSubmit" class="error-text" data-testid="start-panel-no-permission">
      当前账号没有提交发现任务的权限。
    </p>
    <p v-else-if="uniqueHostIds.length === 0" class="muted" data-testid="start-panel-empty">
      {{ emptyMessage }}
    </p>
    <div class="inline-actions">
      <button
        type="button"
        class="btn btn-primary"
        data-testid="start-discovery-button"
        :disabled="!canSubmit || uniqueHostIds.length === 0 || submitCtrl.submitting || submitCtrl.requiresReconfirm"
        @click="start"
      >
        {{ submitCtrl.submitting ? '提交中…' : submitLabel }}
      </button>
      <span v-if="submitCtrl.resultUnknown && submitCtrl.idempotencyKey" class="muted" data-testid="start-panel-key">
        结果未知，已保留原请求键：{{ submitCtrl.idempotencyKey }}
      </span>
    </div>

    <StateBlock
      v-if="submitCtrl.error && submitCtrl.error.code !== 'CANCELED'"
      kind="error"
      compact
      :error="submitCtrl.error"
      :message="errorCopy(submitCtrl.error)"
      :retryable="submitCtrl.resultUnknown"
      :retry-label="submitCtrl.resultUnknown ? '使用原请求键重试' : '重试'"
      @retry="start"
    />
    <div v-if="submitCtrl.status === 'conflict'" class="inline-actions" data-testid="start-panel-conflict">
      <button type="button" class="btn" data-testid="start-panel-reconfirm" @click="submitCtrl.reconfirm()">
        已核对最新状态，重新确认
      </button>
    </div>
  </section>
</template>
