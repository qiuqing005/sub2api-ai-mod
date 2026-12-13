<template>
  <div class="mr-auto flex gap-1">
    <button v-for="action in ['expand', 'collapse']" :key="action"
      type="button" :data-testid="`${scope}-${action}-all`" :title="t(`admin.accounts.editor.${action}`)"
      :aria-label="t(`admin.accounts.editor.${action}`)"
      class="group flex h-9 items-center gap-1 rounded-md px-2 text-xs text-gray-600 hover:bg-gray-100 dark:text-gray-300 dark:hover:bg-dark-700"
      @click="emit('toggle', action === 'expand')">
      <Icon :name="action === 'expand' ? 'chevronDown' : 'chevronUp'" size="sm"
        class="motion-safe:transition-transform motion-safe:group-active:scale-75"
        :class="action === 'expand' ? 'motion-safe:group-hover:translate-y-0.5' : 'motion-safe:group-hover:-translate-y-0.5'" />
      <span class="hidden sm:inline">{{ t(`admin.accounts.editor.${action}`) }}</span>
    </button>
  </div>
</template>
<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
defineProps<{ scope: 'edit' | 'bulk' }>()
const emit = defineEmits<{ toggle: [open: boolean] }>()
const { t } = useI18n()
</script>
