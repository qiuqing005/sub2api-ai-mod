<template>
  <div class="flex items-center justify-between gap-4 py-3">
    <div>
      <label for="claude-cache-prefix" class="text-sm font-medium text-gray-800 dark:text-gray-100">{{ tr('Claude 长对话缓存保护', 'Claude conversation cache') }}</label>
      <p class="mt-0.5 text-xs text-gray-500 dark:text-gray-400">{{ tr('增量工具声明与会话中途的系统消息', 'Incremental tools and mid-conversation system messages') }}</p>
    </div>
    <Toggle id="claude-cache-prefix" v-model="model.claude_cache_prefix" />
  </div>
  <div class="py-3 text-sm text-gray-800 dark:text-gray-100" data-testid="session-policy">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <button type="button" class="flex min-w-0 items-center gap-2 text-left" :aria-expanded="expanded"
        aria-controls="session-options" data-testid="session-expand" @click="expanded = !expanded">
        <Icon name="chevronRight" size="sm" class="shrink-0 transition-transform" :class="{ 'rotate-90': expanded }" />
        <span>
          <span class="block font-medium">{{ tr('会话与换号策略', 'Session routing') }}</span>
          <span class="text-xs text-gray-500 dark:text-gray-400">{{ policies[model.rebind_policy] }} · {{ tr('模型例外', 'Exceptions') }} {{ Object.keys(model.model_rebind).length }}</span>
        </span>
      </button>
      <button type="button" class="btn btn-secondary btn-sm" data-testid="manage-bindings" @click="bindings = true">
        {{ tr('管理会话绑定', 'Session bindings') }}
      </button>
    </div>
    <ExpandablePanel id="session-options" :open="expanded">
      <div class="grid gap-3 pt-4 sm:grid-cols-2">
        <label class="text-xs">{{ tr('换号后更新绑定', 'Update binding after failover') }}
          <select v-model="model.rebind_policy" data-testid="rebind-policy" class="input input-sm mt-1 w-full">
            <option v-for="(label, key) in policies" :key="key" :value="key">{{ label }}</option>
          </select>
        </label>
        <label class="text-xs">{{ tr('Codex 子智能体', 'Codex subagents') }}
          <select v-model="model.subagent_affinity" data-testid="subagent-affinity" class="input input-sm mt-1 w-full">
            <option value="legacy">{{ tr('沿用原调度', 'Original routing') }}</option>
            <option value="parent">{{ tr('优先父账号', 'Prefer parent account') }}</option>
            <option value="independent">{{ tr('独立调度', 'Independent routing') }}</option>
          </select>
        </label>
      </div>
      <div class="mt-4 flex items-center justify-between text-xs">
        <span>{{ tr('模型例外', 'Model exceptions') }}</span>
        <span class="text-gray-500">{{ tr('精确名称优先，其次最长前缀', 'Exact match, then longest prefix') }}</span>
      </div>
      <div v-for="(value, key) in model.model_rebind" :key="key" class="mt-2 grid grid-cols-[minmax(0,1fr)_minmax(0,1.25fr)_auto] items-center gap-2">
        <code class="truncate text-xs" :title="String(key)">{{ key }}</code>
        <select class="input input-sm" :value="value" :aria-label="String(key)" @change="setPolicy(String(key), $event)">
          <option v-for="(label, mode) in policies" :key="mode" :value="mode">{{ label }}</option>
        </select>
        <button type="button" class="btn btn-ghost btn-sm" :title="tr('删除例外', 'Remove exception')" @click="delete model.model_rebind[key]">
          <Icon name="trash" size="sm" />
        </button>
      </div>
      <div class="mt-2 grid grid-cols-[minmax(0,1fr)_minmax(0,1.25fr)_auto] items-center gap-2">
        <input v-model.trim="pattern" class="input input-sm" maxlength="160" placeholder="gpt-*" :aria-label="tr('模型名称', 'Model')" @keydown.enter.prevent="addException" />
        <select v-model="mode" class="input input-sm" :aria-label="tr('例外策略', 'Exception policy')">
          <option v-for="(label, key) in policies" :key="key" :value="key">{{ label }}</option>
        </select>
        <button type="button" class="btn btn-secondary btn-sm" :title="tr('添加例外', 'Add exception')" :disabled="!validPattern" @click="addException">
          <Icon name="plus" size="sm" />
        </button>
      </div>
    </ExpandablePanel>
    <SessionBindingsDialog v-if="bindings" @close="bindings = false" />
  </div>
  <GatewayRulesPanel v-model="model" />
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import ExpandablePanel from '@/components/common/ExpandablePanel.vue'
import Toggle from '@/components/common/Toggle.vue'
import Icon from '@/components/icons/Icon.vue'
import type { GatewayEnhancements, RebindPolicy } from '@/api/admin/gatewayEnhancements'
import SessionBindingsDialog from './SessionBindingsDialog.vue'
import GatewayRulesPanel from './GatewayRulesPanel.vue'

const model = defineModel<GatewayEnhancements>({ required: true })
const { locale } = useI18n()
const tr = (zh: string, en: string) => locale.value.startsWith('zh') ? zh : en
const expanded = ref(false)
const bindings = ref(false)
const pattern = ref('')
const mode = ref<RebindPolicy>('hard')
const policies = computed(() => ({
  legacy: tr('沿用原调度', 'Original routing'), always: tr('每次换号', 'Every failover'),
  hard: tr('仅认证失效或额度耗尽', 'Auth failure or exhausted quota'),
  fixed: tr('固定原绑定', 'Keep original binding')
}))
const validPattern = computed(() => /^[^*\s]*\*?$/.test(pattern.value) && !!pattern.value &&
  !Object.prototype.hasOwnProperty.call(model.value.model_rebind, pattern.value) && Object.keys(model.value.model_rebind).length < 128)
function addException() {
  if (!validPattern.value) return
  model.value.model_rebind = { ...model.value.model_rebind, [pattern.value]: mode.value }
  pattern.value = ''
}
function setPolicy(key: string, event: Event) {
  model.value.model_rebind[key] = (event.target as HTMLSelectElement).value as RebindPolicy
}
</script>
