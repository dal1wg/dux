<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue';
import type { ClusterInstance, ClusterShard, ProxyGroup, SlotRange } from '@/api/schema';
import { formatUtc } from '@/shared/format';

const props = withDefaults(
  defineProps<{
    shards: ClusterShard[];
    proxies: ProxyGroup[];
    canDetachProxy?: boolean;
    detachDisabledReason?: string;
  }>(),
  {
    canDetachProxy: false,
    detachDisabledReason: '',
  },
);

const emit = defineEmits<{
  (e: 'detach-proxy', group: ProxyGroup): void;
}>();

const ROLE_TEXT: Record<string, string> = {
  master: '主',
  replica: '从',
  standalone: '单机',
  proxy: '代理',
  unknown: '未知',
};
const MANAGEMENT_STATE_TEXT: Record<string, string> = {
  active: '正常',
  isolated: '已隔离',
  retired: '已退役',
};
const FRESHNESS_TEXT: Record<string, string> = {
  fresh: '新鲜',
  stale: '过期',
  unknown: '未知',
};
const PROXY_STATUS_TEXT: Record<string, string> = {
  active: '已关联',
  detached: '已解除关联',
};

const narrow = ref(false);
let mql: MediaQueryList | null = null;
let mqlListener: ((event: MediaQueryListEvent) => void) | null = null;
let legacyListener: (() => void) | null = null;

onMounted(() => {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return;
  mql = window.matchMedia('(max-width: 860px)');
  narrow.value = mql.matches;
  const update = (matches: boolean) => {
    narrow.value = matches;
  };
  mqlListener = (event) => update(event.matches);
  if (typeof mql.addEventListener === 'function') {
    mql.addEventListener('change', mqlListener);
  } else if (typeof mql.addListener === 'function') {
    legacyListener = () => update(Boolean(mql?.matches));
    mql.addListener(legacyListener);
  }
});

onBeforeUnmount(() => {
  if (!mql) return;
  if (mqlListener && typeof mql.removeEventListener === 'function') {
    mql.removeEventListener('change', mqlListener);
  } else if (legacyListener && typeof mql.removeListener === 'function') {
    mql.removeListener(legacyListener);
  }
});

const selected = ref<{ shard: ClusterShard; instance: ClusterInstance } | null>(null);

watch(
  () => props.shards,
  () => {
    selected.value = null;
  },
);

const shards = computed(() => props.shards ?? []);
const proxies = computed(() => props.proxies ?? []);

function slotLabel(slots: SlotRange[] | undefined): string {
  if (!slots || slots.length === 0) return '';
  return slots.map((range) => `${range.start}-${range.end}`).join('、');
}

function instanceLabel(instance: ClusterInstance): string {
  return `${instance.host_name || instance.host_id}:${instance.port}`;
}

function isSelected(instance: ClusterInstance): boolean {
  return selected.value?.instance.id === instance.id;
}

function selectInstance(shard: ClusterShard, instance: ClusterInstance) {
  selected.value = { shard, instance };
}

function proxyInstancesLabel(group: ProxyGroup): string {
  if (!group.instances || group.instances.length === 0) return '无代理实例';
  return group.instances
    .map((item) => `${item.host_name || item.host_id}:${item.port} (${item.engine} ${item.version})`)
    .join('、');
}
</script>

<template>
  <div data-testid="topology-panel">
    <div v-if="narrow" class="topology-list" data-testid="topology-narrow-list">
      <p class="muted">窄屏模式：以可读列表展示分片与代理组。</p>
      <section v-for="shard in shards" :key="shard.id" class="panel" :data-testid="`narrow-shard-${shard.index}`">
        <h3 class="panel-title">
          分片 {{ shard.index + 1 }}
          <span v-if="shard.slots.length" class="muted">
            · Slot {{ slotLabel(shard.slots) }}
          </span>
        </h3>
        <ul class="stack" style="list-style: none; padding: 0; margin: 0">
          <li :key="shard.master.id" :data-testid="`narrow-node-${shard.master.id}`">
            <span class="badge badge-info">
              {{ ROLE_TEXT[shard.master.role] ?? shard.master.role }}
            </span>
            <strong>{{ instanceLabel(shard.master) }}</strong>
            <span class="badge" :class="shard.master.management_state === 'active' ? 'badge-ok' : 'badge-warn'">
              {{ MANAGEMENT_STATE_TEXT[shard.master.management_state] ?? shard.master.management_state }}
            </span>
            <span class="muted">{{ FRESHNESS_TEXT[shard.master.freshness.state] ?? shard.master.freshness.state }} · 版本 {{ shard.master.version }}</span>
          </li>
          <li v-for="replica in shard.replicas" :key="replica.id" :data-testid="`narrow-node-${replica.id}`">
            <span class="badge">{{ ROLE_TEXT[replica.role] ?? replica.role }}</span>
            <strong>{{ instanceLabel(replica) }}</strong>
            <span class="badge" :class="replica.management_state === 'active' ? 'badge-ok' : 'badge-warn'">
              {{ MANAGEMENT_STATE_TEXT[replica.management_state] ?? replica.management_state }}
            </span>
            <span class="muted">{{ FRESHNESS_TEXT[replica.freshness.state] ?? replica.freshness.state }} · 版本 {{ replica.version }}</span>
          </li>
        </ul>
      </section>
      <p v-if="shards.length === 0" class="muted">暂无分片拓扑</p>

      <section class="panel" data-testid="narrow-proxies">
        <h3 class="panel-title">代理组</h3>
        <p v-if="proxies.length === 0" class="muted">未发现或未关联代理</p>
        <ul class="stack" style="list-style: none; padding: 0; margin: 0">
          <li v-for="group in proxies" :key="group.id" :data-testid="`narrow-proxy-${group.id}`">
            <strong>{{ group.name }}</strong>
            <span class="badge" :class="group.status === 'active' ? 'badge-ok' : 'badge-warn'">
              {{ PROXY_STATUS_TEXT[group.status] ?? group.status }}
            </span>
            <span class="muted">v{{ group.binding_version }} · {{ proxyInstancesLabel(group) }}</span>
            <button
              v-if="canDetachProxy && group.status === 'active'"
              type="button"
              class="btn-link"
              :data-testid="`proxy-detach-${group.id}`"
              :disabled="Boolean(detachDisabledReason)"
              :title="detachDisabledReason || '仅解除平台关联，不会停止实例'"
              @click="emit('detach-proxy', group)"
            >
              解除代理关联
            </button>
          </li>
        </ul>
      </section>
    </div>

    <div v-else class="topology-canvas wide-only" data-testid="topology-canvas">
      <div class="topology-shards">
        <section
          v-for="shard in shards"
          :key="shard.id"
          class="panel topology-shard"
          :data-testid="`topology-shard-${shard.index}`"
        >
          <h3 class="panel-title">
            分片 {{ shard.index + 1 }}
            <span v-if="shard.slots.length" class="muted">
              · Slot {{ slotLabel(shard.slots) }}
            </span>
          </h3>
          <div class="topology-role-label muted">主节点</div>
          <div class="topology-nodes">
            <button
              type="button"
              class="topology-node"
              :class="{
                'node-master': true,
                'node-anomaly': shard.master.management_state !== 'active' || shard.master.freshness.state !== 'fresh',
                'node-selected': isSelected(shard.master),
              }"
              :data-testid="`topology-node-${shard.master.id}`"
              :aria-pressed="isSelected(shard.master)"
              @click="selectInstance(shard, shard.master)"
            >
              <span class="badge badge-info">
                {{ ROLE_TEXT[shard.master.role] ?? shard.master.role }}
              </span>
              <strong>{{ instanceLabel(shard.master) }}</strong>
              <span class="muted">{{ shard.master.engine }} {{ shard.master.version }}</span>
              <span class="badge" :class="shard.master.management_state === 'active' ? 'badge-ok' : 'badge-warn'">
                {{ MANAGEMENT_STATE_TEXT[shard.master.management_state] ?? shard.master.management_state }}
              </span>
              <span class="muted">新鲜度：{{ FRESHNESS_TEXT[shard.master.freshness.state] ?? shard.master.freshness.state }}</span>
            </button>
          </div>
          <template v-if="shard.replicas.length > 0">
            <div class="topology-role-label muted" style="margin-top: 10px">副本</div>
            <div class="topology-nodes">
              <button
                v-for="replica in shard.replicas"
                :key="replica.id"
                type="button"
                class="topology-node"
                :class="{
                  'node-anomaly': replica.management_state !== 'active' || replica.freshness.state !== 'fresh',
                  'node-selected': isSelected(replica),
                }"
                :data-testid="`topology-node-${replica.id}`"
                :aria-pressed="isSelected(replica)"
                @click="selectInstance(shard, replica)"
              >
                <span class="badge">{{ ROLE_TEXT[replica.role] ?? replica.role }}</span>
                <strong>{{ instanceLabel(replica) }}</strong>
                <span class="muted">{{ replica.engine }} {{ replica.version }}</span>
                <span class="badge" :class="replica.management_state === 'active' ? 'badge-ok' : 'badge-warn'">
                  {{ MANAGEMENT_STATE_TEXT[replica.management_state] ?? replica.management_state }}
                </span>
                <span class="muted">新鲜度：{{ FRESHNESS_TEXT[replica.freshness.state] ?? replica.freshness.state }}</span>
              </button>
            </div>
          </template>
        </section>
        <p v-if="shards.length === 0" class="muted">暂无分片拓扑</p>
      </div>

      <div class="topology-side">
        <section class="panel" data-testid="topology-proxies">
          <h3 class="panel-title">代理组</h3>
          <p v-if="proxies.length === 0" class="muted">未发现或未关联代理</p>
          <div v-else class="stack">
            <div
              v-for="group in proxies"
              :key="group.id"
              class="topology-proxy"
              :data-testid="`topology-proxy-${group.id}`"
            >
              <div class="row">
                <strong>{{ group.name }}</strong>
                <span class="badge" :class="group.status === 'active' ? 'badge-ok' : 'badge-warn'">
                  {{ PROXY_STATUS_TEXT[group.status] ?? group.status }}
                </span>
                <span class="muted">v{{ group.binding_version }}</span>
              </div>
              <div v-if="group.instances.length" class="muted" style="font-size: 12px; margin-top: 4px">
                {{ proxyInstancesLabel(group) }}
              </div>
              <button
                v-if="canDetachProxy && group.status === 'active'"
                type="button"
                class="btn-link"
                :data-testid="`proxy-detach-${group.id}`"
                :disabled="Boolean(detachDisabledReason)"
                :title="detachDisabledReason || '仅解除平台关联，不会停止实例'"
                @click="emit('detach-proxy', group)"
              >
                解除代理关联
              </button>
            </div>
          </div>
        </section>

        <section v-if="selected" class="panel" data-testid="topology-node-detail">
          <h3 class="panel-title">节点详情</h3>
          <dl class="kv-list">
            <div>
              <dt>主机</dt>
              <dd>{{ selected.instance.host_name || selected.instance.host_id }}（<span class="mono">{{ selected.instance.host_id }}</span>）</dd>
            </div>
            <div>
              <dt>实例 ID</dt>
              <dd class="mono">{{ selected.instance.id }}</dd>
            </div>
            <div>
              <dt>地址 / 端口</dt>
              <dd class="mono">{{ selected.instance.host_id }}:{{ selected.instance.port }}</dd>
            </div>
            <div>
              <dt>角色 / 观测角色</dt>
              <dd>
                {{ ROLE_TEXT[selected.instance.role] ?? selected.instance.role }} /
                {{ ROLE_TEXT[selected.instance.observed_role] ?? selected.instance.observed_role }}
              </dd>
            </div>
            <div>
              <dt>管理状态</dt>
              <dd>{{ MANAGEMENT_STATE_TEXT[selected.instance.management_state] ?? selected.instance.management_state }}</dd>
            </div>
            <div>
              <dt>新鲜度</dt>
              <dd>
                {{ FRESHNESS_TEXT[selected.instance.freshness.state] ?? selected.instance.freshness.state }}
                · {{ formatUtc(selected.instance.freshness.last_observed_at) }}
              </dd>
            </div>
            <div>
              <dt>引擎 / 版本</dt>
              <dd>{{ selected.instance.engine }} {{ selected.instance.version }}</dd>
            </div>
            <div>
              <dt>数据目录</dt>
              <dd class="mono">{{ selected.instance.data_dir || '—' }}</dd>
            </div>
            <div>
              <dt>绑定版本</dt>
              <dd>v{{ selected.instance.binding_version }}</dd>
            </div>
            <div>
              <dt>所属分片</dt>
              <dd>分片 {{ selected.shard.index + 1 }}</dd>
            </div>
            <div v-if="selected.instance.isolation_reason">
              <dt>隔离原因</dt>
              <dd>{{ selected.instance.isolation_reason }}</dd>
            </div>
          </dl>
        </section>
      </div>
    </div>
  </div>
</template>

<style scoped>
.topology-canvas {
  display: grid;
  grid-template-columns: minmax(0, 2fr) minmax(260px, 1fr);
  gap: 16px;
  align-items: start;
}
.topology-role-label {
  font-size: 12px;
  margin-bottom: 6px;
}
.topology-nodes {
  display: flex;
  flex-wrap: wrap;
  gap: 10px;
}
.topology-node {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: 4px;
  border: 1px solid #dcdfe6;
  border-radius: 8px;
  padding: 10px;
  background: #fff;
  cursor: pointer;
  text-align: left;
  min-width: 190px;
}
.topology-node.node-master {
  border-color: #a0cfff;
  background: #f0f7ff;
}
.topology-node.node-anomaly {
  border-color: #f5dab1;
  background: #fdf6ec;
}
.topology-node.node-selected {
  outline: 2px solid #2563eb;
}
.topology-proxy {
  border: 1px dashed #dcdfe6;
  border-radius: 6px;
  padding: 8px;
}
@media (max-width: 860px) {
  .topology-canvas {
    grid-template-columns: 1fr;
  }
}
</style>
