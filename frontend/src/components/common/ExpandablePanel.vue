<template>
  <div ref="panel" class="disclosure-panel" :data-expanded="open" :inert="!open">
    <component
      :is="fieldset ? 'fieldset' : 'div'"
      v-if="open || closing || keepMounted"
      v-show="open || closing"
      v-bind="$attrs"
      :disabled="fieldset && !open ? true : undefined"
      class="min-w-0 self-start"
    >
      <slot />
    </component>
  </div>
</template>

<script setup lang="ts">
import { nextTick, ref, watch } from 'vue'

defineOptions({ inheritAttrs: false })
const props = defineProps<{ open: boolean; fieldset?: boolean; keepMounted?: boolean }>()
const emit = defineEmits<{ closed: [] }>()
const panel = ref<HTMLElement>()
const closing = ref(false)

// Keep the same content through a reversal. Never wait on animations inside the slot.
watch(() => props.open, async (open, _, onCleanup) => {
  closing.value = false
  if (open) return
  if (!panel.value?.getAnimations) {
    emit('closed')
    return
  }
  closing.value = true
  let cancelled = false
  onCleanup(() => { cancelled = true })
  await nextTick()
  if (cancelled) return
  const transitions = panel.value?.getAnimations() ?? []
  await Promise.allSettled(transitions.map(animation => animation.finished))
  if (cancelled) return
  closing.value = false
  emit('closed')
})
</script>
