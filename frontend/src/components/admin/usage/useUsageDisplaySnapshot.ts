import { computed, ref, watch, type Ref } from 'vue'
import { getDashboardOverview, type OpsSystemMetricsSnapshot } from '@/api/admin/ops'

export type Snapshot = OpsSystemMetricsSnapshot & {
  cpu_source?: string
  memory_source?: string
}

export function useUsageDisplaySnapshot(identity: Ref<string>, visible: Ref<boolean>) {
  const snapshot = ref<Snapshot | null>(null)
  const denied = ref(false)
  const revision = ref(0)
  const showResources = computed(() => !!identity.value && !denied.value)
  watch(identity, () => { denied.value = false })
  watch([identity, visible, revision], async ([key, enabled], _, cleanup) => {
    snapshot.value = null
    if (!key || !enabled || denied.value) return
    const controller = new AbortController()
    cleanup(() => controller.abort())
    try {
      const overview = await getDashboardOverview({ time_range: '5m' }, { signal: controller.signal })
      if (!controller.signal.aborted) snapshot.value = overview.system_metrics ?? null
    } catch (error) {
      if (controller.signal.aborted) return
      const failure = error as { status?: number; code?: string; response?: { status?: number } }
      const status = failure.status ?? failure.response?.status
      denied.value = status === 401 || status === 403 || failure.code === 'OPS_DISABLED'
    }
  }, { immediate: true })
  return { snapshot, showResources, refreshSnapshot: () => { revision.value++ } }
}
