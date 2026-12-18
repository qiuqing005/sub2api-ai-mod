<template>
  <div class="display-grid" :class="{ compact }">
    <div v-if="loading" class="py-10 text-center text-sm" role="status">{{ t('common.loading') }}</div>
    <slot v-else-if="!rows.length" name="empty" />
    <table v-else>
      <caption v-if="compact && sortOptions.length" class="py-1 pr-3 text-right">
        <label class="relative inline-flex min-h-8 items-center gap-1 text-primary-600 dark:text-primary-400">
          {{ label(sortKey) }} · {{ label(direction) }}
          <Icon name="arrowsUpDown" size="xs" />
          <select :aria-label="label('sort')" class="absolute inset-0 w-full opacity-0"
            :value="`${sortKey}:${direction}`" @change="chooseSort">
            <optgroup v-for="k in sortOptions" :key="k" :label="label(k)">
              <option v-for="dir in ['desc','asc']" :key="dir" :value="`${k}:${dir}`">
                {{ label(k) }} · {{ label(dir) }}{{ localKey(k) ? ` · ${label('pageSort')}` : '' }}
              </option>
            </optgroup>
          </select>
        </label>
      </caption>
      <thead>
        <tr>
          <th v-for="keys in stacks" :key="keys[0]" :aria-sort="keys.includes(sortKey) ? direction === 'desc' ? 'descending' : 'ascending' : 'none'">
            <label v-if="latency.includes(keys[0])" class="relative inline-flex h-8 items-center gap-1 focus-within:ring">
              {{ keys.includes(sortKey) ? label(sortKey) : label('latency') }}
              <Icon :name="sortIcon(keys)" size="xs" />
              <select data-latency-sort :aria-label="`${label('latency')} · ${sortLabel}`"
                :title="sortLabel" class="absolute inset-0 w-full cursor-pointer opacity-0"
                :value="keys.includes(sortKey) ? `${sortKey}:${direction}` : ''" @change="chooseSort">
                <option disabled value="">{{ sortLabel }}</option>
                <optgroup v-for="k in keys" :key="k" :label="label(k)">
                  <option v-for="dir in ['desc','asc']" :key="dir" :value="`${k}:${dir}`">{{ label(k) }} · {{ label(dir) }}{{ localKey(k) ? ` · ${label('pageSort')}` : '' }}</option>
                </optgroup>
              </select>
            </label>
            <template v-else>
              <button v-for="k in headings(keys)" :key="k" class="mr-1 inline-flex min-h-8 items-center gap-1"
                :data-sort="k" :disabled="!sortable(k)" :title="localKey(k) ? label('pageSort') : label(k)"
                @click="sort(k, sortKey === k && direction === 'desc' ? 'asc' : 'desc')">
                {{ label(k) }}<Icon v-if="sortable(k)" :name="sortIcon([k])" size="xs" />
              </button>
            </template>
          </th>
          <th v-if="inspect" class="w-8"><span class="sr-only">{{ label('inspect') }}</span></th>
        </tr>
      </thead>
      <tbody>
        <tr v-for="row in rows" :key="row.id" :data-row="row.id" :aria-selected="selected === row.id"
          :class="inspect && 'cursor-pointer'" @click="openRow($event, row)">
          <td v-for="keys in stacks" :key="keys[0]" :class="{ 'record-line': keys === line }">
            <div v-if="latency.includes(keys[0])" class="latency-cell" :style="bar(row, keys)">
              <template v-for="k in keys" :key="k">
                <span class="metric-name" :title="k === 'upload' ? t('usage.bodyReadHint') : k === 'speed' ? t('usage.outputTpsHint') : undefined">{{ label(k) }}</span>
                <span :data-field="k" :class="health(row, k)" :data-testid="k === 'upload' ? 'body-read' : k === 'speed' ? 'output-tps' : undefined">{{ cellValue(row, k) }}</span>
              </template>
            </div>
            <div v-else class="cell-stack">
              <span v-if="compact && keys !== line" class="metric-name">{{ headings(keys).map(label).join(' / ') }}</span>
              <div v-for="(k,i) in keys" :key="k" class="cell-pair">
                <span v-if="i && sub[k] && keys !== line" class="metric-name">{{ label(sub[k]) }}</span>
                <div :data-field="k" :title="label(k)" class="min-w-0">
                  <slot :name="`cell-${slots[k] ?? k}`" :row="row" :value="k === 'at' ? row.created_at : undefined">
                    <span :class="{ 'font-semibold text-primary-600 dark:text-primary-400': k === 'rate' }">{{ format(row, k) }}</span>
                  </slot>
                </div>
              </div>
            </div>
          </td>
          <td v-if="inspect" class="inspect-action">
            <button :aria-label="`${label('inspect')} ${row.id}`" :title="label('inspect')" class="p-1 text-primary-600"
              @click.stop="selected = row.id"><Icon name="chevronRight" size="sm" /></button>
          </td>
        </tr>
      </tbody>
    </table>
    <UsageDisplayDrawer v-if="inspect && current" :index="index" :count="rows.length" :settings="reportSettings"
      @settings="emit('settings')" @close="selected = null" @move="selected = rows[index + $event].id">
      <slot :key="current.id" name="diagnosis" :row="current" :close="close" />
    </UsageDisplayDrawer>
  </div>
</template>

<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import { durationSeverity, firstTokenSeverity, LATENCY_TEXT_CLASSES } from '@/utils/latencyHealth'
import { errorSlots, latency, preset, slotKeys } from './usageDisplay'
import { cellValue, columnsFor, metric, numericKeys, type RecordRow } from './usageDisplayRows'
import { useDisplayLabels } from './usageDisplayLabels'
import UsageDisplayDrawer from './UsageDisplayDrawer.vue'

defineOptions({ inheritAttrs: false })
const props = defineProps<{
  display: string[]; data: RecordRow[]; loading?: boolean; errors?: boolean; inspect?: boolean; reportSettings?: boolean; serverSideSort?: boolean
}>()
type Direction = 'asc' | 'desc'
const emit = defineEmits<{ sort: [key: string, order: Direction]; settings: [] }>()
const label = useDisplayLabels()
const { t } = useI18n()
const slots = computed<Record<string, string>>(() => props.errors ? errorSlots : slotKeys)
const desktop = window.matchMedia('(min-width: 1120px)')
const compact = ref(!desktop.matches)
function resize() { compact.value = !desktop.matches }
desktop.addEventListener('change', resize)
onUnmounted(() => desktop.removeEventListener('change', resize))
const selected = ref<number | null>(null)
const sortKey = ref('at')
const direction = ref<Direction>('desc')
const serverSort = ref({ key: 'at', direction: 'desc' as Direction })
const daily = preset('usage').order.join()
const line = ['at', 'ip', 'type', 'billing', 'retry', 'retryTime']
const stacks = computed(() => {
  if (!compact.value || props.errors || props.display.join() !== daily) return columnsFor(props.display)
  return [line, ...columnsFor(props.display.filter(k => !line.includes(k)))]
})
const sub: Record<string, string> = {
  keyName: 'key', uncached: 'in', output: 'out', cacheTokens: 'read', cacheWrite: 'write', accountCost: 'account', standardCost: 'standard',
}
function headings(keys: string[]) {
  return keys.filter((k, i) => !i || (!sub[k] && !(keys[0] === 'retry' && k === 'retryTime')))
}
const latencyKeys: Record<string, string> = { upload: 'body_read_ms', first: 'first_token_ms', total: 'duration_ms', speed: 'output_tps' }
const serverLatency = computed(() => props.serverSideSort && !props.errors)
const sortLabel = computed(() => label(serverLatency.value ? 'sort' : 'pageSort'))
const localKey = (k: string) => numericKeys.includes(k) && !(serverLatency.value && latency.includes(k))
const sortable = (k: string) => numericKeys.includes(k) || k === 'at' || k === 'model' || (props.errors && k === 'status')
const sortOptions = computed(() => props.display.filter(sortable))
const sortIcon = (keys: string[]) => !keys.includes(sortKey.value) ? 'arrowsUpDown' : direction.value === 'asc' ? 'arrowUp' : 'arrowDown'
function chooseSort(event: Event) {
  const [key, dir] = (event.target as HTMLSelectElement).value.split(':')
  sort(key, dir as Direction)
}
function sort(key: string, dir: Direction) {
  sortKey.value = key
  direction.value = dir
  if (!localKey(key)) {
    serverSort.value = { key, direction: dir }
    emit('sort', latencyKeys[key] ?? slots.value[key] ?? key, dir)
  }
}
const rows = computed(() => {
  const key = sortKey.value
  if (!localKey(key)) return props.data
  const sign = direction.value === 'asc' ? 1 : -1
  return props.data.map(row => ({ row, value: metric(row, key) }))
    .sort(({ value: a }, { value: b }) => a == null ? Number(b != null) : b == null ? -1 : (a - b) * sign)
    .map(item => item.row)
})
const index = computed(() => rows.value.findIndex(r => r.id === selected.value))
const current = computed(() => rows.value[index.value])
function close() { selected.value = null }
function openRow(event: MouseEvent, row: RecordRow) {
  if (!props.inspect || (event.target as Element).closest('button, a, input, select, .cursor-help') || window.getSelection()?.toString()) return
  selected.value = row.id
}
function format(row: RecordRow, k: string) {
  const value = cellValue(row, k)
  return typeof value === 'boolean' ? t(value ? 'common.yes' : 'common.no') : value
}
const colors = { good: '#10b981', warn: '#fbbf24', slow: '#f97316', critical: '#ef4444' }
function severity(row: RecordRow, key: string) {
  const n = metric(row, key)
  return n == null ? null : key === 'first' ? firstTokenSeverity(n) : key === 'total' ? durationSeverity(n) : null
}
function health(row: RecordRow, key: string) {
  const band = severity(row, key)
  return band && LATENCY_TEXT_CLASSES[band]
}
function bar(row: RecordRow, keys: string[]) {
  const first = keys.includes('first') && severity(row, 'first')
  const total = keys.includes('total') && severity(row, 'total')
  const top = first && colors[first]
  const bottom = total && colors[total]
  return { '--top': top || bottom || '#94a3b8', '--bottom': bottom || top || '#94a3b8' }
}
watch(() => props.display, keys => {
  if (serverLatency.value && latency.includes(serverSort.value.key) && !keys.includes(serverSort.value.key)) {
    sort('at', 'desc')
    return
  }
  if (localKey(sortKey.value) && !keys.includes(sortKey.value)) {
    sortKey.value = serverSort.value.key
    direction.value = serverSort.value.direction
  }
})
watch([() => props.data, () => props.inspect, () => props.loading], close)
</script>

<style scoped>
.display-grid { @apply relative max-w-full overflow-x-auto text-xs text-gray-800 dark:text-gray-200; font-variant-numeric: tabular-nums; }
table { width: 100%; text-align: left; }
th, td { @apply border-b border-gray-100 px-1.5 py-2.5 dark:border-dark-700; }
th { @apply whitespace-nowrap bg-gray-50 py-1 font-medium text-gray-500 dark:bg-dark-800 dark:text-gray-300; }
th button:disabled { cursor: default; }
th [data-sort]:enabled:hover, th[aria-sort]:not([aria-sort=none]) { @apply text-primary-600 dark:text-primary-400; }
tbody tr:hover { @apply bg-gray-50 dark:bg-dark-700/40; }
tbody tr[aria-selected=true] { @apply bg-primary-50 dark:bg-primary-900/40; }
.cell-stack { display: grid; gap: 3px; overflow-wrap: anywhere; min-width: 4.25rem; }
.cell-stack :deep(.text-sm) { font-size: 12px; line-height: 16px; }
.cell-pair { display: flex; align-items: baseline; gap: 5px; }
.cell-pair:has([data-field=cost], [data-field=accountCost], [data-field=standardCost], [data-field=retryTime], [data-field=ip]) { white-space: nowrap; }
[data-field=user] { min-width: 8rem; }
[data-field=user] :deep(button) { text-align: left; }
[data-field=model] { min-width: 7rem; }
.metric-name { @apply shrink-0 text-gray-500 dark:text-gray-400; }
.latency-cell {
  display: inline-grid; grid-template-columns: max-content max-content; position: relative;
  gap: 2px 8px; padding-left: 12px; text-align: left; line-height: 16px; white-space: nowrap;
}
.latency-cell::before { content: ''; position: absolute; inset: 0 auto 0 0; width: 4px; border-radius: 4px; background: linear-gradient(to bottom, var(--top) 40%, var(--bottom) 60%); }
.compact table, .compact tbody, .compact caption { display: block; }
.compact thead { display: none; }
.compact tbody tr {
  @apply relative grid grid-cols-2 gap-x-3 gap-y-2 border-b border-gray-200 p-3 dark:border-dark-600;
}
.compact td { @apply min-w-0 border-0 p-0; }
.compact td.record-line { @apply col-span-2 border-b border-gray-100 pb-2 pr-6 dark:border-dark-700; }
.compact .record-line .cell-stack { display: flex; flex-wrap: wrap; align-items: center; gap: 4px 8px; }
.compact .inspect-action { position: absolute; right: 6px; top: 8px; }
.compact tr:not(:has(.record-line)) td:nth-child(2) { padding-right: 16px; }
.compact .cell-pair { white-space: normal; }
.compact .cell-stack, .compact [data-field] { min-width: 0; max-width: 100%; }
.compact .cell-stack :deep(.truncate) { white-space: normal; overflow-wrap: anywhere; }
.compact .cell-stack :deep(.whitespace-nowrap) { white-space: normal; }
@media (max-width: 359px) {
  .compact tbody tr { gap: 6px; padding: 8px; }
  .latency-cell { font-size: 11px; gap: 2px 4px; padding-left: 8px; }
}
</style>
