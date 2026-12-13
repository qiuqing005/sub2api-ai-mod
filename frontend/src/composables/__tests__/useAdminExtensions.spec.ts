import { defineComponent, h } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import { apiClient } from '@/api/client'
import { extensionValues, provideAdminExtensions, useAdminExtensions } from '../useAdminExtensions'

vi.mock('@/api/client', () => ({ apiClient: { get: vi.fn() } }))

function mountPage() {
  const onError = vi.fn()
  const consumer = defineComponent({
    setup() {
      const flags = useAdminExtensions()
      return () => h('span', String(flags.value.codex_zstd_enabled))
    }
  })
  const page = mount(defineComponent({
    setup() {
      provideAdminExtensions(onError)
      return () => [h(consumer), h(consumer)]
    }
  }))
  return { page, onError }
}

describe('admin extension visibility', () => {
  it('shares one validated response with all account dialogs', async () => {
    vi.mocked(apiClient.get).mockClear().mockResolvedValueOnce({ data: extensionValues() })
    const { page, onError } = mountPage()
    expect(page.text()).toBe('falsefalse')
    await flushPromises()
    expect(page.text()).toBe('truetrue')
    expect(apiClient.get).toHaveBeenCalledTimes(1)
    expect(onError).not.toHaveBeenCalled()
    page.unmount()
  })

  it('keeps disabled controls hidden on malformed data and reports the failure once', async () => {
    vi.mocked(apiClient.get).mockResolvedValueOnce({ data: { codex_zstd_enabled: true } })
    const { page, onError } = mountPage()
    await flushPromises()
    expect(page.text()).toBe('falsefalse')
    expect(onError).toHaveBeenCalledTimes(1)
    page.unmount()
  })

  it('cancels a stale read when leaving the page without showing an error', async () => {
    vi.mocked(apiClient.get).mockClear().mockRejectedValueOnce(new Error('cancelled'))
    const { page, onError } = mountPage()
    page.unmount()
    await flushPromises()
    expect(vi.mocked(apiClient.get).mock.calls[0][1]?.signal?.aborted).toBe(true)
    expect(onError).not.toHaveBeenCalled()
  })
})
