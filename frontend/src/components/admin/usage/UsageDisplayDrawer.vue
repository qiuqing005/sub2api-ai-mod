<template>
  <dialog ref="drawer" class="usage-drawer" :aria-label="label('inspect')" @cancel.prevent="emit('close')" @click.self="emit('close')">
    <div class="flex h-full flex-col">
      <header class="flex items-center gap-1 border-b border-gray-200 px-2 py-2 dark:border-dark-700 sm:px-4">
        <button class="sm:hidden" :aria-label="label('back')" @click="emit('close')"><Icon name="arrowLeft" size="sm" /></button>
        <h2 class="text-sm font-semibold sm:text-base">{{ label('inspect') }}</h2>
        <button v-if="settings" :aria-label="label('reportSettings')" :title="label('reportSettings')" @click="emit('settings')">
          <Icon name="cog" size="sm" />
        </button>
        <span class="ml-auto text-xs tabular-nums">{{ index + 1 }} / {{ count }}</span>
        <button :disabled="!index" :aria-label="label('prev')" :title="label('prev')" @click="emit('move', -1)">
          <Icon name="chevronLeft" size="sm" />
        </button>
        <button :disabled="index + 1 >= count" :aria-label="label('next')" :title="label('next')" @click="emit('move', 1)">
          <Icon name="chevronRight" size="sm" />
        </button>
        <button class="max-sm:hidden" :aria-label="label('close')" :title="label('close')" @click="emit('close')">
          <Icon name="x" size="sm" />
        </button>
      </header>
      <div :key="index" class="min-h-0 flex-1 overflow-y-auto overscroll-contain p-3 sm:p-5">
        <slot />
      </div>
    </div>
  </dialog>
</template>

<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import Icon from '@/components/icons/Icon.vue'
import { useDisplayLabels } from './usageDisplayLabels'

defineProps<{ index: number; count: number; settings?: boolean }>()
const emit = defineEmits<{ close: []; move: [delta: number]; settings: [] }>()
const label = useDisplayLabels()
const drawer = ref<HTMLDialogElement>()
onMounted(() => drawer.value?.showModal?.())
onBeforeUnmount(() => drawer.value?.close?.())
</script>

<style scoped>
.usage-drawer {
  @apply bg-white text-left text-sm text-gray-900 shadow-xl dark:bg-dark-900 dark:text-gray-100;
  margin: 0 0 0 auto; max-width: 100%; width: min(680px, 52vw); height: 100dvh; max-height: 100dvh;
  overflow-wrap: anywhere;
}
.usage-drawer::backdrop { background: rgb(15 23 42 / 14%); }
header button { @apply h-8 w-8 shrink-0 place-items-center rounded hover:bg-gray-100 disabled:opacity-30 dark:hover:bg-dark-700; }
header button:not(.sm\:hidden, .max-sm\:hidden) { display: grid; }
header button :deep(svg) { margin: auto; }
@media (max-width: 1119px) { .usage-drawer { width: 100%; } }
</style>
