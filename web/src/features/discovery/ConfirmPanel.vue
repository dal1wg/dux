<script setup lang="ts">
import { computed, ref, watch } from 'vue';
import { api } from '@/api';
import type { ApiError } from '@/api/client';
import type { Candidate, ConfirmRequest, ConfirmResponse } from '@/api/schema';
import { errorCopy } from '@/shared/errors';
import { useSubmit } from '@/shared/useSubmit';
import StateBlock from '@/shared/StateBlock.vue';

type ConfirmTopology = 'standalone' | 'replication' | 'cluster';

const props = withDefaults(
  defineProps<{
    candidate: Candidate;
    expired: boolean;
    blockedReasons: string[];
    canConfirm: boolean;
  }>(),
  {
    blockedReasons: () => [],
  },
);

const emit = defineEmits<{
  (e: 'confirmed', clusterId: string): void;
  (e: 'stale-review', error: ApiError): void;
  (e: 'conflict', error: ApiError): void;
}>();

function memberKey(member: Candidate['members'][number]): string {
  return `${member.host_id}:${member.port}`;
}

const name = ref(props.candidate.name_suggest ?? '');
const expectedMembers = ref<string[]>(props.candidate.members.map(memberKey));
const standaloneDeclared = ref(false);
const localError = ref('');
const notice = ref('');
const requiresReconfirm = ref(false);
const staleError = ref<ApiError | null>(null);

watch(
  () => [props.candidate.id, props.candidate.version].join(':'),
  () => {
    name.value = props.candidate.name_suggest ?? name.value;
    expectedMembers.value = props.candidate.members.map(memberKey);
    standaloneDeclared.value = false;
    localError.value = '';
  },
);

const isStandalone = computed(() => props.candidate.topology === 'standalone');
const confirmTopology = computed<ConfirmTopology | null>(() => {
  const topology = props.candidate.topology;
  return topology === 'standalone' || topology === 'replication' || topology === 'cluster'
    ? topology
    : null;
});

const submitCtrl = useSubmit<
  {
    candidateId: string;
    version: number;
    name: string;
    topology: ConfirmTopology;
    expected_members: string[];
  },
  ConfirmResponse
>({
  intent: () => ({
    candidateId: props.candidate.id,
    version: props.candidate.version,
    name: name.value.trim(),
    topology: confirmTopology.value ?? 'standalone',
    expected_members: [...expectedMembers.value].sort(),
  }),
  execute: (intent, ctx) => {
    const body: ConfirmRequest = {
      version: intent.version,
      name: intent.name,
      topology: intent.topology,
      expected_members: intent.expected_members,
    };
    return api.confirmCandidate(intent.candidateId, body, {
      signal: ctx.signal,
      idempotencyKey: ctx.idempotencyKey,
      timeoutMs: 0,
    });
  },
  onSuccess: (result) => {
    emit('confirmed', result.cluster_id);
  },
  onConflict: async (error) => {
    if (error.code === 'STALE_REVIEW') {
      staleError.value = error;
      emit('stale-review', error);
      return;
    }
    notice.value = `服务端拒绝（${error.code}）：${error.message}。请核对最新候选后重新确认。`;
    requiresReconfirm.value = true;
    emit('conflict', error);
  },
});

function toggleMember(key: string, event: Event) {
  const checked = (event.target as HTMLInputElement).checked;
  const next = new Set(expectedMembers.value);
  if (checked) next.add(key);
  else next.delete(key);
  expectedMembers.value = [...next];
  localError.value = '';
}

function validate(): boolean {
  localError.value = '';
  if (!confirmTopology.value) {
    localError.value = '候选拓扑不可确认纳管';
    return false;
  }
  if (!name.value.trim()) {
    localError.value = '请填写集群名称';
    return false;
  }
  if (name.value.trim().length > 128) {
    localError.value = '集群名称不能超过 128 字符';
    return false;
  }
  if (expectedMembers.value.length === 0) {
    localError.value = '请至少确认一个期望成员';
    return false;
  }
  if (isStandalone.value && !standaloneDeclared.value) {
    localError.value = '单机部署必须显式声明预期为单机';
    return false;
  }
  return true;
}

async function confirm() {
  if (props.expired || props.blockedReasons.length > 0 || requiresReconfirm.value || staleError.value) {
    return;
  }
  if (!props.canConfirm) return;
  if (!validate()) return;
  notice.value = '';
  await submitCtrl.submit();
}

function acknowledgeReconfirm() {
  requiresReconfirm.value = false;
  notice.value = '';
  submitCtrl.reconfirm();
}

function retrySameKey() {
  if (!props.canConfirm || props.expired || props.blockedReasons.length > 0 || staleError.value || requiresReconfirm.value) return;
  if (!validate()) return;
  void submitCtrl.retry();
}

const hasValidName = computed(
  () => name.value.trim().length > 0 && name.value.trim().length <= 128,
);
const hasExpectedMembers = computed(() => expectedMembers.value.length > 0);
const declarationOk = computed(() => !isStandalone.value || standaloneDeclared.value);

const canSubmit = computed(
  () =>
    props.canConfirm &&
    !props.expired &&
    props.blockedReasons.length === 0 &&
    !requiresReconfirm.value &&
    !staleError.value &&
    !submitCtrl.submitting &&
    Boolean(confirmTopology.value) &&
    hasValidName.value &&
    hasExpectedMembers.value &&
    declarationOk.value,
);

const disabledReason = computed(() => {
  if (!props.canConfirm) return '当前账号没有确认候选的权限';
  if (!confirmTopology.value) return '候选拓扑不可确认纳管';
  if (props.expired) return '复核已过期（超过 5 分钟），旧确认已禁用，必须重新扫';
  if (props.blockedReasons.length > 0) return `存在阻断项：${props.blockedReasons.join('；')}`;
  if (staleError.value) return '复核已失效（STALE_REVIEW），必须重新扫，不能强制提交';
  if (requiresReconfirm.value) return '候选版本已变化，需重新确认';
  if (!hasValidName.value) return '请填写有效的集群名称';
  if (!hasExpectedMembers.value) return '请至少确认一个期望成员';
  if (!declarationOk.value) return '单机部署必须显式声明预期为单机';
  return '';
});

const fieldError = (field: string): string | undefined => submitCtrl.error?.fields?.[field];
</script>

<template>
  <section class="panel" data-testid="confirm-panel">
    <h2 class="panel-title">确认纳管</h2>
    <p class="muted">
      提交将绑定观测版本 v{{ candidate.version }}；重复确认不会创建重复实例。代理不明不阻塞后端确认。
    </p>

    <div v-if="notice" class="error-text" role="status" data-testid="confirm-conflict-notice">{{ notice }}</div>
    <div v-if="requiresReconfirm && !staleError" class="inline-actions" data-testid="confirm-reconfirm-box">
      <button type="button" class="btn" data-testid="confirm-reconfirm" @click="acknowledgeReconfirm">
        已核对最新内容，重新确认
      </button>
    </div>
    <div
      v-if="staleError"
      class="state-block state-partial"
      role="alert"
      data-testid="stale-review-banner"
      style="margin: 8px 0"
    >
      <h3 class="state-title">复核已失效（STALE_REVIEW）</h3>
      <p class="state-hint">
        {{ staleError.message || '复核已过期或拓扑已变化' }}。旧确认已被拒绝，必须点击“重新扫”获取新观测，不能强制提交。
      </p>
    </div>
    <div v-if="expired" class="state-block state-partial" role="alert" data-testid="expired-banner" style="margin: 8px 0">
      <h3 class="state-title">复核已过期</h3>
      <p class="state-hint">复核有效期为 5 分钟，请重新扫后再确认。</p>
    </div>

    <div class="stack" style="margin-top: 12px">
      <div class="field">
        <label for="confirm-name">集群名称</label>
        <input
          id="confirm-name"
          v-model="name"
          type="text"
          data-testid="confirm-name"
          :disabled="submitCtrl.submitting"
        />
        <span v-if="fieldError('name')" class="error-text">{{ fieldError('name') }}</span>
      </div>

      <fieldset style="border: 1px solid #ebeef5; border-radius: 6px; padding: 10px">
        <legend style="font-size: 13px">期望成员（{{ expectedMembers.length }} / {{ candidate.members.length }}）</legend>
        <div v-if="candidate.members.length === 0" class="muted">候选没有可确认的成员</div>
        <label
          v-for="member in candidate.members"
          :key="memberKey(member)"
          class="row"
          style="cursor: pointer"
          :data-testid="`expected-member-${memberKey(member)}`"
        >
          <input
            type="checkbox"
            :checked="expectedMembers.includes(memberKey(member))"
            :disabled="submitCtrl.submitting"
            @change="toggleMember(memberKey(member), $event)"
          />
          <span class="mono">{{ memberKey(member) }}</span>
          <span>{{ member.host_name || member.host_id }}</span>
          <span class="badge">{{ member.role === 'master' ? '主' : member.role === 'replica' ? '从' : member.role === 'standalone' ? '单机' : member.role }}</span>
          <span class="badge" :class="member.observed && member.completeness === 'complete' ? 'badge-ok' : 'badge-warn'">
            {{ member.observed && member.completeness === 'complete' ? '已观测完整' : '证据不完整' }}
          </span>
        </label>
        <span v-if="fieldError('expected_members')" class="error-text">{{ fieldError('expected_members') }}</span>
      </fieldset>

      <label v-if="isStandalone" class="row" style="cursor: pointer" data-testid="standalone-declare-row">
        <input
          v-model="standaloneDeclared"
          type="checkbox"
          data-testid="standalone-declare"
          :disabled="submitCtrl.submitting"
        />
        <span>我明确声明：该实例预期为单机部署，无在线副本（单机确认必须显式声明，并通过 expected_members 明确该成员）</span>
      </label>
      <span v-if="fieldError('version')" class="error-text">{{ fieldError('version') }}</span>
      <span v-if="fieldError('topology')" class="error-text">{{ fieldError('topology') }}</span>
      <span v-if="fieldError('conflicts')" class="error-text">{{ fieldError('conflicts') }}</span>

      <p v-if="disabledReason" class="error-text" data-testid="confirm-disabled-reason">{{ disabledReason }}</p>
      <p v-if="localError" class="error-text" role="alert" data-testid="confirm-local-error">{{ localError }}</p>

      <div class="inline-actions">
        <button
          type="button"
          class="btn btn-primary"
          data-testid="confirm-submit"
          :disabled="!canSubmit"
          @click="confirm"
        >
          {{ submitCtrl.submitting ? '提交中…' : '确认纳管' }}
        </button>
        <span v-if="!canConfirm" class="muted">无确认权限</span>
      </div>

      <StateBlock
        v-if="submitCtrl.error && submitCtrl.error.code !== 'CANCELED' && !staleError"
        kind="error"
        compact
        :error="submitCtrl.error"
        :message="errorCopy(submitCtrl.error)"
        :retryable="submitCtrl.resultUnknown"
        :retry-label="submitCtrl.resultUnknown ? '使用原请求键重试' : '重试'"
        @retry="retrySameKey"
      />
      <p
        v-if="submitCtrl.resultUnknown && submitCtrl.idempotencyKey"
        class="muted"
        data-testid="confirm-key"
      >
        结果未知，已保留原请求键：{{ submitCtrl.idempotencyKey }}（当前观测版本 v{{ candidate.version }}）
      </p>
      <p v-if="submitCtrl.requestId && submitCtrl.status === 'succeeded'" class="muted">
        请求编号：{{ submitCtrl.requestId }}
      </p>
    </div>
  </section>
</template>
