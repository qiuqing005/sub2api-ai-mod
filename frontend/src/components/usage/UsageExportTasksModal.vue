<template>
  <BaseDialog :show="show" :title="t('usage.exportTasks.title')" @close="$emit('close')">
    <div class="flex flex-wrap items-center gap-2">
      <slot />
      <button class="btn btn-secondary ml-auto" type="button" :disabled="loading" :title="t('common.refresh')" @click="$emit('refresh')">
        <Icon name="refresh" size="sm" />
      </button>
    </div>
    <p class="my-3 text-xs text-gray-500">{{ t('usage.exportTasks.asyncNotice') }}</p>
    <p v-if="!jobs.length" data-testid="usage-export-tasks-empty" class="py-5 text-center text-sm">{{ loading ? t('common.loading') : t('usage.exportTasks.emptyTitle') }}</p>
    <ul class="divide-y divide-gray-200 dark:divide-dark-600">
      <li v-for="job in jobs" :key="job.id" class="flex items-center justify-between gap-3 py-3 text-sm">
        <div class="min-w-0">
          <div class="break-all font-medium">{{ job.file_name }}</div>
          <div class="text-xs text-gray-500">
            #{{ job.id }} · {{ t(`usage.exportTasks.status.${job.status}`) }} · {{ job.processed_rows }}
            <span v-if="job.file_size_bytes"> · {{ (job.file_size_bytes/1048576).toFixed(2) }} MB</span>
            <span v-if="job.truncated" class="text-amber-600">{{ t('usage.exportTasks.truncatedBadge') }}</span>
            <div v-if="job.expires_at && job.status==='completed'">{{ t('usage.exportTasks.expiresAt',{time:new Date(job.expires_at).toLocaleString()}) }}</div>
            <div v-if="job.error_message" class="text-red-500">{{ job.error_message }}</div>
          </div>
        </div>
        <button v-if="job.status==='completed'" :data-testid="`usage-export-task-download-${job.id}`" class="btn btn-secondary" type="button" :disabled="downloadingIds?.includes(job.id)" :title="t('usage.exportTasks.download')" @click="$emit('download', job)"><Icon name="download" size="sm" /></button>
        <button v-else-if="['pending','running'].includes(job.status)" :data-testid="`usage-export-task-cancel-${job.id}`" class="btn btn-secondary" type="button" :disabled="cancelingId===job.id" @click="$emit('cancel',job)">{{ t('common.cancel') }}</button>
      </li>
    </ul>
  </BaseDialog>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Icon from '@/components/icons/Icon.vue'
import type { UsageExportJob } from '@/api/usage'
const { t } = useI18n()
defineProps<{show:boolean; jobs:UsageExportJob[]; loading:boolean; downloadingIds?:number[]; cancelingId?:number|null}>()
defineEmits<{close:[]; refresh:[]; download:[job:UsageExportJob]; cancel:[job:UsageExportJob]}>()
</script>
