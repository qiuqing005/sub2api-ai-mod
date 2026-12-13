import { mount, flushPromises } from '@vue/test-utils'
import { ref } from 'vue'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import Settings from '../AccountBrowserIdentitySettings.vue'
import { getBrowserIdentityStatus, resetBrowserIdentity, setBrowserIdentityEnabled } from '@/api/admin/browserIdentity'

vi.mock('vue-i18n', () => ({ useI18n: () => ({ locale: ref('zh-CN') }) }))
vi.mock('@/api/admin/browserIdentity', () => ({ getBrowserIdentityStatus: vi.fn(), resetBrowserIdentity: vi.fn(), setBrowserIdentityEnabled: vi.fn() }))
const status = { enabled: true, templates: [{ id: 'ff120-macos', revision: 1, family: 'firefox', platform: 'macOS', user_agent: 'fixture', status: 'verified' }], stats: { active: 1, draining: 0, leases: 0, jars: 1 } }
const saved = { browser_id_mode: 'auto', browser_id_gen: 1, browser_id_lang: 'en-US' }
const options = { mode: 'auto' as const, template: 'ff120-macos', language: 'en-US' }
const edit = (extra = saved) => mount(Settings, { props: { accountId: 7, extra, modelValue: options } })
beforeEach(() => { vi.resetAllMocks(); vi.mocked(getBrowserIdentityStatus).mockResolvedValue(status) })

describe('account browser identity settings', () => {
  it('hides disabled profiles and exposes no per-account system switch', async () => {
    vi.mocked(getBrowserIdentityStatus).mockResolvedValueOnce({ ...status, enabled: false })
    const props = { modelValue: { mode: 'auto' as const, template: 'ff120-macos', language: 'en-US' } }
    const hidden = mount(Settings, { props })
    const visible = mount(Settings, { props })
    await flushPromises()
    expect(hidden.find('section').exists()).toBe(false)
    expect(visible.find('select').exists()).toBe(true)
    expect(visible.find('[role="switch"]').exists()).toBe(false)
    expect(hidden.emitted('update:modelValue')).toBeUndefined()
  })
  it('uses verified templates and emits options without managed identity secrets', async () => {
    const wrapper = mount(Settings, { props: { modelValue: { mode: 'off', template: 'ff120-macos', language: 'en-US' } } })
    await flushPromises()
    await wrapper.find('select').setValue('custom')
    expect(wrapper.emitted('update:modelValue')?.[0]).toEqual([{ mode: 'custom', template: 'ff120-macos', language: 'en-US' }])
    wrapper.unmount()
  })
  it('resets the selected account and displays failures without losing existing values', async () => {
    vi.mocked(resetBrowserIdentity).mockResolvedValue({ extra: { browser_id_gen: 2 } })
    const wrapper = edit()
    await flushPromises()
    await wrapper.find('button.btn').trigger('click')
    await flushPromises()
    expect(resetBrowserIdentity).toHaveBeenCalledWith(7)
    expect(wrapper.emitted('reset')?.[0]).toEqual([{ browser_id_gen: 2 }])
    vi.mocked(resetBrowserIdentity).mockRejectedValue(new Error('local failure'))
    await wrapper.find('button.btn').trigger('click')
    await flushPromises()
    expect(wrapper.find('[role="alert"]').text()).toBe('local failure')
    expect(setBrowserIdentityEnabled).not.toHaveBeenCalled()
    wrapper.unmount()
  })
  it('does not offer reset for a retained generation on a disabled or unsaved account', async () => {
    const wrapper = edit({ ...saved, browser_id_mode: 'off' })
    await flushPromises()
    expect(wrapper.find('button').exists()).toBe(false)
    expect(wrapper.text()).toContain('保存后将自动更新身份')
    await wrapper.setProps({ modelValue: { ...options, mode: 'off' } })
    expect(wrapper.text()).not.toContain('代数')
    expect(wrapper.find('button').exists()).toBe(false)
    await wrapper.setProps({ extra: saved, modelValue: { ...options, language: 'ja-JP' } })
    expect(wrapper.find('button').exists()).toBe(false)
    await wrapper.setProps({ modelValue: options })
    expect(wrapper.get('button').text()).toBe('重新生成身份')
    expect(resetBrowserIdentity).not.toHaveBeenCalled()
  })
  it.each([
    [{ status: 400, reason: 'BROWSER_ID_DISABLED', message: 'disabled' }, '请先保存账号模式'],
    [{ status: 503, message: 'service unavailable' }, 'service unavailable'],
    [{ response: { data: { detail: 'retry later' } } }, 'retry later'],
    [{ status: 500, message: { detail: 'invalid object' } }, '重新生成身份失败'],
    [{ status: 500 }, '重新生成身份失败']
  ])('handles structured failures without printing an object (%j)', async (err, text) => {
    const wrapper = edit()
    await flushPromises()
    vi.mocked(resetBrowserIdentity).mockRejectedValueOnce(err)
    await wrapper.get('button').trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toContain(text)
    expect(wrapper.text()).not.toContain('[object Object]')
    expect(wrapper.emitted('reset')).toBeUndefined()
  })
  it('retries status only after a successful reset when the stats request fails', async () => {
    const wrapper = edit()
    await flushPromises()
    vi.mocked(resetBrowserIdentity).mockResolvedValueOnce({ extra: { ...saved, browser_id_gen: 2 } })
    vi.mocked(getBrowserIdentityStatus).mockRejectedValueOnce({ message: 'timeout' })
    await wrapper.get('button').trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="status"]').text()).toContain('身份已重新生成')
    expect(wrapper.get('[role="alert"]').text()).toContain('timeout')
    await wrapper.get('[role="alert"] button').trigger('click')
    await flushPromises()
    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
    expect(resetBrowserIdentity).toHaveBeenCalledTimes(1)
    expect(getBrowserIdentityStatus).toHaveBeenCalledTimes(3)
  })
  it('ignores duplicate submissions and a late reset response for a different account', async () => {
    const wrapper = edit()
    await flushPromises()
    let resolve!: (v: unknown) => void
    vi.mocked(resetBrowserIdentity).mockReturnValueOnce(new Promise(r => { resolve = r }))
    const button = wrapper.get('button')
    await Promise.all([button.trigger('click'), button.trigger('click')])
    expect(resetBrowserIdentity).toHaveBeenCalledTimes(1)
    await wrapper.setProps({ accountId: 9 })
    resolve({ extra: { browser_id_gen: 2 } })
    await flushPromises()
    expect(wrapper.emitted('reset')).toBeUndefined()
  })
})
