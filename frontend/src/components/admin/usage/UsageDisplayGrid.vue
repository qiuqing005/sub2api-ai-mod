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
          <th v-for="(keys, i) in stacks" :key="keys[0]" :data-column="keys[0]"
            :aria-sort="keys.includes(sortKey) ? direction === 'desc' ? 'descending' : 'ascending' : 'none'"
            :draggable="stacks.length > 1" :class="dropClass(i)"
            @dragstart="startDrag($event, i)" @dragover="overColumn($event, i)" @drop.prevent="dropColumn(i)" @dragend="clearDrag">
            <button v-if="stacks.length > 1" type="button" class="grip" :title="`${label('moveColumn')} · ${label(keys[0])}`"
              :aria-label="`${label('moveColumn')} · ${label(keys[0])}`"
              @keydown.left.prevent="moveColumn(i, i - 1)" @keydown.right.prevent="moveColumn(i, i + 1)">
              <Icon name="menu" size="xs" />
            </button>
            <label v-if="groupSort(keys)" class="relative inline-flex h-8 items-center gap-1 focus-within:ring">
              {{ keys.includes(sortKey) ? label(sortKey) : label(groupTitle(keys)) }}
              <Icon :name="sortIcon(keys)" size="xs" />
              <select :data-latency-sort="latency.includes(keys[0]) ? '' : undefined" :aria-label="`${label(groupTitle(keys))} · ${sortLabel}`"
                :title="localKey(keys[0]) ? label('pageSort') : sortLabel" class="absolute inset-0 w-full cursor-pointer opacity-0"
                :value="keys.includes(sortKey) ? `${sortKey}:${direction}` : ''" @change="chooseSort">
                <option disabled value="">{{ sortLabel }}</option>
                <optgroup v-for="k in keys" :key="k" :label="label(k)">
                  <option v-for="dir in ['desc','asc']" :key="dir" :value="`${k}:${dir}`">{{ label(k) }} · {{ label(dir) }}{{ localKey(k) ? ` · ${label('pageSort')}` : '' }}</option>
                </optgroup>
              </select>
            </label>
            <template v-else>
              <template v-for="k in headings(keys)" :key="k">
                <span v-if="(k === 'username' || k === 'user') && keys.includes('user') && keys.includes('username')"
                  class="mr-1 inline-flex min-h-8 cursor-grab items-center focus-visible:ring-2" tabindex="0"
                  :data-field-grip="k" draggable="true" :title="`${label('moveColumn')} · ${label(k)}`"
                  @dragstart.stop="startDrag($event, i, k)"
                  @keydown.left.prevent="moveColumn(i, i - 1, k)" @keydown.right.prevent="moveColumn(i, i + 1, k)">
                  {{ label(k) }}
                </span>
                <button v-else class="mr-1 inline-flex min-h-8 items-center gap-1"
                  :data-sort="k" :disabled="!sortable(k)" :title="localKey(k) ? label('pageSort') : label(k)"
                  @click="sort(k, sortKey === k && direction === 'desc' ? 'asc' : 'desc')">
                  {{ label(k) }}<Icon v-if="sortable(k)" :name="sortIcon([k])" size="xs" />
                </button>
              </template>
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
            <div v-else-if="tokenFields.includes(keys[0])" class="token-stack">
              <div v-for="pair in tokenRows" :key="pair[0]" class="token-line">
                <div v-for="k in pair" :key="k" class="token-value" :title="label(k)" :data-token="k">
                  <Icon v-if="tokenIcons[k]" :name="tokenIcons[k]" size="xs" :aria-label="label(k)" />
                  <span v-else-if="k === 'inTokens'" class="metric-name">{{ label('in') }}</span>
                  <div :data-field="k">
                    <slot :name="`cell-${k}`" :row="row">{{ format(row, k) }}</slot>
                  </div>
                </div>
              </div>
            </div>
            <div v-else class="cell-stack">
              <span v-if="compact && keys !== line" class="metric-name">{{ headings(keys).map(label).join(' / ') }}</span>
              <div v-for="(k,i) in bodyKeys(keys)" :key="k" class="cell-pair">
                <span v-if="(i || (costFields.includes(k) && keys.length > 1)) && sub[k] && keys !== line" class="metric-name">{{ label(sub[k]) }}</span>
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
import { cellValue, columnsFor, costFields, metric, numericKeys, tokenFields, type RecordRow } from './usageDisplayRows'
import { useDisplayLabels } from './usageDisplayLabels'
import UsageDisplayDrawer from './UsageDisplayDrawer.vue'

defineOptions({ inheritAttrs: false })
const props = defineProps<{
  display: string[]; data: RecordRow[]; loading?: boolean; errors?: boolean; inspect?: boolean; reportSettings?: boolean; serverSideSort?: boolean
}>()
type Direction = 'asc' | 'desc'
const emit = defineEmits<{ sort: [key: string, order: Direction]; settings: []; reorder: [fields: string[]] }>()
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
  if (!compact.value || props.errors || props.display.join() !== daily) return columnsFor(props.display, props.errors)
  return [line, ...columnsFor(props.display.filter(k => !line.includes(k)))]
})
const drag = ref(-1), target = ref(-1)
let dragField: string | undefined
function clearDrag() {
  drag.value = target.value = -1
  dragField = undefined
}
function startDrag(event: DragEvent, i: number, field?: string) {
  drag.value = i
  dragField = field
  if (event.dataTransfer) {
    event.dataTransfer.effectAllowed = 'move'
    event.dataTransfer.setData('text/plain', field ?? stacks.value[i][0])
  }
}
function overColumn(event: DragEvent, i: number) {
  if (drag.value < 0) return
  event.preventDefault()
  target.value = i
}
function moveColumn(from: number, to: number, field?: string) {
  const order = [...stacks.value]
  if (compact.value || !order[from] || !order[to] || from === to) return
  if (field) {
    order[from] = order[from].filter(k => k !== field)
    order.splice(to > from ? to + 1 : to, 0, [field])
  } else {
    order.splice(to, 0, ...order.splice(from, 1))
  }
  emit('reorder', order.flat())
}
function dropColumn(i: number) {
  moveColumn(drag.value, i, dragField)
  clearDrag()
}
function dropClass(i: number) {
  if (drag.value < 0) return ''
  if (i === drag.value) return 'dragging'
  if (i === target.value) return i < drag.value ? 'drop-left' : 'drop-right'
  return ''
}
const tokenIcons: Record<string, 'arrowDown' | 'arrowUp' | 'database' | 'edit'> = {
  uncached: 'arrowDown', output: 'arrowUp', cacheTokens: 'database', cacheWrite: 'edit',
}
const tokenPairs = [['tokens', 'rate'], ['uncached', 'output'], ['cacheTokens', 'cacheWrite'], ['inTokens']]
const tokenRows = computed(() => {
  const keys = stacks.value.find(col => tokenFields.includes(col[0])) ?? []
  return tokenPairs.map(pair => pair.filter(k => keys.includes(k))).filter(pair => pair.length)
})
const groupSort = (keys: string[]) => latency.includes(keys[0]) ||
  (keys.length > 1 && (tokenFields.includes(keys[0]) || costFields.includes(keys[0])))
const groupTitle = (keys: string[]) => latency.includes(keys[0]) ? 'latency' : costFields.includes(keys[0]) ? 'costs' : 'usageAmount'
const bodyKeys = (keys: string[]) => !props.errors && keys.includes('model') ? keys.filter(k => k !== 'effort') : keys
const sub: Record<string, string> = {
  keyName: 'key', cost: 'actual', accountCost: 'account', standardCost: 'standard',
}
function headings(keys: string[]) {
  if (keys.length > 1 && costFields.includes(keys[0])) return ['costs']
  if (keys === line) return keys
  return bodyKeys(keys).filter((k, i) => !i || (!sub[k] && !['ip', 'group', 'billing', 'endpoint', 'retryTime'].includes(k)))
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
  clearDrag()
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
.grip { @apply mr-1 inline-flex h-8 cursor-grab items-center align-middle text-gray-400 hover:text-primary-600 focus-visible:ring-2; }
.grip :deep(svg) { transform: rotate(90deg); }
th[draggable=true] { cursor: grab; }
th.dragging { opacity: .45; }
.drop-left { box-shadow: inset 3px 0 #0d9488; }
.drop-right { box-shadow: inset -3px 0 #0d9488; }
th button:disabled { cursor: default; }
th [data-sort]:enabled:hover, th[aria-sort]:not([aria-sort=none]) { @apply text-primary-600 dark:text-primary-400; }
tbody tr:hover { @apply bg-gray-50 dark:bg-dark-700/40; }
tbody tr[aria-selected=true] { @apply bg-primary-50 dark:bg-primary-900/40; }
.cell-stack { display: grid; gap: 3px; overflow-wrap: anywhere; min-width: 4.25rem; }
.cell-stack :deep(.text-sm) { font-size: 12px; line-height: 16px; }
.cell-pair { display: flex; align-items: baseline; gap: 5px; }
.token-stack { @apply grid gap-1; }
.token-line { @apply flex flex-wrap items-center gap-x-2 gap-y-1; }
.token-value { @apply inline-flex items-center gap-1; }
[data-token=rate] { @apply rounded bg-teal-50 px-1 font-semibold text-teal-700 dark:bg-teal-900/40 dark:text-teal-300; }
[data-token=cacheTokens] { @apply text-sky-700 dark:text-sky-400; }
[data-token=cacheWrite] { @apply text-amber-700 dark:text-amber-400; }
[data-token=uncached] :deep(svg) { @apply text-emerald-600; }
[data-token=output] :deep(svg) { @apply text-indigo-500; }
[data-field=standardCost] { @apply text-gray-500 dark:text-gray-400; }
[data-field=accountCost] { @apply text-amber-700 dark:text-amber-400; }
.display-grid:not(.compact) .token-line { flex-wrap: nowrap; }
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
