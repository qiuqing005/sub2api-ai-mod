<template>
  <div class="space-y-3 py-4 text-sm text-gray-800 dark:text-gray-100" data-testid="memory-settings">
    <dl v-if="stats?.resources && !failed" data-testid="resource-status"
      class="grid gap-3 border-b border-gray-100 pb-4 text-xs sm:grid-cols-2 dark:border-dark-700">
      <div>
        <dt class="text-gray-500 dark:text-gray-400">{{ label('backgroundTasks') }}</dt>
        <dd class="mt-1 font-medium">{{ label(`policy_${stats.resources.strategy}`) }}</dd>
        <dd v-if="stats.resources.disk_busy" class="mt-1 text-amber-700 dark:text-amber-400">{{ label('diskBusy') }}</dd>
      </div>
      <div>
        <dt class="text-gray-500 dark:text-gray-400">{{ label('jsonCore') }}</dt>
        <dd class="mt-1 font-medium" :class="{ 'text-amber-700 dark:text-amber-400': stats.resources.rust === 'fallback' }">
          {{ label(`core_${stats.resources.rust}`) }}
        </dd>
        <dd v-if="stats.resources.rust === 'active'" class="mt-1 break-words tabular-nums text-gray-500 dark:text-gray-400">
          {{ t('admin.settings.extensions.pool.coreCounts', stats.resources) }}
        </dd>
      </div>
    </dl>
    <div class="flex flex-wrap items-center justify-between gap-3">
      <div>
        <h4 id="body-budget-label" class="font-medium">{{ label('budget') }}</h4>
        <p v-if="stats" class="mt-1 text-xs tabular-nums text-gray-500 dark:text-gray-400">
          {{ label('active') }} {{ bytes(stats.used_bytes) }} / {{ limit(stats.limit_bytes) }}
        </p>
      </div>
      <div role="group" aria-labelledby="body-budget-label"
        class="grid w-full grid-cols-3 rounded-lg bg-gray-100 p-1 sm:w-auto dark:bg-dark-700">
        <button v-for="mode in modes" :key="mode" type="button" :data-testid="`budget-${mode}`"
          class="rounded-md px-3 py-1.5 text-xs font-medium transition-colors"
          :class="model.budget_mode === mode
            ? 'bg-white text-primary-700 shadow-sm dark:bg-dark-800 dark:text-primary-300'
            : 'text-gray-500 hover:text-gray-800 dark:text-gray-400 dark:hover:text-gray-100'"
          :aria-pressed="model.budget_mode === mode" @click="model.budget_mode = mode">
          {{ label(mode) }}
        </button>
      </div>
    </div>
    <p v-if="model.budget_mode === 'off'" class="text-xs text-amber-700 dark:text-amber-400">{{ label('offHint') }}</p>
    <p v-else-if="model.budget_mode === 'auto'" class="text-xs text-gray-500 dark:text-gray-400">
      {{ label('autoHint') }} <span v-if="stats" class="tabular-nums">{{ limit(stats.startup_bytes) }}</span>
    </p>
    <ExpandablePanel :open="model.budget_mode === 'custom'" fieldset>
      <label class="flex flex-wrap items-center justify-between gap-2 text-xs">
        {{ label('budget_mib') }}
        <input v-model.number="model.budget_mib" type="number" min="1" max="1048576" step="1"
          required data-testid="budget-mib" class="input input-sm w-36 tabular-nums" />
      </label>
    </ExpandablePanel>

    <h4 class="border-t border-gray-100 pt-4 font-medium dark:border-dark-700">{{ label('title') }}</h4>
    <div v-for="key in switches" :key="key" class="flex items-center justify-between gap-4">
      <div>
        <label :for="`disk-${key}`" class="font-medium">{{ label(key) }}</label>
        <p class="mt-0.5 text-xs text-gray-500 dark:text-gray-400">{{ label(`${key}Hint`) }}</p>
      </div>
      <Toggle :id="`disk-${key}`" v-model="model[key]" :aria-label="label(key)" :data-testid="`disk-${key}`" />
    </div>
    <div class="grid gap-3 sm:grid-cols-3">
      <label v-for="key in fields" :key="key" class="min-w-0 text-xs">
        {{ label(key) }}
        <input v-model.number="model[key]" type="number" min="1" max="1048576" step="1" required
          :data-testid="`disk-${key}`" :disabled="key === 'extra_mib' && !model.allow_overflow"
          class="input input-sm mt-1 w-full tabular-nums disabled:opacity-50" />
      </label>
    </div>
    <div class="flex flex-wrap items-center justify-between gap-2 border-t border-gray-100 pt-3 dark:border-dark-700">
      <h4 class="font-medium">{{ label('stats') }}</h4>
      <div class="flex items-center gap-2 text-xs text-gray-500 dark:text-gray-400">
        <span v-if="failed" role="status" class="text-amber-700 dark:text-amber-400">{{ label('error') }}</span>
        <span v-else-if="stats" :class="{ 'text-amber-700 dark:text-amber-400': stats.disk.state === 'unavailable' }">
          {{ label(stats.disk.state) }}
        </span>
        <button type="button" class="rounded p-1.5 hover:bg-gray-100 dark:hover:bg-dark-700"
          :title="label('refresh')" :aria-label="label('refresh')" :disabled="loading" @click="refresh()">
          <Icon name="refresh" size="sm" :class="{ 'animate-spin': loading }" />
        </button>
      </div>
    </div>
    <dl v-if="stats && !failed" class="grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-5">
      <div v-for="key in metrics" :key="key" class="min-w-0">
        <dt class="text-xs text-gray-500 dark:text-gray-400">{{ label(key) }}</dt>
        <dd class="mt-1 break-words font-medium tabular-nums">
          {{ key === 'fallbacks' ? stats.disk[key].toLocaleString() : bytes(stats.disk[key]) }}
        </dd>
      </div>
    </dl>
  </div>
</template>

<script setup lang="ts">
import { onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { adminAPI } from '@/api'
import type { MemorySettings, MemoryStats } from '@/api/admin/settings'
import Toggle from '@/components/common/Toggle.vue'
import ExpandablePanel from '@/components/common/ExpandablePanel.vue'
import Icon from '@/components/icons/Icon.vue'

const model = defineModel<MemorySettings>({ required: true })
const props = defineProps<{ revision: number }>()
const { t } = useI18n()
const label = (key: string) => t(`admin.settings.extensions.pool.${key}`)
const modes = ['auto', 'custom', 'off'] as const
const switches = ['preallocate', 'allow_overflow'] as const
const fields = ['disk_mib', 'extra_mib', 'min_free_mib'] as const
const metrics = ['locked_bytes', 'used_bytes', 'overflow_bytes', 'peak_bytes', 'fallbacks'] as const
const stats = ref<MemoryStats>()
const loading = ref(false)
const failed = ref(false)
let controller: AbortController | undefined
let timer: ReturnType<typeof setTimeout> | undefined

function bytes(value: number) {
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB']
  let i = 0
  while (value >= 1024 && i < units.length - 1) {
    value /= 1024
    i++
  }
  return `${Number(value.toFixed(2))} ${units[i]}`
}

function limit(value: number) {
  return value === 0 ? label('off') : bytes(value)
}

async function refresh() {
  clearTimeout(timer)
  controller?.abort()
  const current = new AbortController()
  controller = current
  loading.value = true
  try {
    const data = await adminAPI.settings.getMemoryStats(current.signal)
    if (!current.signal.aborted) {
      stats.value = data
      failed.value = false
    }
  } catch {
    if (!current.signal.aborted) {
      stats.value = undefined
      failed.value = true
    }
  } finally {
    if (!current.signal.aborted) {
      loading.value = false
      timer = setTimeout(refresh, stats.value?.disk.state === 'preparing' ? 2000 : 15000)
    }
  }
}

function stop() {
  clearTimeout(timer)
  controller?.abort()
}

function visibilityChanged() {
  if (document.hidden) stop()
  else void refresh()
}

watch(() => props.revision, visibilityChanged, { immediate: true })
document.addEventListener('visibilitychange', visibilityChanged)
onUnmounted(() => {
  document.removeEventListener('visibilitychange', visibilityChanged)
  stop()
})
</script>
