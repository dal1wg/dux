<script setup lang="ts">
import { computed, ref, watch } from 'vue';
import { api } from '@/api';
import { isApiError } from '@/api/client';
import type { GrantInput, RoleUpdateRequest, RoleView } from '@/api/schema';
import { errorCopy, validationFieldError } from '@/shared/errors';
import ConfirmDialog from '@/shared/ConfirmDialog.vue';

interface GrantRow {
  action: string;
  project_id: string;
  idc_id: string;
  target_id: string;
  expires_at: string;
}

const props = withDefaults(defineProps<{ role: RoleView; canSubmit?: boolean }>(), {
  canSubmit: true,
});
const emit = defineEmits<{
  (e: 'saved'): void;
  (e: 'conflict'): void;
  (e: 'cancel'): void;
}>();

function toRows(role: RoleView): GrantRow[] {
  return (role.grants ?? []).map((grant) => ({
    action: grant.action ?? '',
    project_id: grant.project_id ?? '',
    idc_id: grant.idc_id ?? '',
    target_id: grant.target_id ?? '',
    expires_at: grant.expires_at ?? '',
  }));
}

const roleValue = ref<RoleView['role']>(props.role.role);
const rows = ref<GrantRow[]>(toRows(props.role));
const submitting = ref(false);
const error = ref<unknown>(null);
const localError = ref('');

watch(
  () => [props.role.id, props.role.auth_version].join(':'),
  () => {
    roleValue.value = props.role.role;
    rows.value = toRows(props.role);
    error.value = null;
    localError.value = '';
  },
);

function addGrant() {
  rows.value = [
    ...rows.value,
    { action: '', project_id: '', idc_id: '', target_id: '', expires_at: '' },
  ];
}

function removeGrant(index: number) {
  rows.value = rows.value.filter((_, i) => i !== index);
}

function validate(): boolean {
  localError.value = '';
  for (let i = 0; i < rows.value.length; i += 1) {
    const row = rows.value[i]!;
    if (!row.action.trim()) {
      localError.value = `第 ${i + 1} 个授权的动作不能为空`;
      return false;
    }
    for (const [key, value] of [
      ['project_id', row.project_id],
      ['idc_id', row.idc_id],
      ['target_id', row.target_id],
    ] as const) {
      if (value.length > 64) {
        localError.value = `第 ${i + 1} 个授权的 ${key} 不能超过 64 个字符`;
        return false;
      }
    }
    if (row.expires_at.trim() && Number.isNaN(Date.parse(row.expires_at.trim()))) {
      localError.value = `第 ${i + 1} 个授权的过期时间格式无效`;
      return false;
    }
  }
  return true;
}

function buildBody(): RoleUpdateRequest {
  const grants: GrantInput[] = rows.value.map((row) => {
    const expires = row.expires_at.trim();
    return {
      action: row.action.trim(),
      project_id: row.project_id.trim(),
      idc_id: row.idc_id.trim(),
      target_id: row.target_id.trim(),
      expires_at: expires ? expires : null,
    };
  });
  return { role: roleValue.value, grants };
}

async function save() {
  if (submitting.value || !props.canSubmit) return;
  if (!validate()) return;
  submitting.value = true;
  error.value = null;
  try {
    // Only {role?, grants?} in the JSON body; optimistic concurrency travels in If-Match.
    await api.updateRole(props.role.id, buildBody(), {
      ifMatch: props.role.auth_version,
    });
    emit('saved');
  } catch (raw) {
    error.value = raw;
    if (isApiError(raw) && raw.status === 409) {
      emit('conflict');
    }
  } finally {
    submitting.value = false;
  }
}

const errorText = computed(() => {
  if (localError.value) return localError.value;
  if (!error.value) return '';
  const fieldError =
    validationFieldError(error.value, 'grants') ??
    validationFieldError(error.value, 'role') ??
    validationFieldError(error.value, 'If-Match');
  if (fieldError) return fieldError;
  if (isApiError(error.value) && error.value.status === 409) {
    return '角色授权版本已变化（auth_version 冲突），请重新加载后再编辑';
  }
  return errorCopy(error.value);
});
</script>

<template>
  <ConfirmDialog
    :open="true"
    :title="`编辑角色：${role.username}`"
    description="修改角色或 grants 后将递增 auth_version 并使该账号旧会话失效；提交通过 If-Match 携带当前 auth_version。"
    confirm-text="保存角色"
    :busy="submitting"
    :confirm-disabled="!canSubmit || submitting"
    @confirm="save"
    @cancel="emit('cancel')"
  >
    <div class="stack">
      <div class="field">
        <label for="role-role-select">角色</label>
        <select id="role-role-select" v-model="roleValue" data-testid="role-role-select" :disabled="submitting">
          <option value="admin">admin</option>
          <option value="dba">dba</option>
          <option value="readonly">readonly</option>
        </select>
      </div>

      <div class="row" style="justify-content: space-between">
        <strong style="font-size: 13px">授权范围（grants）</strong>
        <button type="button" class="btn" data-testid="grant-add" :disabled="submitting" @click="addGrant">
          添加授权
        </button>
      </div>

      <p v-if="rows.length === 0" class="muted" data-testid="role-no-grants">保存后该账号无授权范围。</p>
      <div v-for="(row, index) in rows" :key="index" class="panel" :data-testid="`grant-row-${index}`">
        <div class="field">
          <label :for="`grant-action-${index}`">动作（action）</label>
          <input
            :id="`grant-action-${index}`"
            v-model="row.action"
            type="text"
            :data-testid="`grant-action-${index}`"
            :disabled="submitting"
          />
        </div>
        <div class="field">
          <label :for="`grant-project-${index}`">项目 ID（project_id，可空）</label>
          <input
            :id="`grant-project-${index}`"
            v-model="row.project_id"
            type="text"
            :data-testid="`grant-project-${index}`"
            :disabled="submitting"
          />
        </div>
        <div class="field">
          <label :for="`grant-idc-${index}`">IDC ID（idc_id，可空）</label>
          <input
            :id="`grant-idc-${index}`"
            v-model="row.idc_id"
            type="text"
            :data-testid="`grant-idc-${index}`"
            :disabled="submitting"
          />
        </div>
        <div class="field">
          <label :for="`grant-target-${index}`">目标 ID（target_id，可空）</label>
          <input
            :id="`grant-target-${index}`"
            v-model="row.target_id"
            type="text"
            :data-testid="`grant-target-${index}`"
            :disabled="submitting"
          />
        </div>
        <div class="field">
          <label :for="`grant-expires-${index}`">过期时间（expires_at，可空，RFC3339）</label>
          <input
            :id="`grant-expires-${index}`"
            v-model="row.expires_at"
            type="text"
            placeholder="2027-01-01T00:00:00Z"
            :data-testid="`grant-expires-${index}`"
            :disabled="submitting"
          />
        </div>
        <button
          type="button"
          class="btn-link"
          :data-testid="`grant-remove-${index}`"
          :disabled="submitting"
          @click="removeGrant(index)"
        >
          删除该授权
        </button>
      </div>

      <p class="muted" data-testid="role-auth-version-note">
        当前授权版本 auth_version：v{{ role.auth_version }} · If-Match 将携带该版本号
      </p>
      <p v-if="errorText" class="error-text" role="alert" data-testid="role-edit-error">{{ errorText }}</p>
    </div>
  </ConfirmDialog>
</template>
