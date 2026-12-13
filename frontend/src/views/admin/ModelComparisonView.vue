<template>
  <AppLayout>
    <section class="min-w-0 space-y-4" aria-labelledby="comparison-title">
      <header class="flex flex-wrap items-start justify-between gap-3">
        <div>
          <h1 id="comparison-title" class="text-xl font-semibold">{{ t('nav.modelComparison') }}</h1>
          <p class="mt-1 text-sm text-gray-500 dark:text-dark-400">{{ label('scope') }}</p>
          <p v-if="quotedAt" class="text-xs text-gray-500 dark:text-dark-400">{{ label('asOf') }}: {{ new Date(quotedAt).toLocaleString(locale) }}</p>
        </div>
        <div class="flex gap-2">
          <button type="button" class="btn btn-secondary" :title="t('common.refresh')" :aria-label="t('common.refresh')" :disabled="loading" @click="load"><Icon name="refresh" size="sm" /></button>
          <button type="button" class="btn btn-secondary" :title="t('common.export')" :aria-label="t('common.export')" :disabled="!rows.length || loading" @click="download"><Icon name="download" size="sm" /></button>
        </div>
      </header>
      <div class="grid grid-cols-2 gap-3 md:grid-cols-5">
        <label class="col-span-2 text-sm md:col-span-1">{{ label('model') }}<input v-model.trim="search" type="search" class="input" /></label>
        <label class="min-w-0 text-sm">{{ label('platform') }}<select v-model="platform" :aria-label="label('platform')" class="input"><option value="">{{ label('all') }}</option><option v-for="v in platforms" :key="v">{{ v }}</option></select></label>
        <label class="min-w-0 text-sm">{{ label('group') }}<select v-model="group" :aria-label="label('group')" class="input"><option value="">{{ label('all') }}</option><option v-for="g in groups" :key="g.id" :value="String(g.id)">{{ g.name }}</option></select></label>
        <label class="min-w-0 text-sm">{{ label('mode') }}<select v-model="mode" :aria-label="label('mode')" class="input"><option v-for="v in modes" :key="v" :value="v">{{ label(v) }}</option></select></label>
        <label class="min-w-0 text-sm">{{ label('metric') }}<select v-model="metric" :aria-label="label('metric')" class="input" :disabled="mode !== 'token'"><option v-for="v in metrics" :key="v" :value="v">{{ label(v) }}</option></select></label>
      </div>
      <p v-if="error" role="alert" class="text-sm text-red-700 dark:text-red-300">{{ label(error) }}</p>
      <p v-else-if="loading" role="status">{{ t('common.loading') }}</p>
      <p v-else-if="!rows.length" role="status">{{ label('empty') }}</p>
      <template v-else>
        <div class="overflow-x-auto" tabindex="0" :aria-label="t('nav.modelComparison')">
          <table class="w-full text-left text-sm tabular-nums">
            <thead><tr class="border-b dark:border-dark-700"><th v-for="c in columns" :key="c" class="px-2 py-2" :class="['rate','price','delta'].includes(c) && 'text-right'" scope="col">{{ label(c) }}</th></tr></thead>
            <tbody><tr v-for="r in pageRows" :key="r.key" class="border-b border-gray-100 dark:border-dark-700">
              <th scope="row" class="px-2 py-2 font-medium">{{ r.model }}<small class="block text-gray-500 dark:text-dark-400">{{ r.platform }}</small></th>
              <td class="px-2">{{ r.group }}</td><td class="px-2">{{ r.tier || label('base') }}<small v-if="r.basis" class="block">{{ label(r.basis) }}</small></td>
              <td class="px-2 text-right">{{ r.rate == null ? '—' : `${r.rate}×` }}</td>
              <td class="whitespace-nowrap px-2 text-right font-medium">{{ formatScaled(r.price, 1) }}</td>
              <td class="whitespace-nowrap px-2 text-right">{{ formatScaled(r.delta, 1) }}</td>
            </tr></tbody>
          </table>
        </div>
        <footer class="flex items-center justify-end gap-3 text-sm">
          <span class="mr-auto">{{ t('priceComparison.rows', {n: rows.length}) }}</span>
          <button class="btn btn-secondary" :aria-label="label('previous')" :title="label('previous')" :disabled="page === 1" @click="page--"><Icon name="chevronLeft" size="sm" /></button>
          {{ page }} / {{ pages }}
          <button class="btn btn-secondary" :aria-label="label('next')" :title="label('next')" :disabled="page >= pages" @click="page++"><Icon name="chevronRight" size="sm" /></button>
        </footer>
      </template>
    </section>
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { saveAs } from 'file-saver'
import AppLayout from '@/components/layout/AppLayout.vue'
import Icon from '@/components/icons/Icon.vue'
import { apiClient } from '@/api/client'
import type { ModelPlazaGroup } from '@/api/modelPlaza'
import { buildComparison, comparisonCSV, priceFields, type PriceField } from '@/utils/modelComparison'
import { formatScaled } from '@/utils/pricing'

const { t, locale } = useI18n()
const label = (k: string) => t(`priceComparison.${k}`)
const modes = ['token', 'per_request', 'image', 'video'] as const
const columns = ['model','group','tier','rate','price','delta']
const groups = ref<ModelPlazaGroup[]>([]), quotedAt = ref(''), loading = ref(false), error = ref('')
const platform = ref(''), group = ref(''), mode = ref<typeof modes[number]>('token'), search = ref(''), page = ref(1)
const metric = ref<PriceField>('input_price')
const metrics = computed(() => mode.value === 'token' ? priceFields.filter(f => f !== 'per_request_price') : ['per_request_price'] as const)
watch(mode, v => { metric.value = v === 'token' ? 'input_price' : 'per_request_price' }, {flush:'sync'})
const platforms = computed(() => [...new Set(groups.value.flatMap(g => g.models.map(m => m.platform)))].sort())
const quotes = computed(() => buildComparison(groups.value, metric.value))
const rows = computed(() => quotes.value.filter(r => r.mode === mode.value && (!platform.value || r.platform === platform.value) &&
  (!group.value || String(r.groupId) === group.value) && r.model.toLowerCase().includes(search.value.toLowerCase())))
const pages = computed(() => Math.max(1, Math.ceil(rows.value.length / 50)))
const pageRows = computed(() => rows.value.slice((page.value - 1) * 50, page.value * 50))
watch([search, group, platform, mode, metric, groups], () => { page.value = 1 })
let active: AbortController | undefined
async function load() {
  active?.abort()
  const ctrl = new AbortController()
  active = ctrl
  loading.value = true; error.value = ''; groups.value = []; quotedAt.value = ''
  try {
    const { data } = await apiClient.get<{groups: ModelPlazaGroup[]; quoted_at: string}>('/admin/model-comparison', {signal: ctrl.signal})
    if (!ctrl.signal.aborted) { groups.value = data.groups; quotedAt.value = data.quoted_at }
  } catch (e) {
    const err = e as { status?: number; response?: {status?: number} }
    if (!ctrl.signal.aborted) error.value = (err.status ?? err.response?.status) === 403 ? 'denied' : 'failed'
  } finally { if (active === ctrl) loading.value = false }
}
function download() {
  saveAs(new Blob([comparisonCSV(rows.value, quotedAt.value)], { type: 'text/csv;charset=utf-8;' }), 'group-price-comparison.csv')
}
onMounted(load)
onBeforeUnmount(() => active?.abort())
</script>
