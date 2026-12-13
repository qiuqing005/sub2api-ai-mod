<template>
  <details class="disclosure edit-section" :data-account-section="section">
    <summary class="flex min-h-12 cursor-pointer list-none items-center gap-2.5 px-3 py-2.5 outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-primary-500 sm:px-4">
      <Icon :name="icons[section]" size="md" class="section-icon shrink-0 text-primary-600 dark:text-primary-400" />
      <span class="shrink-0 text-sm font-medium text-gray-900 dark:text-gray-100">
        {{ t(`admin.accounts.editor.${section}`) }}
      </span>
      <span class="extension-mark items-center gap-1 text-xs font-medium">
        <Icon name="sparkles" size="sm" />
        <span class="hidden sm:inline">{{ t('admin.accounts.editor.extension') }}</span>
      </span>
      <span v-if="changes" :key="changes" class="section-count ml-auto text-xs font-medium tabular-nums text-primary-700 dark:text-primary-300">
        {{ t('admin.accounts.editor.pending', { count: changes }) }}
      </span>
      <span v-else class="ml-auto min-w-0 truncate text-xs text-gray-500 dark:text-gray-400" :title="hint">{{ hint }}</span>
      <Icon name="chevronDown" size="sm" class="disclosure-arrow shrink-0 text-gray-500" />
    </summary>
    <div class="section-fields px-3 py-4 sm:px-4">
      <slot />
    </div>
  </details>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'

const icons = {
  access: 'key', models: 'cube', scheduling: 'clock', proxy: 'globe',
  tools: 'terminal', images: 'sparkles', environment: 'cpu', groups: 'users'
} as const
defineProps<{ section: keyof typeof icons; hint?: string; changes?: number }>()
const { t } = useI18n()
</script>

<style scoped>
/* The platform and extension guards live on the original fields, not on a second copy of them. */
.edit-section:not(:has(> .section-fields > *)) { display: none; }
.edit-section:has(~ .edit-section > .section-fields > *) {
  @apply border-b border-gray-100 dark:border-dark-700;
}
.edit-section > summary::-webkit-details-marker { display: none; }
.edit-section[open] > summary, .edit-section > summary:hover {
  @apply bg-primary-50/70 dark:bg-primary-900/20;
}
.section-fields > :slotted(:not(:first-child)) { margin-block-start: 1rem; }
.section-fields > :slotted(:first-child) { border-top: 0; padding-top: 0; }
.extension-mark { display: none; }
.edit-section:has([data-account-extension], [data-testid="browser-identity-settings"]) > summary > .extension-mark {
  display: inline-flex;
  color: #0e7490;
}
.section-fields > :slotted([data-account-extension]) {
  padding-inline-start: 0.75rem;
  border-inline-start: 2px solid #0d9488;
}
/* Keep the gap inside the accent so it reaches the next divider, even on closed details. */
.section-fields > :slotted([data-account-extension]:not(:last-child)) { padding-block-end: 1rem; }
.section-fields > :slotted([data-account-extension] + *) { margin-block-start: 0; }
@media (prefers-reduced-motion: no-preference) {
  .edit-section > summary { transition: background-color 180ms ease-out; }
  .section-icon { transition: transform 310ms cubic-bezier(.24,1.42,.48,1); }
  summary:active .section-icon { transform: scale(.84); }
  .edit-section[open] > summary > .section-icon, .section-count { animation: pop 360ms ease-out; }
  .edit-section[open] .extension-mark :deep(svg) { animation: glint 480ms ease-out; }
  .section-fields :deep([role="switch"] > span) { transition: transform 290ms cubic-bezier(.22,1.4,.46,1); }
  .section-fields :deep(input[type="checkbox"]:checked) { animation: pop 250ms ease-out; }
  .extension-mark { animation: extension-label 9s ease-in-out infinite; }
  .section-fields > :slotted([data-account-extension]) { animation: extension-edge 9s ease-in-out infinite; }
}
@media (prefers-reduced-motion: reduce) {
  .section-fields :deep([role="switch"]), .section-fields :deep([role="switch"] > span) { transition: none; }
}
@keyframes pop {
  0% { transform: scale(.86); }
  52% { transform: scale(1.1); }
  100% { transform: scale(1); }
}
@keyframes glint {
  40% { transform: rotate(16deg) scale(1.14); }
  75% { transform: rotate(-5deg); }
}
@keyframes extension-label {
  0%, 100% { color: #0d9488; }
  35% { color: #3b82f6; }
  70% { color: #a855f7; }
}
@keyframes extension-edge {
  0%, 100% { border-inline-start-color: #0d9488; }
  35% { border-inline-start-color: #3b82f6; }
  70% { border-inline-start-color: #a855f7; }
}
</style>
