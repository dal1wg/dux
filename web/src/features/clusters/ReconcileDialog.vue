<script setup lang="ts">
import { computed, ref } from 'vue';
import { api } from '@/api';
import type { ClusterInstance, ReconcileRequest, ReconcileResponse } from '@/api/schema';
import { useSubmit } from '@/shared/useSubmit';
import { errorCopy } from '@/shared/errors';
import { useSessionStore } from '@/stores/session';
import ConfirmDialog from '@/shared/ConfirmDialog.vue';

const props = defineProps<{
  instance: ClusterInstance;
}>();

const emit = defineEmits<{
  (e: 'reconciled', response: ReconcileResponse): void;
  (e: 'cancel'): void;
}>();

const decision = ref<'same_instance' | 'replacement'>('same_instance');
const reason = ref('');
const session = useSessionStore();
const permitted = computed(() => session.capabilities.discovery === true && session.can('instance.reconcile'));
const localError = ref('');

const description = computed(
  () =>
    `对隔离实例 ${props.instance.host_name || props.instance.host_id}:${props.instance.port} 进行身份对账（绑定版本 v${props.instance.binding_version}）。` +
    '“同一实例”在核对重启/主从变化证据后恢复原 ID；“确认替换”会退役旧实例并创建新实例 ID，不继承旧授权。',
);

const submitCtrl = useSubmit<
  { instanceId: string; decision: 'same_instance' | 'replacement'; version: number; reason: string },
  ReconcileResponse
>({
  intent: () => ({
    instanceId: props.instance.id,
    decision: decision.value,
    version: props.instance.binding_version,
    reason: reason.value.trim(),
  }),
  execute: (intent, ctx) => {
    const body: ReconcileRequest = {
      decision: intent.decision,
      version: intent.version,
    };
    if (intent.reason) body.reason = intent.reason;
    return api.reconcileInstance(intent.instanceId, body, {
      signal: ctx.signal,
      idempotencyKey: ctx.idempotencyKey,
      timeoutMs: 0,
    });
  },
  onSuccess: (result) => {
    emit('reconciled', result);
  },
});

async function confirm() {
  if (!permitted.value) return;
  localError.value = '';
  if (reason.value.trim().length > 500) {
    localError.value = '对账原因不能超过 500 字符';
    return;
  }
  await submitCtrl.submit();
}
</script>

<template>
  <ConfirmDialog
    :open="true"
    title="实例身份对账"
    :description="description"
    confirmation-hint="对账只修正平台身份绑定，不会停止实例、不会删除文件或历史；结果会记录审计。"
    confirm-text="提交对账复核"
    :busy="submitCtrl.submitting"
    :confirm-disabled="!permitted"
    @confirm="confirm"
    @cancel="emit('cancel')"
  >
    <div class="stack">
      <div class="field">
        <label for="reconcile-decision">对账结论</label>
        <div class="stack" id="reconcile-decision" data-testid="reconcile-decision">
          <label class="row" style="cursor: pointer">
            <input
              v-model="decision"
              type="radio"
              value="same_instance"
              data-testid="reconcile-decision-same_instance"
              :disabled="submitCtrl.submitting"
            />
            <span>同一实例（恢复原实例 ID）</span>
          </label>
          <label class="row" style="cursor: pointer">
            <input
              v-model="decision"
              type="radio"
              value="replacement"
              data-testid="reconcile-decision-replacement"
              :disabled="submitCtrl.submitting"
            />
            <span>确认替换（旧实例退役，创建新实例 ID）</span>
          </label>
        </div>
      </div>
      <div class="field">
        <label for="reconcile-reason">对账原因（可选）</label>
        <textarea
          id="reconcile-reason"
          v-model="reason"
          rows="3"
          maxlength="500"
          data-testid="reconcile-reason"
          placeholder="例如：核对重启证据后确认同一实例"
          :disabled="submitCtrl.submitting"
        ></textarea>
      </div>
      <p class="muted">
        实例 {{ instance.id }} · 主机 {{ instance.host_name || instance.host_id }}:{{ instance.port }} ·
        绑定版本 v{{ instance.binding_version }}
      </p>
      <p v-if="instance.isolation_reason" class="muted">隔离原因：{{ instance.isolation_reason }}</p>
      <p v-if="localError" class="error-text" role="alert" data-testid="reconcile-local-error">{{ localError }}</p>
      <p v-if="submitCtrl.error" class="error-text" role="alert" data-testid="reconcile-error">
        {{ errorCopy(submitCtrl.error) }}
      </p>
      <p v-if="submitCtrl.resultUnknown && submitCtrl.idempotencyKey" class="muted" data-testid="reconcile-key">
        结果未知，已保留原请求键：{{ submitCtrl.idempotencyKey }}
      </p>
    </div>
  </ConfirmDialog>
</template>
