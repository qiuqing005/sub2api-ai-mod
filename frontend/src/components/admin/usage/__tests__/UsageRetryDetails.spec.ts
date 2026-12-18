import { mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import UsageRetryDetails from '../UsageRetryDetails.vue'

vi.mock('vue-i18n', () => ({
  useI18n: () => ({ t: (key: string, args?: { count: number }) => `${key}:${args?.count ?? ''}` }),
}))

describe('UsageRetryDetails', () => {
  it('separates same-account and switched attempts, and never substitutes header time for a missing stream failure time', async () => {
    const row = { retry_count: 2, retry_attempts: [
      { status: 200, stream_status: 503, elapsed_ms: 55, started_at_ms: 1000, account_id: 3, discarded: true },
      { status: 429, elapsed_ms: 80, started_at_ms: 1300, account_id: 3, discarded: true },
      { status: 200, elapsed_ms: 20, started_at_ms: 1500, account_id: 5 }
    ] }
    const w = mount(UsageRetryDetails, { props: { row, fields: ['attempts', 'route'], lastFirstMs: 90 } })
    expect(w.text()).toContain('Same account')
    expect(w.text()).toContain('Account switched')
    expect(w.text()).toContain('Last dispatch to visible output · 90ms')
    expect(w.findAll('li')[0].text()).toContain('503 · Not recorded')
    expect(w.findAll('li')[0].text()).toContain('To next dispatch · 300ms')
    await w.setProps({ fields: ['route'] })
    expect(w.find('ol').exists()).toBe(false)
    expect(w.text()).not.toContain('55ms')
    await w.setProps({ row: { retry_count: 1, retry_attempts: [{ status: 502, elapsed_ms: 33 }, { status: 200, elapsed_ms: 20 }] } })
    expect(w.text()).toContain('Account change unknown')
    w.unmount()
  })
  it('shows a stream failure separately from the HTTP headers of the same attempt', async () => {
    const row = { retry_count: 1, retry_duration_ms: 2050, retry_attempts: [
      { status: 200, elapsed_ms: 50, stream_status: 429, stream_failure_ms: 2050 },
      { status: 200, elapsed_ms: 100 },
    ] }
    const wrapper = mount(UsageRetryDetails, { props: { row } })
    await wrapper.get('button').trigger('click')
    const [failed, success] = wrapper.findAll('li')
    expect(failed.text()).toContain('HTTP 200')
    expect(failed.text()).toContain('429')
    expect(failed.text()).toContain('50ms')
    expect(failed.text()).toContain('2.05s')
    expect(success.text()).not.toContain('429')
  })

  it('only expands the selected request and never emits a row click', async () => {
    const click = vi.fn()
    const row = { retry_count: 1, retry_duration_ms: 812, retry_attempts: [{ status: 429, elapsed_ms: 312 }, { status: 200, elapsed_ms: 88 }] }
    const wrapper = mount({
      components: { UsageRetryDetails },
      setup: () => ({ row, click }),
      template: '<div @click="click"><UsageRetryDetails v-for="id in 2" :key="id" :row="row" /></div>',
    })
    expect(wrapper.findAll('li')).toHaveLength(0)
    const [one, two] = wrapper.findAll('button')
    await one.trigger('click')
    expect(one.attributes('aria-expanded')).toBe('true')
    expect(two.attributes('aria-expanded')).toBe('false')
    expect(wrapper.findAll('li').map(el => el.text())).toEqual([expect.stringContaining('HTTP 429'), expect.stringContaining('HTTP 200')])
    expect(wrapper.text()).toContain('812ms')
    await one.trigger('click')
    expect(wrapper.findAll('li')).toHaveLength(0)
    expect(click).not.toHaveBeenCalled()
  })

  it('distinguishes unknown, zero and historical retries without inventing attempts', async () => {
    const wrapper = mount(UsageRetryDetails, { props: { row: {} } })
    expect(wrapper.text()).toBe('-')
    await wrapper.setProps({ row: { retry_count: 0 } })
    expect(wrapper.text()).toContain('usage.withoutRetries')
    expect(wrapper.find('button').exists()).toBe(false)
    await wrapper.setProps({ row: { retry_count: 3 } })
    await wrapper.get('button').trigger('click')
    expect(wrapper.text()).toContain('usage.attemptTotal:4')
    expect(wrapper.text()).toContain('usage.noAttemptTrace')
    expect(wrapper.text()).not.toContain('0ms')
  })
})
