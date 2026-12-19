<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue';
import { RouterLink, useRoute, useRouter } from 'vue-router';
import { api } from '@/api';
import { isApiError } from '@/api/client';
import type { ClusterSummary, IDC } from '@/api/schema';
import { errorCopy } from '@/shared/errors';
import { formatUtc } from '@/shared/format';
import { useCursorList } from '@/shared/useCursorList';
import { useSessionStore } from '@/stores/session';
import StateBlock from '@/shared/StateBlock.vue';

const session = useSessionStore();
const route = useRoute();
const router = useRouter();

const allIdcs = ref<IDC[]>([]);

const scopeIdcOptions = computed<IDC[]>(() =>
  session.allIdcIds.map((id) => ({
    id,
    name: allIdcs.value.find((idc) => idc.id === id)?.name ?? id,
    created_at: '',
    updated_at: '',
  })),
);

const allowedIdcIds = computed<string[]>(() => {
  const current = session.currentIdcIds;
  if (current.length > 0) return current;
  return session.allIdcIds;
});

const allowedIdcOptions = computed<IDC[]>(() => {
  const allowed = allowedIdcIds.value;
  const source = allIdcs.value.length ? allIdcs.value : scopeIdcOptions.value;
  const filtered = source.filter((idc) => allowed.length === 0 || allowed.includes(idc.id));
  return filtered.length > 0
    ? filtered
    : scopeIdcOptions.value.filter((idc) => allowed.length === 0 || allowed.includes(idc.id));
});

const routeIdc = typeof route.query.idc_id === 'string' ? route.query.idc_id : '';
const initialIdc = (() => {
  if (routeIdc && allowedIdcIds.value.includes(routeIdc)) return routeIdc;
  return allowedIdcIds.value.length === 1 ? allowedIdcIds.value[0]! : '';
})();

const idcFilter = ref(initialIdc);
const refreshCounter = ref(0);

const effectiveIdc = computed(() => {
  const allowed = allowedIdcIds.value;
  if (idcFilter.value && allowed.includes(idcFilter.value)) return idcFilter.value;
  return allowed.length === 1 ? allowed[0]! : '';
});

const effectiveProjectId = computed(() => session.currentScope?.project_id ?? '');

const clustersList = useCursorList<ClusterSummary>({
  fetchPage: async (cursor, signal) => {
    const data = await api.listClusters(
      {
        project_id: effectiveProjectId.value || undefined,
        idc_id: effectiveIdc.value || undefined,
        cursor,
        limit: 50,
      },
      signal,
    );
    return { items: data.items, next_cursor: data.next_cursor, request_id: data.request_id };
  },
  resetKey: () =>
    [session.scopeKey, session.scopeEpoch, effectiveProjectId.value, effectiveIdc.value, refreshCounter.value].join('|'),
  auto: true,
  enabled: () => session.authenticated,
});

function syncUrl() {
  if (!session.authenticated) return;
  const query: Record<string, string> = {};
  for (const [key, value] of Object.entries(route.query)) {
    if (typeof value === 'string') query[key] = value;
  }
  if (effectiveIdc.value) query.idc_id = effectiveIdc.value;
  else delete query.idc_id;
  void router.replace({ path: route.path, query });
}

function onIdcChange(event: Event) {
  idcFilter.value = (event.target as HTMLSelectElement).value;
  syncUrl();
}

watch(
  () => session.scopeKey,
  () => {
    if (!session.authenticated) return;
    const allowed = allowedIdcIds.value;
    idcFilter.value = allowed.length === 1 ? allowed[0]! : '';
    syncUrl();
  },
);

function refresh() {
  refreshCounter.value += 1;
}

const TOPOLOGY_TEXT: Record<ClusterSummary['topology'], string> = {
  standalone: '单机',
  replication: '主从',
  cluster: '原生 Cluster',
};
const ENGINE_TEXT: Record<string, string> = {
  redis: 'Redis',
  valkey: 'Valkey',
};
const FRESHNESS_TEXT: Record<ClusterSummary['freshness']['state'], string> = {
  fresh: '新鲜',
  stale: '过期',
  unknown: '未知',
};
const FRESHNESS_BADGE: Record<ClusterSummary['freshness']['state'], string> = {
  fresh: 'badge-ok',
  stale: 'badge-warn',
  unknown: 'badge-danger',
};
const STATUS_TEXT: Record<ClusterSummary['status'], string> = {
  active: '活跃',
  detached: '已解除平台关联',
};
const STATUS_BADGE: Record<ClusterSummary['status'], string> = {
  active: 'badge-ok',
  detached: 'badge-warn',
};

function idcName(id: string): string {
  return allIdcs.value.find((idc) => idc.id === id)?.name ?? id;
}

const listForbidden = computed(() => {
  const err = clustersList.error.value;
  return Boolean(
    err && typeof err === 'object' && 'status' in err && [401, 403].includes((err as { status: number }).status),
  );
});
onMounted(async () => {
  try {
    const data = await api.listIdcs();
    allIdcs.value = data.items;
  } catch {
    // Fall back to session scope IDC names.
  }
});
</script>

<template>
  <div class="page" data-testid="cluster-list-page">
    <div class="page-header">
      <div>
        <h1 class="page-title">集群资产</h1>
        <p class="page-subtitle">
          当前范围：{{ session.scopeLabel }}。失联或观测过期标记为未知，不删除原资产。
        </p>
      </div>
      <button type="button" class="btn" data-testid="clusters-refresh" :disabled="clustersList.loading.value" @click="refresh">
        刷新
      </button>
    </div>

    <section class="panel">
      <div class="toolbar">
        <div class="field">
          <label for="cluster-idc-filter">IDC</label>
          <select
            id="cluster-idc-filter"
            data-testid="cluster-idc-filter"
            :value="effectiveIdc"
            @change="onIdcChange"
          >
            <option v-if="allowedIdcIds.length !== 1" value="">全部 IDC</option>
            <option v-for="idc in allowedIdcOptions" :key="idc.id" :value="idc.id">{{ idc.name }}</option>
          </select>
        </div>
        <span v-if="clustersList.requestId.value" class="muted">请求编号：{{ clustersList.requestId.value }}</span>
      </div>

      <StateBlock v-if="clustersList.loading.value && clustersList.items.value.length === 0" kind="loading" />
      <StateBlock
        v-else-if="clustersList.error.value && listForbidden"
        kind="forbidden"
        title="无权查看集群"
        :message="errorCopy(clustersList.error.value)"
        :request-id="isApiError(clustersList.error.value) ? clustersList.error.value.requestId : ''"
        :code="isApiError(clustersList.error.value) ? clustersList.error.value.code : ''"
      />
      <StateBlock
        v-else-if="clustersList.error.value"
        kind="error"
        :error="clustersList.error.value"
        :retryable="true"
        @retry="clustersList.reload({ clear: true })"
      />
      <StateBlock
        v-else-if="clustersList.items.value.length === 0"
        kind="empty"
        title="暂无数据"
        message="当前筛选条件下没有已纳管集群"
      />
      <div v-else class="table-wrap">
        <table class="data-table" data-testid="cluster-table">
          <thead>
            <tr>
              <th>集群</th>
              <th>引擎 / 拓扑</th>
              <th>IDC / 项目</th>
              <th>新鲜度</th>
              <th>状态</th>
              <th>绑定版本</th>
              <th>分片 / 实例</th>
              <th>操作</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="cluster in clustersList.items.value" :key="cluster.id" :data-testid="`cluster-row-${cluster.id}`">
              <td>
                <RouterLink :to="`/clusters/${encodeURIComponent(cluster.id)}`">
                  <strong>{{ cluster.name }}</strong>
                </RouterLink>
                <div class="mono muted">{{ cluster.id }}</div>
              </td>
              <td>{{ ENGINE_TEXT[cluster.engine] ?? cluster.engine }} · {{ TOPOLOGY_TEXT[cluster.topology] }}</td>
              <td>
                {{ idcName(cluster.idc_id) }}
                <span class="mono muted">（{{ cluster.idc_id }}）</span>
                <div class="muted">项目：{{ cluster.project_id || '—' }}</div>
              </td>
              <td>
                <span class="badge" :class="FRESHNESS_BADGE[cluster.freshness.state]" :data-testid="`cluster-freshness-${cluster.id}`">
                  {{ FRESHNESS_TEXT[cluster.freshness.state] }}
                </span>
                <div class="muted">
                  {{ cluster.freshness.last_observed_at ? `最近观测：${formatUtc(cluster.freshness.last_observed_at)}` : '暂无观测时间' }}
                </div>
              </td>
              <td>
                <span class="badge" :class="STATUS_BADGE[cluster.status]" :data-testid="`cluster-status-${cluster.id}`">
                  {{ STATUS_TEXT[cluster.status] }}
                </span>
                <div v-if="cluster.detached_at" class="muted">解除于 {{ formatUtc(cluster.detached_at) }}</div>
              </td>
              <td>v{{ cluster.binding_version }}</td>
              <td>{{ cluster.shard_count }} 分片 / {{ cluster.instance_count }} 实例</td>
              <td>
                <RouterLink :to="`/clusters/${encodeURIComponent(cluster.id)}`" data-testid="cluster-open">查看详情</RouterLink>
              </td>
            </tr>
          </tbody>
        </table>
      </div>

      <div class="pagination-bar">
        <span class="muted">已显示 {{ clustersList.items.value.length }} 个集群</span>
        <button
          v-if="clustersList.nextCursor.value"
          type="button"
          class="btn"
          data-testid="clusters-load-more"
          :disabled="clustersList.loadingMore.value"
          @click="clustersList.loadMore()"
        >
          {{ clustersList.loadingMore.value ? '加载中…' : '加载更多' }}
        </button>
      </div>
    </section>
  </div>
</template>
