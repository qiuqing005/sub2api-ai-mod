<template>
  <div ref="menu" class="relative" @keydown.esc="closeMenu">
    <button ref="trigger" type="button" class="btn btn-secondary" data-testid="usage-export-trigger" :aria-expanded="expanded" @click="expanded = !expanded">
      <Icon name="download" size="sm" /><span class="max-sm:sr-only">{{ t('common.export') }}</span>
      <span v-if="activeCount" class="text-primary-600 tabular-nums">{{ activeCount }}</span>
      <Icon name="chevronDown" size="xs" class="max-sm:hidden" />
    </button>
    <div v-show="expanded" class="absolute right-0 z-50 mt-1 w-52 max-w-[80vw] rounded-lg border border-gray-200 bg-white p-1 text-sm shadow-lg dark:border-dark-600 dark:bg-dark-800">
      <div class="px-3 py-1.5 text-xs text-gray-500">{{ t(disabled ? 'usage.workbench.changed' : 'usage.workbench.immediate') }}</div>
      <button v-for="format in formats" :key="format" type="button" class="menu-option"
        :disabled="disabled || exporting" @click="expanded = false; emit('immediate', format)">
        <Icon name="document" size="sm" />{{ t(format === 'csv' ? 'usage.exportCsv' : 'usage.exportExcel') }}
      </button>
      <div class="my-1 border-t border-gray-100 dark:border-dark-600"></div>
      <button type="button" class="menu-option" @click="expanded = false; openModal()">
        <Icon name="clock" size="sm" />{{ t('usage.exportTasks.title') }}{{ activeCount ? ` (${activeCount})` : '' }}
      </button>
    </div>
  </div>
  <UsageExportTasksModal :show="modalOpen" :jobs="jobs" :loading="loadingJobs" :canceling-id="cancelingId" :downloading-ids="downloadingIds"
    @close="closeModal" @cancel="cancelJob" @download="triggerDownload" @refresh="refreshJobs()">
    <button v-for="fmt in formats" :key="fmt" type="button" class="btn btn-primary" :disabled="creating || disabled" @click="startExport(fmt,fmt)">
      {{ fmt.toUpperCase() }}
    </button>
  </UsageExportTasksModal>
</template>

<script setup lang="ts">
import { ref } from 'vue'
import { onClickOutside } from '@vueuse/core'
import { useI18n } from 'vue-i18n'
import { useAppStore } from '@/stores/app'
import { apiClient } from '@/api/client'
import { useAsyncUsageExport } from '@/composables/useAsyncUsageExport'
import type { UsageExportFormat, UsageExportJob } from '@/api/usage'
import Icon from '@/components/icons/Icon.vue'
import UsageExportTasksModal from './UsageExportTasksModal.vue'

const props = defineProps<{scope:'admin'|'user'; filters:()=>object; exporting?: boolean; disabled?: boolean}>()
const emit = defineEmits<{ immediate: [format: UsageExportFormat] }>()
const menu = ref<HTMLElement>()
const trigger = ref<HTMLButtonElement>()
const expanded = ref(false)
function closeMenu() { expanded.value = false; trigger.value?.focus() }
onClickOutside(menu, () => { expanded.value = false })
const { t, locale } = useI18n()
const app = useAppStore()
const formats = ['csv','xlsx'] as const
const path = props.scope === 'admin' ? '/admin/usage/exports' : '/usage/exports'
const { modalOpen,jobs,loadingJobs,cancelingId,downloadingIds,activeCount,creating,openModal,closeModal,cancelJob,triggerDownload,refreshJobs,startExport } =
  useAsyncUsageExport<UsageExportFormat>({
    scopeKey: props.scope, t: (key,params) => t(key,params || {}),
    onNotify: { info: app.showInfo, warning: app.showWarning, error: app.showError, success: app.showSuccess },
    createJob: async format => (await apiClient.post<UsageExportJob>(path,{
      ...props.filters(),format,locale:locale.value,timezone:Intl.DateTimeFormat().resolvedOptions().timeZone
    })).data,
    listJobs: async limit => (await apiClient.get<{items:UsageExportJob[]}>(path,{params:{limit}})).data.items || [],
    cancelJob: async id => (await apiClient.post<UsageExportJob>(`${path}/${id}/cancel`)).data,
    downloadJob: async id => (await apiClient.get<Blob>(`${path}/${id}/download`,{responseType:'blob'})).data
  })
</script>

<style scoped>
.menu-option {
  @apply flex w-full items-center gap-2 rounded-md px-3 py-2 text-left hover:bg-gray-100 disabled:opacity-50 dark:hover:bg-dark-700;
}
</style>
