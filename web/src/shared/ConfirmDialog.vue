<script setup lang="ts">
import { nextTick, ref, watch } from 'vue';

const props = withDefaults(
  defineProps<{
    open: boolean;
    title: string;
    description?: string;
    confirmText?: string;
    cancelText?: string;
    danger?: boolean;
    busy?: boolean;
    confirmDisabled?: boolean;
    confirmationHint?: string;
    showCancel?: boolean;
    showConfirm?: boolean;
  }>(),
  {
    description: '',
    confirmText: '确认',
    cancelText: '取消',
    danger: false,
    busy: false,
    confirmDisabled: false,
    confirmationHint: '',
    showCancel: true,
    showConfirm: true,
  },
);

const emit = defineEmits<{
  (e: 'confirm'): void;
  (e: 'cancel'): void;
}>();

const cancelRef = ref<HTMLButtonElement | null>(null);
const confirmRef = ref<HTMLButtonElement | null>(null);

// Safe default: dangerous confirmations focus "取消" on open.
watch(
  () => props.open,
  async (open) => {
    if (open) {
      await nextTick();
      (cancelRef.value ?? confirmRef.value)?.focus();
    }
  },
  { immediate: true },
);

function onKeydown(event: KeyboardEvent) {
  if (event.key === 'Escape') {
    event.preventDefault();
    if (!props.busy) emit('cancel');
  } else if (event.key === 'Tab') {
    const first = cancelRef.value ?? confirmRef.value;
    const second = confirmRef.value;
    if (!first || !second || first === second) return;
    if (event.shiftKey && document.activeElement === first) {
      event.preventDefault();
      second.focus();
    } else if (!event.shiftKey && document.activeElement === second) {
      event.preventDefault();
      first.focus();
    }
  }
}
</script>

<template>
  <div
    v-if="open"
    class="dialog-backdrop"
    @keydown="onKeydown"
  >
    <div
      class="dialog-panel"
      role="dialog"
      aria-modal="true"
      :aria-label="title"
      data-testid="confirm-dialog"
    >
      <h2 class="dialog-title">{{ title }}</h2>
      <p v-if="description" class="dialog-description" data-testid="dialog-description">{{ description }}</p>
      <p v-if="confirmationHint" class="dialog-hint" data-testid="dialog-hint">{{ confirmationHint }}</p>
      <slot />
      <div class="dialog-actions">
        <button
          v-if="showCancel"
          ref="cancelRef"
          type="button"
          class="btn"
          data-testid="dialog-cancel"
          :disabled="busy"
          @click="emit('cancel')"
        >
          {{ cancelText }}
        </button>
        <button
          v-if="showConfirm"
          ref="confirmRef"
          type="button"
          class="btn"
          :class="danger ? 'btn-danger' : 'btn-primary'"
          data-testid="dialog-confirm"
          :disabled="busy || confirmDisabled"
          @click="emit('confirm')"
        >
          {{ busy ? '提交中…' : confirmText }}
        </button>
      </div>
    </div>
  </div>
</template>

<style scoped>
.dialog-backdrop {
  position: fixed;
  inset: 0;
  background: rgba(0, 0, 0, 0.45);
  display: flex;
  align-items: center;
  justify-content: center;
  z-index: 100;
  padding: 16px;
}
.dialog-panel {
  background: #fff;
  border-radius: 10px;
  max-width: 520px;
  width: 100%;
  padding: 20px;
  box-shadow: 0 12px 32px rgba(0, 0, 0, 0.2);
}
.dialog-title {
  margin: 0 0 8px;
  font-size: 18px;
}
.dialog-description,
.dialog-hint {
  margin: 0 0 12px;
  color: #606266;
  line-height: 1.6;
}
.dialog-hint {
  color: #b88230;
}
.dialog-actions {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
  margin-top: 16px;
}
</style>
