<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue';
import { api } from '@/api';
import type { DependencyStatus, SchemaStatus, SystemStatus } from '@/api/schema';
import { isCanceled } from '@/api/client';
import { errorCopy } from '@/shared/errors';
import { formatUtc } from '@/shared/format';
import StateBlock from '@/shared/StateBlock.vue';

const loading = ref(true);
const error = ref<unknown>(null);
const status = ref<SystemStatus | null>(null);
const requestId = ref('');
const fetchedAt = ref('');
let controller: AbortController | null = null;
let seq = 0;

async function load() {
  controller?.abort();
  const mySeq = ++seq;
  const myController = new AbortController();
  controller = myController;
  loading.value = true;
  error.value = null;
  try {
    const data = await api.getSystemStatus(myController.signal);
    if (mySeq !== seq) return;
    status.value = data;
    requestId.value = data.request_id;
    fetchedAt.value = new Date().toISOString();
  } catch (raw) {
    if (mySeq !== seq || isCanceled(raw)) return;
    error.value = raw;
    status.value = null;
    requestId.value = '';
  } finally {
    if (mySeq === seq) loading.value = false;
  }
}

onMounted(() => {
  void load();
});

onBeforeUnmount(() => {
  seq += 1;
  controller?.abort();
});

const featureRows = computed<Array<{ key: string; enabled: boolean }>>(() => {
  const features = status.value?.features ?? {};
  return Object.keys(features)
    .sort()
    .map((key) => ({ key, enabled: features[key] === true }));
});

const featureLabels: Record<string, string> = {
  discovery: '发现与候选（只读）',
  monitoring: '监控告警',
  deployment: '部署与模板',
  operations: '审批操作',
  data: '数据访问',
  automation: '自动化',
  self_service: '自助服务',
};

const dependencyRows = computed<
  Array<{ key: string; value: DependencyStatus | Record<string, unknown> }>
>(() => {
  const deps = (status.value?.dependencies ?? {}) as Record<string, unknown>;
  return Object.keys(deps)
    .sort()
    .map((key) => ({
      key,
      value: (deps[key] ?? {}) as DependencyStatus | Record<string, unknown>,
    }));
});

function dependencyStatus(value: unknown): string {
  if (!value || typeof value !== 'object') return 'unknown';
  const statusValue = (value as { status?: unknown }).status;
  return typeof statusValue === 'string' ? statusValue : 'unknown';
}

function dependencyBadge(statusValue: string): string {
  if (statusValue === 'ok') return 'badge-ok';
  if (statusValue === 'invalid') return 'badge-danger';
  if (statusValue === 'unavailable') return 'badge-danger';
  return 'badge-warn';
}

function dependencyStatusText(statusValue: string): string {
  if (statusValue === 'ok') return '正常';
  if (statusValue === 'unavailable') return '不可用';
  if (statusValue === 'invalid') return '无效 / 不兼容';
  return '未知';
}

function roleText(role: string): string {
  const labels: Record<string, string> = {
    all: 'all（一体化）',
    api: 'api',
    controller: 'controller',
    worker: 'worker',
    gateway: 'gateway',
  };
  return labels[role] ?? role;
}

function uptimeText(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds < 0) return '—';
  const total = Math.trunc(seconds);
  const days = Math.floor(total / 86400);
  const hours = Math.floor((total % 86400) / 3600);
  const minutes = Math.floor((total % 3600) / 60);
  const secs = total % 60;
  const parts: string[] = [];
  if (days) parts.push(`${days} 天`);
  if (hours) parts.push(`${hours} 小时`);
  if (minutes) parts.push(`${minutes} 分`);
  parts.push(`${secs} 秒`);
  return `${parts.join(' ')}（${total} 秒）`;
}

function schemaOf(dep: DependencyStatus | Record<string, unknown>): SchemaStatus | null {
  const migrations = (dep as DependencyStatus).migrations;
  return migrations && typeof migrations === 'object' ? migrations : null;
}

function dependencyDriver(dep: DependencyStatus | Record<string, unknown>): string {
  const driver = (dep as DependencyStatus).driver;
  return typeof driver === 'string' && driver ? driver : '';
}
</script>

<template>
  <div class="page">
    <div class="page-header">
      <div>
        <h1 class="page-title">系统状态</h1>
        <p class="page-subtitle">仅展示运行版本、功能开关与依赖状态；连接信息不返回浏览器。</p>
      </div>
      <button type="button" class="btn" data-testid="status-refresh" :disabled="loading" @click="load">
        刷新状态
      </button>
    </div>

    <StateBlock v-if="loading" kind="loading" />
    <StateBlock
      v-else-if="error"
      kind="error"
      :error="error"
      :message="errorCopy(error)"
      retryable
      @retry="load"
    />
    <template v-else-if="status">
      <section class="panel" data-testid="status-summary">
        <h2 class="panel-title">运行信息</h2>
        <dl class="kv-list">
          <div>
            <dt>运行角色</dt>
            <dd data-testid="status-role">{{ roleText(status.role) }}</dd>
          </div>
          <div>
            <dt>运行角色集合</dt>
            <dd data-testid="status-roles">{{ status.roles.length ? status.roles.join('、') : '—' }}</dd>
          </div>
          <div>
            <dt>版本</dt>
            <dd data-testid="status-version">{{ status.version }}</dd>
          </div>
          <div>
            <dt>就绪状态</dt>
            <dd data-testid="status-ready">
              <span class="badge" :class="status.ready ? 'badge-ok' : 'badge-danger'">
                {{ status.ready ? '就绪' : '未就绪' }}
              </span>
            </dd>
          </div>
          <div>
            <dt>启动时间（UTC）</dt>
            <dd data-testid="status-started-at">{{ formatUtc(status.started_at) }}</dd>
          </div>
          <div>
            <dt>运行时长</dt>
            <dd data-testid="status-uptime">{{ uptimeText(status.uptime_seconds) }}</dd>
          </div>
          <div>
            <dt>获取时间（UTC）</dt>
            <dd data-testid="status-updated-at">{{ formatUtc(fetchedAt) }}</dd>
          </div>
          <div>
            <dt>请求编号</dt>
            <dd class="mono" data-testid="status-request-id">{{ requestId || '—' }}</dd>
          </div>
        </dl>
      </section>

      <section class="panel" data-testid="status-features">
        <h2 class="panel-title">功能开关</h2>
        <p class="muted" data-testid="features-permission-note">
          功能开关表示服务端部署能力，与账号动作权限（角色授权）相互独立；入口是否可见需同时满足开关启用与账号具备对应动作权限。
        </p>
        <div v-if="featureRows.length === 0">
          <StateBlock kind="empty" title="暂无功能开关" message="服务端未报告功能开关" />
        </div>
        <ul v-else class="stack" style="list-style: none; padding: 0; margin: 0">
          <li
            v-for="feature in featureRows"
            :key="feature.key"
            class="row"
            data-testid="feature-row"
            :data-feature="feature.key"
          >
            <strong>{{ featureLabels[feature.key] ?? feature.key }}</strong>
            <span class="mono muted">{{ feature.key }}</span>
            <span
              class="badge"
              :class="feature.enabled ? 'badge-ok' : 'badge'"
              :data-testid="`feature-${feature.key}`"
            >
              {{ feature.enabled ? '已启用' : '未启用' }}
            </span>
          </li>
        </ul>
      </section>

      <section class="panel" data-testid="status-dependencies">
        <h2 class="panel-title">依赖状态</h2>
        <div v-if="dependencyRows.length === 0">
          <StateBlock kind="empty" title="暂无依赖项" message="服务端未报告依赖状态" />
        </div>
        <ul v-else class="stack" style="list-style: none; padding: 0; margin: 0">
          <li
            v-for="dep in dependencyRows"
            :key="dep.key"
            class="stack"
            data-testid="dependency-row"
            :data-dependency="dep.key"
          >
            <div class="row">
              <strong>{{ dep.key === 'database' ? '元数据库' : dep.key }}</strong>
              <span
                class="badge"
                :class="dependencyBadge(dependencyStatus(dep.value))"
                data-testid="dependency-status"
              >
                {{ dependencyStatusText(dependencyStatus(dep.value)) }}
              </span>
              <span v-if="dependencyDriver(dep.value)" class="muted">
                驱动：{{ dependencyDriver(dep.value) }}
              </span>
            </div>
            <div v-if="schemaOf(dep.value)" class="muted" data-testid="dependency-migrations">
              数据库版本：当前 {{ schemaOf(dep.value)!.current_version }} / 最新
              {{ schemaOf(dep.value)!.latest_version }} · 已应用
              {{ schemaOf(dep.value)!.applied_count }} · 待应用
              {{ schemaOf(dep.value)!.pending_count }} ·
              {{ schemaOf(dep.value)!.compatible ? '兼容' : '不兼容' }} ·
              原因：{{ schemaOf(dep.value)!.reason || '—' }}
              <span v-if="schemaOf(dep.value)!.message">· {{ schemaOf(dep.value)!.message }}</span>
            </div>
          </li>
        </ul>
      </section>

      <section class="panel" data-testid="status-migrations">
        <h2 class="panel-title">数据库迁移状态</h2>
        <dl class="kv-list">
          <div>
            <dt>驱动</dt>
            <dd data-testid="migration-driver">{{ status.migrations.driver }}</dd>
          </div>
          <div>
            <dt>版本</dt>
            <dd data-testid="migration-version">
              当前 {{ status.migrations.current_version }} / 最新 {{ status.migrations.latest_version }}
            </dd>
          </div>
          <div>
            <dt>迁移计数</dt>
            <dd data-testid="migration-counts">
              已应用 {{ status.migrations.applied_count }} · 待应用 {{ status.migrations.pending_count }}
            </dd>
          </div>
          <div>
            <dt>兼容性</dt>
            <dd data-testid="migration-compatible">
              <span class="badge" :class="status.migrations.compatible ? 'badge-ok' : 'badge-danger'">
                {{ status.migrations.compatible ? '兼容' : '不兼容' }}
              </span>
            </dd>
          </div>
          <div>
            <dt>原因</dt>
            <dd data-testid="migration-reason">{{ status.migrations.reason || '—' }}</dd>
          </div>
          <div v-if="status.migrations.message">
            <dt>说明</dt>
            <dd data-testid="migration-message">{{ status.migrations.message }}</dd>
          </div>
        </dl>
      </section>
    </template>
  </div>
</template>
