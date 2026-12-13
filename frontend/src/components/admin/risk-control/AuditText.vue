<template>
  <div>
    <div ref="scroll" class="audit-text max-h-[300px] overflow-auto rounded-md bg-gray-950 p-3 text-gray-100" data-test="audit-text-scroll">
      <pre v-if="!virtual" data-test="audit-conversation-message" class="whitespace-pre-wrap break-words text-sm leading-6"><template v-for="(part, i) in parts(0, displayEnd)" :key="i"><mark v-if="part.hit" :data-active="part.active || undefined" :class="part.active ? 'bg-orange-400 text-black' : 'bg-yellow-200 text-black'">{{ part.text }}</mark><template v-else>{{ part.text }}</template></template></pre>
      <div v-else :style="{ height: virtualizer.getTotalSize() + 'px', position: 'relative' }">
        <pre v-for="row in virtualizer.getVirtualItems()" :key="String(row.key)" :ref="measure" :data-index="row.index" data-test="audit-conversation-message"
          class="absolute left-0 top-0 w-full whitespace-pre-wrap break-words text-sm leading-6"
          :style="{ transform: `translateY(${row.start}px)` }"><template v-for="(part, i) in parts(chunks[row.index]!, chunks[row.index + 1] ?? displayEnd)" :key="i"><mark v-if="part.hit" :data-active="part.active || undefined" :class="part.active ? 'bg-orange-400 text-black' : 'bg-yellow-200 text-black'">{{ part.text }}</mark><template v-else>{{ part.text }}</template></template></pre>
      </div>
    </div>
    <button v-if="canExpand" type="button" class="mt-2 text-sm text-primary-600" data-test="audit-expand" @click="expanded = !expanded">
      {{ expanded ? t('admin.riskControl.parser.collapse') : t('admin.riskControl.parser.expand') }}
    </button>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import type { ComponentPublicInstance } from 'vue'
import { useVirtualizer } from '@tanstack/vue-virtual'
import { useI18n } from 'vue-i18n'
import { literalPattern } from '@/utils/auditSearch'

const props = withDefaults(defineProps<{
  text: string; query?: string; activeOffset?: number; activeLength?: number; initialLimit?: number
}>(), { query: '', activeOffset: -1, activeLength: 0, initialLimit: 0 })
const { t } = useI18n()
const scroll = ref<HTMLElement | null>(null)
const expanded = ref(false)
const initialEnd = computed(() => {
  if (props.initialLimit <= 0) return props.text.length
  let offset = 0, count = 0
  for (const char of props.text) {
    if (count++ >= props.initialLimit) break
    offset += char.length
  }
  return offset
})
const canExpand = computed(() => initialEnd.value < props.text.length)
const displayEnd = computed(() => expanded.value ? props.text.length : initialEnd.value)
const virtual = computed(() => displayEnd.value > 32768)
const chunks = computed(() => {
  const out = [0]
  for (let offset = 2048; offset < displayEnd.value; offset += 2048) {
    if (props.text.charCodeAt(offset) >= 0xdc00 && props.text.charCodeAt(offset) <= 0xdfff) offset++
    out.push(offset)
  }
  return out
})
const virtualizer = useVirtualizer(computed(() => ({
  count: virtual.value ? chunks.value.length : 0,
  getScrollElement: () => scroll.value, estimateSize: () => 180, overscan: 2,
})))
function measure(element: Element | ComponentPublicInstance | null) {
  if (element instanceof HTMLElement) virtualizer.value.measureElement(element)
}
function parts(start: number, end: number) {
  const result: { text: string; hit: boolean; active: boolean }[] = []
  const push = (from: number, to: number, hit: boolean, active = false) => {
    if (to > from) result.push({ text: props.text.slice(from, to), hit, active })
  }
  if (!props.query) { push(start, end, false); return result }
  // Include look-behind so a literal spanning a rendering chunk is still marked.
  const pattern = literalPattern(props.query)
  pattern.lastIndex = Math.max(0, start - props.query.length)
  let position = start, match: RegExpExecArray | null
  while ((match = pattern.exec(props.text)) && match.index < end) {
    const left = Math.max(start, match.index), right = Math.min(end, match.index + match[0].length)
    if (right <= position) continue
    push(position, left, false)
    push(left, right, true, match.index === props.activeOffset)
    position = right
  }
  push(position, end, false)
  return result
}
watch(() => props.text, () => { expanded.value = false })
watch(() => [props.activeOffset, props.activeLength], async () => {
  if (props.activeOffset < 0) return
  expanded.value = true
  await nextTick()
  if (virtual.value) {
    const index = Math.max(0, chunks.value.findIndex((offset, i) => offset <= props.activeOffset && (chunks.value[i + 1] ?? displayEnd.value) > props.activeOffset))
    virtualizer.value.scrollToIndex(index, { align: 'center' })
    await nextTick()
  }
  const active = scroll.value?.querySelector<HTMLElement>('[data-active]')
  if (active && scroll.value) scroll.value.scrollTop += active.getBoundingClientRect().top - scroll.value.getBoundingClientRect().top - 80
}, { immediate: true })
</script>
