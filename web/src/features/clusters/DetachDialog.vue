<script setup lang="ts">
import { computed, ref } from 'vue';
import { api } from '@/api';
import type { ApiError } from '@/api/client';
import type {
  ClusterDetachResponse,
  DetachRequest,
  ProxyGroupDetachResponse,
} from '@/api/schema';
import { useSubmit } from '@/shared/useSubmit';
import { errorCopy } from '@/shared/errors';
import ConfirmDialog from '@/shared/ConfirmDialog.vue';

type DetachResult = ClusterDetachResponse | ProxyGroupDetachResponse;

const props = defineProps<{
  clusterId: string;
  clusterName: string;
  bindingVersion?: number;
  scope: 'cluster' | 'proxy';
  proxyId?: string;
  proxyLabel?: string;
}>();

const emit = defineEmits<{
  (e: 'detached', response: DetachResult): void;
  (e: 'cancel'): void;
  (e: 'isolated', error: ApiError): void;
}>();

const reason = ref('');
const localError = ref('');

const title = computed(() =>
  props.scope === 'proxy' ? '解除代理关联' : '解除集群平台关联',
);

const description = computed(() => {
  if (props.scope === 'proxy') {
    return `确认解除代理组 ${props.proxyLabel ?? ''} 与集群 ${props.clusterName} 的平台关联？仅解除该代理组与集群的绑定，不会停止代理或后端实例，不会删除文件或历史。`;
  }
  return `确认解除集群 ${props.clusterName} 的平台关联？仅解除平台内的逻辑关联，不会停止实例、不会删除文件或历史，也不会向被管实例发送任何变更指令。`;
});

const submitCtrl = useSubmit<
  { reason: string; scope: 'cluster' | 'proxy'; proxyId?: string },
  DetachResult
>({
  intent: () => ({
    reason: reason.value.trim(),
    scope: props.scope,
    proxyId: props.scope === 'proxy' ? props.proxyId : undefined,
  }),
  execute: (intent, ctx) => {
    const body: DetachRequest = { reason: intent.reason };
    if (intent.scope === 'proxy') {
      if (!intent.proxyId) {
        return Promise.reject(new Error('缺少代理组 ID'));
      }
      return api.detachProxyGroup(intent.proxyId, body, {
        signal: ctx.signal,
        idempotencyKey: ctx.idempotencyKey,
        timeoutMs: 0,
      });
    }
    return api.detachCluster(props.clusterId, body, {
      signal: ctx.signal,
      idempotencyKey: ctx.idempotencyKey,
      timeoutMs: 0,
    });
  },
  onSuccess: (result) => {
    emit('detached', result);
  },
  onConflict: (failure) => {
    if (failure.code === 'INSTANCE_ISOLATED') emit('isolated', failure);
  },
});

async function confirm() {
  localError.value = '';
  if (!reason.value.trim()) {
    localError.value = '请填写解除关联的原因';
    return;
  }
  if (reason.value.trim().length > 255) {
    localError.value = '解除原因不能超过 255 字符';
    return;
  }
  if (submitCtrl.requiresReconfirm) return;
  if (props.scope === 'proxy' && !props.proxyId) {
    localError.value = '缺少代理组标识';
    return;
  }
  await submitCtrl.submit();
}
</script>

<template>
  <ConfirmDialog
    :open="true"
    :title="title"
    :description="description"
    confirmation-hint="该操作只修改平台记录：不会停机、不会删除文件或历史；解除后可由有权限人员重新复核确认。"
    :confirm-text="submitCtrl.resultUnknown && !submitCtrl.requiresReconfirm ? '用原请求键重试' : '确认解除关联'"
    :danger="true"
    :busy="submitCtrl.submitting"
    :confirm-disabled="submitCtrl.requiresReconfirm"
    @confirm="confirm"
    @cancel="emit('cancel')"
  >
    <div class="stack">
      <div class="field">
        <label for="detach-reason">解除原因</label>
        <textarea
          id="detach-reason"
          v-model="reason"
          rows="3"
          maxlength="255"
          data-testid="detach-reason"
          placeholder="例如：归属调整，需要重新确认绑定"
          :disabled="submitCtrl.submitting"
        ></textarea>
      </div>
      <p class="muted">
        <template v-if="bindingVersion !== undefined">绑定版本 v{{ bindingVersion }} · </template>
        作用域：{{ scope === 'proxy' ? '代理组' : '集群' }}
      </p>
      <p v-if="localError" class="error-text" role="alert" data-testid="detach-local-error">{{ localError }}</p>
      <p v-if="submitCtrl.error" class="error-text" role="alert" data-testid="detach-error">
        {{ errorCopy(submitCtrl.error) }}
      </p>
      <p v-if="submitCtrl.requiresReconfirm" class="muted">关闭对话框，刷新资产并核对后再操作。</p>
      <p v-else-if="submitCtrl.resultUnknown && submitCtrl.idempotencyKey" class="muted" data-testid="detach-key">
        结果未知，已保留原请求键：{{ submitCtrl.idempotencyKey }}
      </p>
    </div>
  </ConfirmDialog>
</template>
