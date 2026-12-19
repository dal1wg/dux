<script setup lang="ts">
import { computed, ref } from 'vue';
import { useRouter } from 'vue-router';
import { isApiError } from '@/api/client';
import { useSessionStore } from '@/stores/session';
import { classifyError, errorCopy, validationFieldError } from '@/shared/errors';

const session = useSessionStore();
const router = useRouter();

const currentPassword = ref('');
const newPassword = ref('');
const confirmPassword = ref('');
const submitting = ref(false);
const error = ref<unknown>(null);
const localError = ref('');

async function onSubmit() {
  if (submitting.value) return;
  localError.value = '';
  error.value = null;
  if (!currentPassword.value) {
    localError.value = '请输入当前密码';
    return;
  }
  if (!newPassword.value.trim()) {
    localError.value = '请输入新密码';
    return;
  }
  const byteLength = new TextEncoder().encode(newPassword.value).length;
  if (byteLength < 8) {
    localError.value = '新密码长度至少 8 字节';
    return;
  }
  if (byteLength > 1024) {
    localError.value = '新密码长度不能超过 1024 字节';
    return;
  }
  if (newPassword.value === currentPassword.value) {
    localError.value = '新密码不能与当前密码相同';
    return;
  }
  if (newPassword.value !== confirmPassword.value) {
    localError.value = '两次输入的新密码不一致';
    return;
  }
  submitting.value = true;
  try {
    const current = currentPassword.value;
    const next = newPassword.value;
    // Clear fields before navigation; values are never stored in Pinia, URL or logs.
    currentPassword.value = '';
    newPassword.value = '';
    confirmPassword.value = '';
    await session.changePassword(current, next);
    await router.replace({ name: 'login' });
  } catch (raw) {
    error.value = raw;
    // Never echo password values back into error messages or storage.
    currentPassword.value = '';
    newPassword.value = '';
    confirmPassword.value = '';
  } finally {
    submitting.value = false;
  }
}

const errorText = computed(() => {
  if (localError.value) return localError.value;
  if (!error.value) return '';
  if (isApiError(error.value) && error.value.code === 'INVALID_CURRENT_PASSWORD') return '当前密码不正确';
  if (validationFieldError(error.value, 'current_password') === 'required') return '请输入当前密码';
  if (validationFieldError(error.value, 'new_password')) return '新密码不符合要求，请检查长度与内容';
  if (classifyError(error.value) === 'conflict') {
    return '密码已被其他会话修改，请重新登录';
  }
  return errorCopy(error.value);
});
</script>

<template>
  <div class="login-page" data-testid="change-password-page">
    <div class="panel">
      <h1 class="page-title">修改密码</h1>
      <p class="page-subtitle">首次登录或密码过期时必须先修改密码，修改成功后需重新登录。</p>
      <form class="login-form" data-testid="change-password-form" @submit.prevent="onSubmit">
        <div class="field">
          <label for="current-password">当前密码</label>
          <input
            id="current-password"
            v-model="currentPassword"
            type="password"
            name="current_password"
            autocomplete="current-password"
            data-testid="current-password"
            :disabled="submitting"
          />
        </div>
        <div class="field">
          <label for="new-password">新密码</label>
          <input
            id="new-password"
            v-model="newPassword"
            type="password"
            name="new_password"
            autocomplete="new-password"
            data-testid="new-password"
            :disabled="submitting"
          />
        </div>
        <div class="field">
          <label for="confirm-password">确认新密码</label>
          <input
            id="confirm-password"
            v-model="confirmPassword"
            type="password"
            name="confirm_password"
            autocomplete="new-password"
            data-testid="confirm-password"
            :disabled="submitting"
          />
        </div>
        <p v-if="errorText" class="error-text" role="alert" data-testid="change-password-error">
          {{ errorText }}
        </p>
        <el-button
          type="primary"
          native-type="submit"
          data-testid="change-password-submit"
          :loading="submitting"
          :disabled="submitting"
        >
          修改密码
        </el-button>
      </form>
      <p class="muted" style="margin-top: 12px">
        密码仅用于本次提交，不在浏览器存储、URL 或日志中保留；修改成功后全部会话失效。
      </p>
    </div>
  </div>
</template>

<style scoped>
.login-page {
  max-width: 420px;
  margin: 48px auto;
}
.login-page .field input {
  width: 100%;
}
</style>
