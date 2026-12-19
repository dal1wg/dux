<script setup lang="ts">
import { useRoute } from 'vue-router';
import StateBlock from './StateBlock.vue';

const route = useRoute();
</script>

<template>
  <div class="page">
    <StateBlock v-if="route.query.reason === 'discovery-disabled'" kind="disabled" message="当前环境未启用发现与拓扑复核。" />
    <StateBlock v-else kind="forbidden" title="无权访问" message="当前账号缺少查看该页面或执行该操作的权限，已拦截直达访问。" />
  </div>
</template>
