<template>
  <dialog ref="dialog" class="display-settings" :aria-label="label('settings')" @cancel.prevent="emit('close')"
    @click.self="emit('close')">
    <div class="flex h-full min-h-0 flex-col">
      <header class="flex items-center gap-2 px-4 py-3">
        <Icon name="cog" size="md" class="text-primary-600" />
        <h2 class="flex-1 font-semibold">{{ label('settings') }}</h2>
        <button class="icon" :aria-label="label('close')" @click="emit('close')"><Icon name="x" /></button>
      </header>
      <nav class="flex border-b border-gray-200 dark:border-dark-600">
        <button v-for="s in available" :key="s" :data-scope="s" :aria-pressed="scope === s"
          class="flex-1 border-b-2 py-2 text-xs font-medium sm:text-sm"
          :class="scope === s ? 'border-primary-500 text-primary-600 dark:text-primary-400' : 'border-transparent'"
          @click="switchScope(s)">{{ label(s) }}</button>
      </nav>
      <div class="flex flex-wrap items-center gap-1 px-3 py-2 sm:gap-2">
        <button v-for="(key, i) in ['daily', 'performance', 'billingCheck']" :key="key" :data-preset="i"
          class="rounded-md px-2 py-2 text-xs hover:bg-gray-100 dark:hover:bg-dark-700"
          :class="isPreset(i) && 'bg-primary-50 text-primary-700 dark:bg-primary-900/40 dark:text-primary-300'"
          @click="reset(i)">{{ label(key) }}</button>
        <button class="ml-auto px-1 py-2 text-xs text-primary-600 dark:text-primary-400" @click="reset(0)">{{ label('reset') }}</button>
      </div>
      <div class="grid grid-cols-2 gap-1 px-3 pb-2 sm:hidden">
        <button v-for="mode in ['choose', 'order']" :key="mode" class="rounded py-2 text-xs"
          :class="(mode === 'order') === ordering && 'bg-gray-100 dark:bg-dark-700'" @click="ordering = mode === 'order'">
          {{ label(mode) }} {{ mode === 'order' ? order.length : '' }}
        </button>
      </div>
      <div class="grid min-h-0 flex-1 gap-4 px-3 pb-3 sm:grid-cols-[minmax(0,1fr)_minmax(14rem,32%)]">
        <div class="min-h-0 flex-col gap-2 sm:flex" :class="ordering ? 'hidden' : 'flex'">
          <input v-model="query" type="search" class="input w-full" :aria-label="label('search')" :placeholder="label('search')" />
          <div :key="scope" class="min-h-0 overflow-y-auto">
            <p v-if="!matches.length" class="py-8 text-center text-sm">{{ label('none') }}</p>
            <section v-for="group in matches" :key="group.id" class="mb-3">
              <label class="flex items-center gap-2 bg-gray-50 px-2 py-2 text-sm font-semibold dark:bg-dark-700">
                <input type="checkbox" :data-group="group.id" :checked="group.all" :indeterminate="!group.all && group.some"
                  @change="selectFields(scope, config, group.fields, !group.all)" />
                {{ label(group.id) }}
              </label>
              <div class="grid grid-cols-2 gap-x-1 lg:grid-cols-3">
                <label v-for="field in group.fields" :key="field" class="flex min-h-9 cursor-pointer items-center gap-2 px-2 text-xs">
                  <input type="checkbox" :value="field" :checked="config.fields.includes(field)"
                    @change="selectFields(scope, config, [field], !config.fields.includes(field))" />
                  {{ fieldName(field) }}
                </label>
              </div>
            </section>
          </div>
        </div>
        <aside class="min-h-0 flex-col sm:flex" :class="ordering ? 'flex' : 'hidden'">
          <h3 class="hidden py-2 text-sm font-semibold sm:block">{{ label('order') }} · {{ order.length }}</h3>
          <div :key="scope" class="min-h-0 overflow-y-auto" @dragend="drag = ''">
            <template v-for="(key, i) in order" :key="key">
              <h4 v-if="scope === 'summary' && (!i || resource(order[i-1]) !== resource(key))" class="py-2 text-xs font-semibold">
                {{ label(resource(key) ? 'resources' : 'stats') }}
              </h4>
              <div :data-item="key" class="flex items-center gap-1 border-b border-gray-100 py-1 text-xs dark:border-dark-700"
                :class="drag === key && 'opacity-50'" draggable="true" @dragstart="drag = key" @dragover.prevent
                @drop.prevent="moveField(scope, config, drag, key)">
                <Icon name="menu" size="xs" class="cursor-grab text-gray-400" />
                <span class="min-w-0 flex-1">{{ fieldName(key) }}</span>
                <button v-for="step in [-1, 1]" :key="step" class="icon" :data-move="step"
                  :disabled="!order[i+step] || (scope === 'summary' && resource(key) !== resource(order[i+step]))"
                  :aria-label="`${label(step === -1 ? 'up' : 'down')} ${fieldName(key)}`" :title="label(step === -1 ? 'up' : 'down')"
                  @click="moveField(scope, config, key, order[i+step])">
                  <Icon :name="step === -1 ? 'arrowUp' : 'arrowDown'" size="sm" />
                </button>
              </div>
            </template>
          </div>
        </aside>
      </div>
      <footer class="flex items-center gap-2 border-t border-gray-200 px-3 py-3 dark:border-dark-600">
        <span class="mr-auto text-xs text-red-600" role="status">{{ invalid && `${label(invalid)} · ${label('required')}` }}</span>
        <button class="btn btn-secondary" @click="emit('close')">{{ label('cancel') }}</button>
        <button class="btn btn-primary" data-testid="apply-display" :disabled="!!invalid" @click="emit('apply', draft)">{{ label('apply') }}</button>
      </footer>
    </div>
  </dialog>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import Icon from '@/components/icons/Icon.vue'
import { activeDisplay, fieldGroups, moveField, preset, resource, scopes, selectFields, type Preferences, type Scope } from './usageDisplay'
import { useDisplayLabels } from './usageDisplayLabels'

const props = defineProps<{ initial: Scope; value: Preferences; inspect: boolean; resources: boolean }>()
const emit = defineEmits<{ close: []; apply: [value: Preferences] }>()
const label = useDisplayLabels()
const dialog = ref<HTMLDialogElement>()
// A reordered layout can still have reactive arrays below the top-level object.
const draft = ref<Preferences>(Object.fromEntries(scopes.map(s => {
  const { order, fields } = props.value[s]
  return [s, { order: [...order], fields: [...fields] }]
})) as Preferences)
const scope = ref(props.initial)
const query = ref('')
const ordering = ref(false)
const drag = ref('')
const available = computed(() => scopes.filter(s => s !== 'report' || props.inspect))
const config = computed(() => draft.value[scope.value])
const order = computed(() => activeDisplay(scope.value, config.value).order.filter(allowed))
const invalid = computed(() => available.value.find(s => !activeDisplay(s, draft.value[s]).order.filter(allowed).length))
const matches = computed(() => {
  const q = query.value.trim().toLowerCase()
  return fieldGroups(scope.value).map(group => {
    const fields = group.fields.filter(k => allowed(k) && [label(group.id), fieldName(k), k].some(x => x.toLowerCase().includes(q)))
    const selected = (k: string) => config.value.fields.includes(k)
    return { ...group, fields, all: fields.every(selected), some: fields.some(selected) }
  }).filter(g => g.fields.length)
})
function allowed(k: string) { return !resource(k) || props.resources }
function fieldName(k: string) { return label(k === 'upload' && scope.value === 'report' ? 'clientUpload' : k) }
function switchScope(next: Scope) {
  scope.value = next
  query.value = drag.value = ''
  ordering.value = false
}
function reset(i: number) {
  draft.value[scope.value] = preset(scope.value, i)
  query.value = ''
}
function isPreset(i: number) {
  const base = preset(scope.value, i)
  return base.order.join() === order.value.join() && base.fields.length === config.value.fields.length
}
watch(available, tabs => { if (!tabs.includes(scope.value)) switchScope('usage') })
onMounted(() => dialog.value?.showModal?.())
onBeforeUnmount(() => dialog.value?.close?.())
</script>

<style scoped>
.display-settings {
  @apply m-auto rounded-lg bg-white text-gray-800 shadow-xl dark:bg-dark-800 dark:text-gray-100;
  width: min(880px, 96vw);
  height: min(720px, 92dvh);
  max-height: 100dvh;
  max-width: 100%;
}
.display-settings::backdrop { background: rgb(10 18 28 / 40%); }
.icon { @apply grid h-8 w-8 shrink-0 place-items-center rounded hover:bg-gray-100 disabled:opacity-30 dark:hover:bg-dark-600; }
input[type=checkbox] { @apply h-4 w-4 shrink-0 cursor-pointer accent-primary-600; }
@media (max-width: 639px) {
  .display-settings { width: 100%; height: 100dvh; border-radius: 0; }
}
</style>
