import { computed, ref } from 'vue';
import { defineStore } from 'pinia';
import { api } from '@/api';
import { abortScopeRequests, configureClient, isApiError } from '@/api/client';
import type { Grant, SessionView, User } from '@/api/schema';
import { clearScopedCaches } from '@/shared/scopeCache';

export const V1A_CAPABILITIES: Record<string, boolean> = {
  system: true,
  access: true,
  hosts: true,
  discovery: false,
  runs: true,
  clusters: true,
};

export type SessionEndReason = 'logout' | 'unauthorized' | 'password_changed';
const LOGOUT_PENDING_KEY = 'dux.logout-pending';

export interface ScopeOption {
  project_id: string;
  idc_id: string;
}

function defaults(): Record<string, boolean> {
  return { ...V1A_CAPABILITIES };
}

function logoutMarker(): boolean {
  try {
    return localStorage.getItem(LOGOUT_PENDING_KEY) === '1';
  } catch {
    return false;
  }
}

function setLogoutMarker(pending: boolean) {
  try {
    if (pending) localStorage.setItem(LOGOUT_PENDING_KEY, '1');
    else localStorage.removeItem(LOGOUT_PENDING_KEY);
  } catch {
    return;
  }
}

function scopeSignatureOf(option: Pick<ScopeOption, 'project_id' | 'idc_id'>): string {
  return `${option.project_id || 'global'}|${option.idc_id || 'all'}`;
}

function deriveScopes(grants: Grant[]): ScopeOption[] {
  const seen = new Set<string>();
  const out: ScopeOption[] = [];
  for (const grant of grants) {
    const option: ScopeOption = {
      project_id: grant.project_id ?? '',
      idc_id: grant.idc_id ?? '',
    };
    const sig = scopeSignatureOf(option);
    if (!seen.has(sig)) {
      seen.add(sig);
      out.push(option);
    }
  }
  // No scopes (e.g. cleared session) yields an empty list, not a synthetic scope.
  return out;
}

export const useSessionStore = defineStore('session', () => {
  const user = ref<User | null>(null);
  const actions = ref<string[]>([]);
  const grants = ref<Grant[]>([]);
  const scopes = computed<ScopeOption[]>(() => deriveScopes(grants.value));
  const csrfToken = ref('');
  const scopeIndex = ref(0);
  const scopeEpoch = ref(0);
  const capabilities = ref<Record<string, boolean>>(defaults());
  const passwordChangeRequired = ref(false);
  const loginNotice = ref('');
  const logoutPending = ref(logoutMarker());
  const logoutBusy = ref(false);
  let logoutCsrf = '';

  let sessionEndHandler: ((reason: SessionEndReason) => void) | null = null;
  let capabilitiesHandler: ((caps: Record<string, boolean>) => void) | null = null;
  let passwordRequiredHandler: (() => void) | null = null;
  let restorePromise: Promise<boolean> | null = null;

  const authenticated = computed(() => user.value !== null);
  const mustChangePassword = computed(
    () => user.value?.must_change_password === true || passwordChangeRequired.value,
  );

  const currentScope = computed<ScopeOption | null>(() => scopes.value[scopeIndex.value] ?? null);

  const scopeKey = computed(() => {
    const scope = currentScope.value;
    if (!scope) return '';
    return scopeSignatureOf(scope);
  });

  const scopeLabel = computed(() => {
    const scope = currentScope.value;
    if (!scope) return '未选择范围';
    const project = scope.project_id ? `项目 ${scope.project_id}` : '全部项目';
    const idc = scope.idc_id ? `IDC ${scope.idc_id}` : '全部 IDC';
    return `${project} · ${idc}`;
  });

  /** All non-empty IDC IDs present in active grants. Empty means no IDC restriction. */
  const allIdcIds = computed<string[]>(() => {
    const ids = grants.value
      .map((grant) => grant.idc_id)
      .filter((id): id is string => typeof id === 'string' && id.length > 0);
    return [...new Set(ids)];
  });

  /** IDC IDs visible under the currently selected scope. */
  const currentIdcIds = computed<string[]>(() => {
    const scope = currentScope.value;
    if (!scope) return [...allIdcIds.value];
    if (scope.idc_id) return [scope.idc_id];
    return [];
  });

  function bindSessionEndHandler(handler: (reason: SessionEndReason) => void) {
    sessionEndHandler = handler;
  }

  function bindCapabilitiesHandler(handler: (caps: Record<string, boolean>) => void) {
    capabilitiesHandler = handler;
    capabilitiesHandler(capabilities.value);
  }

  function bindPasswordRequiredHandler(handler: () => void) {
    passwordRequiredHandler = handler;
  }

  /** Server is the sole source of authorization; menu visibility never grants access. */
  function can(action: string): boolean {
    return actions.value.includes(action);
  }

  function notifyCapabilities() {
    capabilitiesHandler?.({ ...capabilities.value });
  }

  function disableDiscovery() {
    if (!capabilities.value.discovery) return;
    capabilities.value = { ...capabilities.value, discovery: false };
    clearScope();
    notifyCapabilities();
  }

  /** Abort in-flight requests and clear all feature caches before changing scope/session. */
  function clearScope(): void {
    abortScopeRequests();
    clearScopedCaches();
    scopeEpoch.value += 1;
  }

  function applySessionData(data: SessionView, options: { preserveScope?: boolean } = {}) {
    const previousSignature = lastScopeSignature;
    if (user.value !== null && user.value.id !== data.user.id) {
      // Different account must never inherit the previous project's view/caches.
      clearScope();
    }
    user.value = { ...data.user };
    actions.value = [...data.actions];
    grants.value = (data.scopes ?? []).map((grant) => ({
      ...grant,
      project_id: grant.project_id ?? '',
      idc_id: grant.idc_id ?? '',
      target_id: grant.target_id ?? '',
      expires_at: grant.expires_at ?? null,
    }));
    csrfToken.value = data.csrf_token;
    passwordChangeRequired.value = false;
    if (!options.preserveScope || !previousSignature) {
      scopeIndex.value = 0;
    } else {
      const matched = scopes.value.findIndex((scope) => scopeSignatureOf(scope) === previousSignature);
      scopeIndex.value = matched >= 0 ? matched : 0;
    }
    const discovery = data.features?.discovery === true;
    if (capabilities.value.discovery && !discovery) clearScope();
    capabilities.value = { ...defaults(), discovery };
    if (!mustChangePassword.value) notifyCapabilities();
  }

  let lastScopeSignature = '';
  function rememberScope() {
    lastScopeSignature = currentScope.value ? scopeSignatureOf(currentScope.value) : '';
  }

  async function login(username: string, password: string): Promise<SessionView> {
    if (logoutPending.value || logoutMarker()) throw new Error('请先完成注销');
    const data = await api.login(username, password);
    clearScope();
    loginNotice.value = '';
    applySessionData(data);
    rememberScope();
    return data;
  }

  async function restore(): Promise<boolean> {
    if (logoutPending.value || logoutMarker()) {
      logoutPending.value = true;
      return false;
    }
    if (restorePromise) return restorePromise;
    restorePromise = (async () => {
      try {
        const data = await api.getMe();
        if (logoutPending.value || logoutMarker()) return false;
        clearScope();
        applySessionData(data, { preserveScope: false });
        rememberScope();
        return true;
      } catch {
        return false;
      } finally {
        restorePromise = null;
      }
    })();
    return restorePromise;
  }

  async function refreshIdentity(): Promise<boolean> {
    try {
      const data = await api.getMe();
      if (logoutPending.value || logoutMarker()) return false;
      applySessionData(data, { preserveScope: true });
      rememberScope();
      return true;
    } catch {
      return false;
    }
  }

  function switchScope(index: number): void {
    if (index < 0 || index >= scopes.value.length) return;
    if (index === scopeIndex.value) return;
    clearScope();
    scopeIndex.value = index;
    rememberScope();
  }

  function switchScopeByKey(key: string): void {
    const index = scopes.value.findIndex((scope) => scopeSignatureOf(scope) === key);
    if (index >= 0) switchScope(index);
  }

  function resetSessionState() {
    clearScope();
    lastScopeSignature = '';
    user.value = null;
    actions.value = [];
    grants.value = [];
    csrfToken.value = '';
    scopeIndex.value = 0;
    capabilities.value = defaults();
    passwordChangeRequired.value = false;
  }

  function handleSessionEnd(reason: SessionEndReason) {
    resetSessionState();
    // Let the bound router capture the current route before feature routes are removed.
    sessionEndHandler?.(reason);
    // Session ended: remove all feature routes until the next authenticated feature load.
    capabilitiesHandler?.({});
  }

  function markPasswordChangeRequired() {
    passwordChangeRequired.value = true;
    passwordRequiredHandler?.();
  }

  async function changePassword(currentPassword: string, newPassword: string): Promise<void> {
    await api.changePassword(currentPassword, newPassword);
    loginNotice.value = '密码已修改，请使用新密码重新登录。';
    // All sessions are revoked by the backend; clear local state and return to login.
    handleSessionEnd('password_changed');
  }

  function completePasswordChange() {
    loginNotice.value = '密码已修改，请使用新密码重新登录。';
    handleSessionEnd('password_changed');
  }

  async function handleScopeRevoked(): Promise<void> {
    clearScope();
    const ok = await refreshIdentity();
    if (!ok) {
      handleSessionEnd('unauthorized');
    }
  }

  async function logout(): Promise<void> {
    if (logoutBusy.value) return;
    if (!logoutPending.value) {
      logoutCsrf = csrfToken.value;
      logoutPending.value = true;
      setLogoutMarker(true);
      loginNotice.value = '';
      handleSessionEnd('logout');
    }
    logoutBusy.value = true;
    try {
      const token = logoutCsrf || (await api.getMe(undefined, 5000)).csrf_token;
      const result = await api.logout(token);
      if (result.revoked !== true) return;
    } catch (error) {
      if (!isApiError(error) || error.status !== 401) {
        if (isApiError(error) && error.status === 403) logoutCsrf = '';
        return;
      }
    } finally {
      logoutBusy.value = false;
    }
    logoutCsrf = '';
    logoutPending.value = false;
    setLogoutMarker(false);
  }

  function homePath(): string {
    if (!user.value) return '/login';
    if (mustChangePassword.value) return '/change-password';
    if (can('system.status.read')) return '/system';
    if (can('host.read')) return '/hosts';
    if (can('cluster.read')) return '/clusters';
    return '/forbidden';
  }

  function scopeIdcIds(): string[] {
    const scope = currentScope.value;
    if (!scope) return [];
    return scope.idc_id ? [scope.idc_id] : [];
  }

  // Client hooks: CSRF from current session; 401 ends session; explicit revocations refresh identity.
  configureClient({
    getCsrfToken: () => csrfToken.value || undefined,
    onUnauthorized: () => {
      handleSessionEnd('unauthorized');
    },
    onScopeRevoked: () => {
      void handleScopeRevoked();
    },
    onPasswordChangeRequired: () => {
      markPasswordChangeRequired();
    },
    onDiscoveryDisabled: disableDiscovery,
  });

  return {
    user,
    actions,
    grants,
    scopes,
    csrfToken,
    scopeIndex,
    scopeEpoch,
    scopeKey,
    scopeLabel,
    currentScope,
    currentIdcIds,
    allIdcIds,
    capabilities,
    logoutPending,
    logoutBusy,
    passwordChangeRequired,
    mustChangePassword,
    loginNotice,
    authenticated,
    can,
    clearScope,
    login,
    restore,
    refreshIdentity,
    switchScope,
    switchScopeByKey,
    logout,
    handleSessionEnd,
    handleScopeRevoked,
    markPasswordChangeRequired,
    changePassword,
    completePasswordChange,
    homePath,
    scopeIdcIds,
    bindSessionEndHandler,
    bindCapabilitiesHandler,
    bindPasswordRequiredHandler,
  };
});
