import { computed, onScopeDispose, ref, watch, type Ref } from 'vue'
import { getUsageResources, type UsageResourceSnapshot } from '@/api/admin/ops'

export type Snapshot = UsageResourceSnapshot
export const snapshotIntervals = [1, 2, 5, 10, 15, 30, 60]

export function useUsageDisplaySnapshot(identity: Ref<string>, visible: Ref<boolean>) {
  const snapshot = ref<Snapshot | null>(null)
  const denied = ref(false)
  const revision = ref(0)
  const interval = ref(1)
  const foreground = ref(!document.hidden)
  const visibility = () => { foreground.value = !document.hidden }
  document.addEventListener('visibilitychange', visibility)
  onScopeDispose(() => document.removeEventListener('visibilitychange', visibility))
  const showResources = computed(() => !!identity.value && !denied.value)
  const intervalKey = (key: string) => `${key}:snapshot-seconds`
  watch(identity, key => {
    denied.value = false
    snapshot.value = null
    let saved = 0
    try { if (key) saved = Number(localStorage.getItem(intervalKey(key))) } catch { /* private mode */ }
    interval.value = snapshotIntervals.includes(saved) ? saved : 1
  }, { immediate: true, flush: 'sync' })
  function setIntervalSeconds(value: number) {
    if (!identity.value || !snapshotIntervals.includes(value)) return
    interval.value = value
    try { localStorage.setItem(intervalKey(identity.value), String(value)) } catch { /* session only */ }
  }
  watch([identity, visible, foreground, interval, revision], ([key, enabled, active, seconds], _, cleanup) => {
    if (!key || !enabled || !active || denied.value) return
    const controller = new AbortController()
    let timer: number | undefined
    let failures = 0
    let firstSample = true
    cleanup(() => {
      controller.abort()
      window.clearTimeout(timer)
    })
    async function sample() {
      const start = performance.now()
      try {
        const next = await getUsageResources({ signal: controller.signal })
        if (controller.signal.aborted) return
        snapshot.value = next
        failures = 0
      } catch (error) {
        if (controller.signal.aborted) return
        const failure = error as { status?: number; code?: string; response?: { status?: number } }
        const status = failure?.status ?? failure?.response?.status
        if (status === 401 || status === 403 || failure?.code === 'OPS_DISABLED') {
          denied.value = true
          snapshot.value = null
          return
        }
        failures = Math.min(5, failures + 1)
      }
      // CPU needs two readings after idle. Take only one early follow-up.
      const warmup = firstSample && snapshot.value?.cpu_usage_percent == null
      if (!failures) firstSample = false
      const delay = failures ? Math.max(seconds, 2 ** failures) * 1000
        : warmup ? 1000 : seconds * 1000 - (performance.now() - start)
      timer = window.setTimeout(sample, Math.max(delay, 100))
    }
    void sample()
  }, { immediate: true })
  return { snapshot, showResources, interval, setIntervalSeconds, refreshSnapshot: () => { revision.value++ } }
}
