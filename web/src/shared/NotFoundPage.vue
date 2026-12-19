<script setup lang="ts">
import StateBlock from './StateBlock.vue';
</script>

<template>
  <div class="page">
    <StateBlock kind="disabled" title="页面不存在或未启用" message="该地址不存在，或当前部署版本未启用对应功能。" />
  </div>
</template>
