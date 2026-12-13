import { inject, onMounted, onUnmounted, provide, ref, type InjectionKey, type Ref } from 'vue'
import { apiClient } from '@/api/client'

export const extensionKeys = [
  'browser_identity_enabled', 'codex_strategy_enabled', 'antigravity_identity_enabled',
  'codex_zstd_enabled', 'claude_gzip_enabled', 'usage_inflight_enabled', 'usage_inspection_enabled'
] as const
export type ExtensionKey = typeof extensionKeys[number]
export type ExtensionFlags = Record<ExtensionKey, boolean>
export const adminExtensionsKey: InjectionKey<Ref<ExtensionFlags>> = Symbol('admin-extensions')

export function extensionValues(input?: Partial<ExtensionFlags>, fallback = true): ExtensionFlags {
  return Object.fromEntries(extensionKeys.map(k => [k, input?.[k] ?? fallback])) as ExtensionFlags
}

export function changedExtensions(before: ExtensionFlags, after: ExtensionFlags): Partial<ExtensionFlags> {
  return Object.fromEntries(extensionKeys.filter(k => before[k] !== after[k]).map(k => [k, after[k]]))
}

// Resolve once for the page, not once per account or per modal.
export function provideAdminExtensions(onError: () => void) {
  const flags = ref(extensionValues({}, false))
  const controller = new AbortController()
  provide(adminExtensionsKey, flags)
  onUnmounted(() => controller.abort())
  onMounted(async () => {
    try {
      const { data } = await apiClient.get<ExtensionFlags>('/admin/settings/extensions', { signal: controller.signal })
      if (!data || extensionKeys.some(k => typeof data[k] !== 'boolean')) {
        throw new Error('Invalid extension settings')
      }
      flags.value = extensionValues(data)
    } catch {
      // Never expose disabled controls or submit defaults on a failed read.
      if (!controller.signal.aborted) onError()
    }
  })
  return flags
}

export function useAdminExtensions() {
  return inject(adminExtensionsKey, () => ref(extensionValues()), true)
}
