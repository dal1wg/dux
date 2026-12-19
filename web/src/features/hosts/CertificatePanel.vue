<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue';
import { api } from '@/api';
import { isApiError } from '@/api/client';
import type { Certificate, CertificateRegisterRequest, Host } from '@/api/schema';
import { useSubmit } from '@/shared/useSubmit';
import { errorCopy } from '@/shared/errors';
import { formatUtc } from '@/shared/format';
import StateBlock from '@/shared/StateBlock.vue';
import {
  CERT_PURPOSE_TEXT,
  CERT_STATUS_TEXT,
  certificateState,
  runtimeCertificateMismatch,
} from './hostLabels';

const props = defineProps<{
  host: Host;
  canWrite: boolean;
}>();
const emit = defineEmits<{
  (e: 'updated', host: Host): void;
  (e: 'close'): void;
}>();

type Purpose = Certificate['purpose'];

const currentHost = ref<Host>(props.host);
const loading = ref(false);
const loadError = ref<unknown>(null);
const requestId = ref('');
let loadController: AbortController | null = null;
let loadSeq = 0;

const purpose = ref<Purpose>(props.host.status === 'pending_approval' ? 'register' : 'runtime');
const fingerprint = ref('');
const notAfter = ref('');
const localError = ref('');
const savedNotice = ref('');

const certificates = computed<Certificate[]>(() => currentHost.value.certificates ?? []);
const mismatchWarning = computed(() =>
  runtimeCertificateMismatch(currentHost.value, certificates.value),
);

async function loadDetail(clear = false) {
  loadController?.abort();
  const mySeq = ++loadSeq;
  const controller = new AbortController();
  loadController = controller;
  if (clear) {
    currentHost.value = { ...props.host, certificates: props.host.certificates ?? [] };
  }
  loading.value = true;
  loadError.value = null;
  try {
    const detail = await api.getHost(props.host.id, controller.signal);
    if (mySeq !== loadSeq) return;
    currentHost.value = detail;
    requestId.value = detail.request_id ?? '';
  } catch (raw) {
    if (mySeq !== loadSeq || (isApiError(raw) && raw.code === 'CANCELED')) return;
    loadError.value = raw;
  } finally {
    if (mySeq === loadSeq) loading.value = false;
  }
}

const submitCtrl = useSubmit<
  { purpose: Purpose; fingerprint: string; not_after: string },
  Certificate
>({
  intent: () => ({
    purpose: purpose.value,
    fingerprint: fingerprint.value.trim(),
    not_after: notAfter.value.trim(),
  }),
  execute: (intent, ctx) => {
    // Contract carries only public fingerprint + purpose + validity; never a private key.
    const body: CertificateRegisterRequest = {
      purpose: intent.purpose,
      fingerprint: intent.fingerprint,
      not_after: intent.not_after,
    };
    return api.registerHostCertificate(currentHost.value.id, body, {
      signal: ctx.signal,
      idempotencyKey: ctx.idempotencyKey,
    });
  },
  onSuccess: async () => {
    savedNotice.value = '证书指纹已登记，主机证书信息已刷新。';
    fingerprint.value = '';
    notAfter.value = '';
    await loadDetail();
    if (currentHost.value) emit('updated', currentHost.value);
  },
});

async function submitCertificate() {
  localError.value = '';
  savedNotice.value = '';
  const fp = fingerprint.value.trim();
  if (!/^[0-9a-fA-F]{64}$/.test(fp)) {
    localError.value = '证书指纹必须是 64 位十六进制 SHA-256';
    return;
  }
  if (!notAfter.value.trim() || Number.isNaN(Date.parse(notAfter.value.trim()))) {
    localError.value = '请填写有效的到期时间 not_after（RFC3339）';
    return;
  }
  await submitCtrl.submit();
}

watch(
  () => props.host,
  (next) => {
    if (next.id !== currentHost.value.id) {
      currentHost.value = next;
      purpose.value = next.status === 'pending_approval' ? 'register' : 'runtime';
      savedNotice.value = '';
      localError.value = '';
      void loadDetail(true);
    }
  },
);

watch(
  () => props.host.id,
  (id, oldId) => {
    if (id === oldId) return;
    savedNotice.value = '';
    localError.value = '';
    void loadDetail(true);
  },
  { immediate: true },
);

onBeforeUnmount(() => {
  loadSeq += 1;
  loadController?.abort();
});

function certBadge(cert: Certificate): string {
  const state = certificateState(cert);
  if (state === 'active') return 'badge-ok';
  if (state === 'revoked') return 'badge-warn';
  return 'badge-danger';
}
</script>

<template>
  <div class="stack" data-testid="certificate-panel">
    <p class="muted" data-testid="cert-secret-note">
      仅登记证书用途（register / runtime）、公开指纹与有效期；平台不接收、不显示也不上传私钥。
    </p>

    <dl class="kv-list">
      <div>
        <dt>主机状态</dt>
        <dd data-testid="cert-host-status">{{ currentHost.status }}</dd>
      </div>
      <div>
        <dt>连接状态</dt>
        <dd data-testid="cert-connection-status">
          {{ currentHost.connection.status }}（online={{ currentHost.connection.online }}）
        </dd>
      </div>
      <div>
        <dt>运行证书</dt>
        <dd data-testid="cert-has-runtime">
          {{ currentHost.has_runtime_certificate ? '已登记' : '未登记' }}
        </dd>
      </div>
      <div v-if="requestId">
        <dt>请求编号</dt>
        <dd class="mono">{{ requestId }}</dd>
      </div>
    </dl>

    <StateBlock v-if="loading && certificates.length === 0" kind="loading" compact />
    <StateBlock
      v-else-if="loadError"
      kind="error"
      compact
      :error="loadError"
      retryable
      @retry="loadDetail()"
    />
    <div v-else class="table-wrap">
      <table class="data-table" data-testid="cert-table">
        <thead>
          <tr>
            <th>用途</th>
            <th>指纹（SHA-256）</th>
            <th>生效时间 not_before（UTC）</th>
            <th>到期时间 not_after（UTC）</th>
            <th>状态</th>
            <th>登记 / 撤销</th>
          </tr>
        </thead>
        <tbody>
          <tr v-if="certificates.length === 0">
            <td colspan="6" class="muted">尚无已登记证书</td>
          </tr>
          <tr v-for="cert in certificates" :key="cert.id" data-testid="cert-row">
            <td data-testid="cert-purpose-label">{{ CERT_PURPOSE_TEXT[cert.purpose] }}</td>
            <td class="mono">{{ cert.fingerprint }}</td>
            <td>{{ formatUtc(cert.not_before) }}</td>
            <td data-testid="cert-not-after-cell">{{ formatUtc(cert.not_after) }}</td>
            <td>
              <span class="badge" :class="certBadge(cert)">
                {{ CERT_STATUS_TEXT[certificateState(cert)] }}
              </span>
            </td>
            <td>
              <div>登记：{{ formatUtc(cert.registered_at) }}</div>
              <div v-if="cert.revoked_at" class="muted">
                撤销：{{ formatUtc(cert.revoked_at) }} {{ cert.revoked_by }}
              </div>
            </td>
          </tr>
        </tbody>
      </table>
    </div>

    <p
      v-if="mismatchWarning"
      class="error-text"
      role="alert"
      data-testid="cert-mismatch-warning"
    >
      {{ mismatchWarning }}（主机状态仍为 {{ currentHost.status }}，连接状态为 {{ currentHost.connection.status }}）
    </p>

    <form v-if="canWrite" class="stack" data-testid="cert-form" @submit.prevent="submitCertificate">
      <h3 style="margin: 4px 0; font-size: 14px">登记证书指纹</h3>
      <div class="toolbar">
        <div class="field">
          <label for="cert-purpose">证书用途 purpose</label>
          <select id="cert-purpose" v-model="purpose" data-testid="cert-purpose">
            <option value="register">register（注册证书）</option>
            <option value="runtime">runtime（运行证书）</option>
          </select>
        </div>
        <div class="field">
          <label for="cert-fingerprint">证书指纹 fingerprint（64 位十六进制 SHA-256）</label>
          <input
            id="cert-fingerprint"
            v-model="fingerprint"
            type="text"
            placeholder="64 位十六进制，无冒号"
            data-testid="cert-fingerprint"
          />
        </div>
        <div class="field">
          <label for="cert-not-after">到期时间 not_after（UTC，RFC3339）</label>
          <input
            id="cert-not-after"
            v-model="notAfter"
            type="text"
            placeholder="2027-01-01T00:00:00Z"
            data-testid="cert-not-after"
          />
        </div>
        <button
          type="submit"
          class="btn btn-primary"
          data-testid="cert-submit"
          :disabled="submitCtrl.submitting"
        >
          {{ submitCtrl.submitting ? '提交中…' : '登记证书' }}
        </button>
      </div>
      <p v-if="purpose === 'register'" class="muted">
        注册证书可用于待审核主机；运行证书要求主机已批准，轮换时新旧运行证书最多重叠 24 小时。
      </p>
      <p v-else class="muted">
        运行证书仅可登记到已批准主机（approved）；登记后仍需 Minion 实际连接才会显示在线。
      </p>
    </form>
    <p v-else class="muted">当前账号只读，不能登记证书。</p>

    <p v-if="localError" class="error-text" role="alert" data-testid="cert-local-error">{{ localError }}</p>
    <StateBlock
      v-if="submitCtrl.error"
      kind="error"
      compact
      :error="submitCtrl.error"
      :message="errorCopy(submitCtrl.error)"
    />
    <p v-if="savedNotice" class="success-text" role="status" data-testid="cert-saved">{{ savedNotice }}</p>

    <div class="inline-actions">
      <button type="button" class="btn" data-testid="cert-close" @click="emit('close')">关闭</button>
    </div>
  </div>
</template>
