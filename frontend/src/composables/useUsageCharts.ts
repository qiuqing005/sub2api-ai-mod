import { onBeforeUnmount, ref, watch } from 'vue'

// Only the layout preference is persisted. Filter values remain page-local.
export function useUsageCharts(scope: 'admin' | 'user', reload: () => void) {
  let storageKey = ''
  const visible = ref(false)
  try {
    const id = JSON.parse(localStorage.getItem('auth_user') || 'null')?.id
    if (id) {
      storageKey = `usage:charts:${scope}:${id}`
      visible.value = localStorage.getItem(storageKey) === '1'
    }
  } catch { /* Storage may be unavailable. */ }
  let active: AbortController | undefined
  const begin = () => {
    active?.abort()
    active = new AbortController()
    return active.signal
  }
  watch(visible, open => {
    try {
      if (storageKey) localStorage.setItem(storageKey, open ? '1' : '0')
    } catch { /* Keep the in-memory preference. */ }
    if (open) reload()
    else active?.abort()
  })
  onBeforeUnmount(() => active?.abort())
  return { visible, begin }
}
