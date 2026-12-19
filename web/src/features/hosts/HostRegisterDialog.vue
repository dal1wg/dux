<script setup lang="ts">
import { computed, ref } from 'vue';
import { api } from '@/api';
import type { Host, HostCreateRequest, IDC } from '@/api/schema';
import { useSubmit } from '@/shared/useSubmit';
import { errorCopy, validationFieldError } from '@/shared/errors';
import ConfirmDialog from '@/shared/ConfirmDialog.vue';

const props = defineProps<{
  idcs: IDC[];
  canSubmit: boolean;
}>();
const emit = defineEmits<{
  (e: 'registered', host: Host): void;
  (e: 'cancel'): void;
}>();

// Never preselect the first IDC: registration is a write operation and the
// operator must explicitly choose the target IDC.
const idcId = ref('');
const name = ref('');
const rackId = ref('');
const mode = ref<HostCreateRequest['mode']>('shared');
const localError = ref('');

const submitCtrl = useSubmit<HostCreateRequest, Host>({
  intent: () => {
    const body: HostCreateRequest = {
      idc_id: idcId.value,
      name: name.value.trim(),
      mode: mode.value,
    };
    const rack = rackId.value.trim();
    if (rack) body.rack_id = rack;
    return body;
  },
  execute: (intent, ctx) => api.registerHost(intent, { signal: ctx.signal, idempotencyKey: ctx.idempotencyKey }),
  onSuccess: (host) => emit('registered', host),
});

const errorText = computed(() => {
  if (localError.value) return localError.value;
  if (!submitCtrl.error) return '';
  const fields = submitCtrl.error.fields;
  const firstField = ['idc_id', 'name', 'rack_id', 'mode'].find((key) => fields[key]);
  if (firstField) return fields[firstField]!;
  return errorCopy(submitCtrl.error);
});

function validate(): boolean {
  localError.value = '';
  if (!idcId.value) {
    localError.value = '请选择 IDC';
    return false;
  }
  if (!name.value.trim()) {
    localError.value = '请填写主机名称';
    return false;
  }
  if (name.value.trim().length > 128) {
    localError.value = '主机名称不能超过 128 个字符';
    return false;
  }
  return true;
}

async function submit() {
  if (!props.canSubmit || !validate()) return;
  await submitCtrl.submit();
}

const fieldError = (field: string) => validationFieldError(submitCtrl.error, field);
</script>

<template>
  <ConfirmDialog
    :open="true"
    title="登记主机"
    description="登记后主机进入待审核状态；创建仅提交 idc_id、rack_id、name 与 mode，证书在主机详情中单独登记。"
    :confirm-text="submitCtrl.resultUnknown && !submitCtrl.requiresReconfirm ? '用原请求键重试' : '登记主机'"
    :busy="submitCtrl.submitting"
    :confirm-disabled="!canSubmit || submitCtrl.submitting || submitCtrl.requiresReconfirm"
    @confirm="submit"
    @cancel="emit('cancel')"
  >
    <div class="stack">
      <div class="field">
        <label for="host-register-idc">IDC</label>
        <select id="host-register-idc" v-model="idcId" data-testid="host-register-idc">
          <option value="" disabled>请选择 IDC</option>
          <option v-for="idc in idcs" :key="idc.id" :value="idc.id">{{ idc.name }}</option>
        </select>
        <span v-if="fieldError('idc_id')" class="error-text">{{ fieldError('idc_id') }}</span>
      </div>
      <div class="field">
        <label for="host-register-name">主机名称</label>
        <input id="host-register-name" v-model="name" type="text" data-testid="host-register-name" />
        <span v-if="fieldError('name')" class="error-text">{{ fieldError('name') }}</span>
      </div>
      <div class="field">
        <label for="host-register-rack-id">机架 ID（rack_id，可空）</label>
        <input id="host-register-rack-id" v-model="rackId" type="text" data-testid="host-register-rack-id" />
        <span v-if="fieldError('rack_id')" class="error-text">{{ fieldError('rack_id') }}</span>
      </div>
      <div class="field">
        <label for="host-register-mode">分配模式（mode）</label>
        <select id="host-register-mode" v-model="mode" data-testid="host-register-mode">
          <option value="shared">shared（共享）</option>
          <option value="exclusive">exclusive（独占）</option>
          <option value="forbidden">forbidden（禁止分配）</option>
        </select>
        <span v-if="fieldError('mode')" class="error-text">{{ fieldError('mode') }}</span>
      </div>
      <p v-if="errorText" class="error-text" role="alert" data-testid="host-register-error">{{ errorText }}</p>
      <p v-if="submitCtrl.resultUnknown && !submitCtrl.requiresReconfirm" class="muted" data-testid="host-register-retry">
        登记结果待确认。保留当前登记信息并用原请求键重试。
      </p>
    </div>
  </ConfirmDialog>
</template>
