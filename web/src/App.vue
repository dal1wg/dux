<script setup lang="ts">
import { computed } from 'vue';
import { RouterLink, RouterView, useRoute, useRouter } from 'vue-router';
import { useSessionStore } from '@/stores/session';
import { DISPLAY_TIMEZONE_LABEL } from '@/shared/format';

const session = useSessionStore();
const route = useRoute();
const router = useRouter();

const showShell = computed(() => session.authenticated && route.name !== 'login');
const forcedPasswordChange = computed(() => session.mustChangePassword);

interface MenuItem {
  path: string;
  label: string;
  capability: string;
  visible: () => boolean;
}

const menu = computed<MenuItem[]>(() => {
  if (forcedPasswordChange.value) return [];
  const items: MenuItem[] = [
    {
      path: '/system',
      label: '系统状态',
      capability: 'system',
      visible: () => session.can('system.status.read'),
    },
    {
      path: '/system/access',
      label: '角色与审计',
      capability: 'access',
      visible: () => session.can('roles.read') || session.can('audit.read'),
    },
    {
      path: '/hosts',
      label: 'IDC 与主机',
      capability: 'hosts',
      visible: () => session.can('host.read'),
    },
    {
      path: '/clusters',
      label: '集群资产',
      capability: 'clusters',
      visible: () => session.can('cluster.read'),
    },
  ];
  return items.filter((item) => {
    // Feature switch and action permission are independent gates.
    const cap = session.capabilities[item.capability];
    return cap === true && item.visible();
  });
});

function onScopeChange(event: Event) {
  const index = Number((event.target as HTMLSelectElement).value);
  session.switchScope(index);
  // Keep non-sensitive scope filters in the URL; pages re-read on change.
  const scope = session.currentScope;
  if (scope) {
    const query: Record<string, string> = {};
    for (const [key, value] of Object.entries(route.query)) {
      if (typeof value === 'string') query[key] = value;
    }
    if (scope.project_id) query.project_id = scope.project_id;
    else delete query.project_id;
    if (scope.idc_id) query.idc_id = scope.idc_id;
    else delete query.idc_id;
    void router.replace({ path: route.path, query });
  }
}

async function logout() {
  await session.logout();
}
</script>

<template>
  <div class="app-shell">
    <header v-if="showShell" class="app-header">
      <h1 class="app-title">Redis / Valkey 物理机管理平台</h1>
      <nav v-if="!forcedPasswordChange" class="app-nav" aria-label="主导航" data-testid="main-nav">
        <RouterLink v-for="item in menu" :key="item.path" :to="item.path">{{ item.label }}</RouterLink>
      </nav>
      <div class="app-user">
        <template v-if="!forcedPasswordChange">
          <span data-testid="current-user">
            {{ session.user?.username }}（{{ session.user?.role }}）
          </span>
          <label v-if="session.scopes.length > 0" class="app-scope">
            <span>范围</span>
            <select
              aria-label="当前范围"
              data-testid="scope-select"
              :value="session.scopeIndex"
              @change="onScopeChange"
            >
              <option v-for="(scope, index) in session.scopes" :key="index" :value="index">
                {{ scope.project_id || '全部项目' }} · {{ scope.idc_id || '全部 IDC' }}
              </option>
            </select>
          </label>
        </template>
        <button type="button" class="btn" data-testid="logout-button" @click="logout">注销</button>
      </div>
    </header>
    <main class="app-main">
      <RouterView v-if="session.authenticated || route.name === 'login'" />
    </main>
    <footer v-if="showShell && !forcedPasswordChange" class="app-footer">
      <span data-testid="timezone-label">{{ DISPLAY_TIMEZONE_LABEL }}</span>
      <span>当前范围：{{ session.scopeLabel }}</span>
    </footer>
  </div>
</template>
