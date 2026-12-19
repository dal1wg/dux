<script setup lang="ts">
import { ref } from 'vue';
import { useRoute, useRouter } from 'vue-router';
import { useSessionStore } from '@/stores/session';
import { isSameOriginPath } from '@/shared/format';
import { classifyError, errorCopy } from '@/shared/errors';

const session = useSessionStore();
const route = useRoute();
const router = useRouter();

const username = ref('');
const password = ref('');
const submitting = ref(false);
const error = ref<unknown>(null);
const localError = ref('');

async function onSubmit() {
  if (submitting.value) return;
  localError.value = '';
  if (!username.value.trim() || !password.value) {
    localError.value = '请输入用户名和密码';
    return;
  }
  submitting.value = true;
  error.value = null;
  try {
    await session.login(username.value.trim(), password.value);
    password.value = '';
    if (session.mustChangePassword) {
      await router.replace({ name: 'change-password' });
      return;
    }
    const redirect = typeof route.query.redirect === 'string' ? route.query.redirect : '';
    const target = isSameOriginPath(redirect) && !redirect.startsWith('/login') ? redirect : '/';
    await router.replace(target);
  } catch (raw) {
    error.value = raw;
    password.value = '';
  } finally {
    submitting.value = false;
  }
}

function errorText(): string {
  if (localError.value) return localError.value;
  if (!error.value) return '';
  const kind = classifyError(error.value);
  if (kind === 'unauthorized') return '用户名或密码错误，或会话已失效';
  return errorCopy(error.value);
}

function hasNotification(): boolean {
  return Boolean(localError.value || error.value);
}
</script>

<template>
  <div class="login-page">
    <div class="panel">
      <h1 class="page-title">登录控制台</h1>
      <p class="page-subtitle">Redis / Valkey 物理机管理平台</p>
      <p v-if="session.loginNotice" class="success-text" role="status" data-testid="login-notice">
        {{ session.loginNotice }}
      </p>
      <div v-if="session.logoutPending" data-testid="logout-pending">
        <p v-if="session.logoutBusy" role="status">本地会话已锁定，正在确认服务端注销。</p>
        <template v-if="!session.logoutBusy">
          <p role="alert" data-testid="logout-warning">本地会话已锁定。未能确认服务端注销，请重试。</p>
          <button type="button" class="btn" data-testid="logout-retry" @click="session.logout()">重试注销</button>
        </template>
      </div>
      <form v-else class="login-form" data-testid="login-form" @submit.prevent="onSubmit">
        <div class="field">
          <label for="login-username">用户名</label>
          <input
            id="login-username"
            v-model="username"
            type="text"
            name="username"
            autocomplete="username"
            data-testid="login-username"
            :disabled="submitting"
          />
        </div>
        <div class="field">
          <label for="login-password">密码</label>
          <input
            id="login-password"
            v-model="password"
            type="password"
            name="password"
            autocomplete="current-password"
            data-testid="login-password"
            :disabled="submitting"
          />
        </div>
        <p v-if="hasNotification()" class="error-text" role="alert" data-testid="login-error">
          {{ errorText() }}
        </p>
        <el-button
          type="primary"
          native-type="submit"
          data-testid="login-submit"
          :loading="submitting"
          :disabled="submitting"
        >
          登录
        </el-button>
      </form>
      <p class="muted" style="margin-top: 12px">
        登录后按账号授权范围与功能开关加载可用页面；凭证仅用于本次登录，不写入浏览器存储。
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
