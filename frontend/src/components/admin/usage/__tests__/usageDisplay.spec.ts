import { afterEach, describe, expect, it, vi } from 'vitest'
import { effectScope, nextTick, ref } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { activeDisplay, displayKey, hitRate, loadDisplay, moveField, preset, saveDisplay, selectFields } from '../usageDisplay'
import UsageDisplayGrid from '../UsageDisplayGrid.vue'
import UsageStatsCards from '../UsageStatsCards.vue'
import { useUsageDisplaySnapshot } from '../useUsageDisplaySnapshot'
import { getDashboardOverview } from '@/api/admin/ops'
import type { AdminUsageLog } from '@/types'
import type { AdminUsageStatsResponse } from '@/api/admin/usage'

vi.mock('@/api/admin/ops', () => ({ getDashboardOverview: vi.fn() }))
const global = { plugins: [createI18n({ legacy: false, locale: 'zh', missingWarn: false, fallbackWarn: false })] }
const key = displayKey({ id: 11, role: 'admin' })
afterEach(() => { localStorage.clear(); vi.clearAllMocks() })

describe('admin display preferences', () => {
  it('migrates split columns and respects the version where request ID became opt-in', () => {
    localStorage.setItem('usage-hidden-columns', JSON.stringify(['tokens', 'retry', 'latency', 'username']))
    localStorage.setItem('usage-hidden-columns-version', 'request-id-hidden-by-default')
    localStorage.setItem('usage-error-hidden-columns', JSON.stringify(['platform', 'api_key']))
    const prefs = loadDisplay(key)
    expect(prefs.usage.fields).toEqual(expect.arrayContaining(['rate', 'id', 'agent', 'keyName']))
    for (const field of ['upstream', 'routeGateway', 'output', 'uncached', 'cacheTokens', 'speed', 'retryTime', 'username']) {
      expect(prefs.usage.fields).not.toContain(field)
    }
    expect(prefs.error.fields).not.toContain('gateway')
    expect(prefs.error.fields).not.toContain('keyName')
    expect(prefs.summary.fields).toContain('cpu')
    localStorage.removeItem('usage-hidden-columns')
    expect(loadDisplay(key)).toEqual(prefs)
    expect(loadDisplay(displayKey({ id: 11, role: 'user' })).usage.fields).toHaveLength(25)
    expect(loadDisplay(displayKey({ id: 12, role: 'admin' })).usage.fields).toHaveLength(25)
  })
  it('restores hidden positions after reload, constrains resources, projects only active report modules', () => {
    const prefs = loadDisplay(key)
    moveField('usage', prefs.usage, 'upload', 'first')
    selectFields('usage', prefs.usage, ['upload'], false)
    selectFields('report', prefs.report, ['first', 'total', 'speed', 'rate'], false)
    expect(activeDisplay('report', prefs.report).order[0]).toBe('timing')
    moveField('summary', prefs.summary, 'memory', 'cpu')
    moveField('summary', prefs.summary, 'memory', 'requests')
    expect(saveDisplay(key, prefs)).toBe(true)
    const loaded = loadDisplay(key)
    expect(loaded.summary.order.slice(-2)).toEqual(['memory', 'cpu'])
    selectFields('usage', loaded.usage, ['upload'], true)
    expect(activeDisplay('usage', loaded.usage).order.slice(-6)).toEqual(['first', 'upload', 'total', 'speed', 'retry', 'retryTime'])
  })
  it('drops invalid fields and cannot persist without an identity', () => {
    localStorage.setItem(key, JSON.stringify({ usage: { fields: ['id', 'id', 'secret'], order: ['secret'] }, report: {} }))
    expect(loadDisplay(key).usage).toEqual({ fields: ['id'], order: ['id'] })
    expect(loadDisplay(key).report).toEqual(preset('report'))
    expect(saveDisplay('', loadDisplay(key))).toBe(false)
  })
})

describe('admin display rows and overview', () => {
  it('requests cross-page latency ordering and clears hidden sort criteria', async () => {
    const display = ['upload', 'first', 'total', 'speed']
    const w = mount(UsageDisplayGrid, { global, props: { display, data: [{ id: 1 }] as AdminUsageLog[], serverSideSort: true } })
    for (const key of display) await w.get('select').setValue(`${key}:desc`)
    await w.setProps({ display: ['first'] })
    expect(w.emitted('sort')).toEqual(['body_read_ms', 'first_token_ms', 'duration_ms', 'output_tps', 'created_at'].map(k => [k, 'desc']))
    w.unmount()
  })
  it('keeps visible latency metrics together and sorts by full-duration TPS with absent values last', async () => {
    const data = [
      { id: 1, body_read_ms: 1390, first_token_ms: 3490, duration_ms: 7410, output_tokens: 272 },
      { id: 2, first_token_ms: null, duration_ms: 300000, output_tokens: 0 },
      { id: 3, first_token_ms: 11000, duration_ms: 12000, output_tokens: 960 },
    ] as AdminUsageLog[]
    const w = mount(UsageDisplayGrid, { global, props: { data, inspect: true, display: ['upload', 'first', 'total', 'speed'] } })
    const values = w.get('[data-row="1"]').findAll('[data-field]').map(n => n.text())
    expect(values).toEqual(['1.39s', '3.49s', '7.41s', '36.7 tok/s'])
    expect(w.get('[data-row="2"] .latency-cell').attributes('style')).toContain('--top: #ef4444')
    await w.get('select').setValue('speed:desc')
    expect(w.findAll('[data-row]').map(n => n.attributes('data-row'))).toEqual(['3', '1', '2'])
    await w.get('[data-row="3"]').trigger('click')
    await w.get('[aria-label="下一条"]').trigger('click')
    expect(w.get('[aria-selected=true]').attributes('data-row')).toBe('1')
    await w.setProps({ inspect: false })
    expect(w.find('.usage-drawer').exists()).toBe(false)
  })
  it('uses summed token counts, distinguishes missing from zero, and marks stale resources', () => {
    expect(hitRate(9000, 500, 500)).toBe(90)
    expect(hitRate(9000, 11000, 0)).toBe(45)
    expect(hitRate(null, 200, 5)).toBeNull()
    expect(hitRate(0, 0, 0)).toBeNull()
    expect(hitRate(0, 8, 0)).toBe(0)
    const w = mount(UsageStatsCards, { global, props: {
      display: preset('summary').order,
      stats: { total_cache_read_tokens: 18000, total_input_tokens: 11500, total_cache_creation_tokens: 500, total_actual_cost: 0 } as AdminUsageStatsResponse,
      snapshot: { id: 1, window_minutes: 1, created_at: '2020-01-01T00:00:00Z', cpu_source: 'host',
        memory_used_mb: 6400, memory_total_mb: 16384, cpu_usage_percent: 0 },
    } })
    expect(w.get('[data-stat=hit]').text()).toContain('60.0%')
    expect(w.get('[data-stat=spend]').text()).toContain('$0.0000')
    expect(w.get('[data-stat=p50] strong').text()).toBe('-')
    expect(w.get('[data-stat=cpu]').text()).toContain('宿主机')
    expect(w.get('[data-stat=memory]').text()).toContain('运维快照')
    expect(w.get('[data-stat=memory]').text()).toContain('6.25 / 16 GiB')
    expect(w.get('.resources').text()).toContain('已过期')
  })
  it('can recover missing aggregates only when all filtered rows are present', async () => {
    const w = mount(UsageStatsCards, { global, props: {
      display: ['p50', 'requests'], stats: { total_requests: 3 } as AdminUsageStatsResponse,
      completeRows: [{ first_token_ms: 1000, retry_count: 2 }, { first_token_ms: null, retry_count: 0 }, { first_token_ms: 2000, retry_count: 1 }],
    } })
    expect(w.get('[data-stat=p50] strong').text()).toBe('1.50s')
    expect(w.get('[data-stat=requests] small').text()).toBe('重试 3')
    await w.setProps({ stats: { total_requests: 4 } as AdminUsageStatsResponse })
    expect(w.get('[data-stat=p50] strong').text()).toBe('-')
    expect(w.get('[data-stat=requests] small').text()).toBe('重试 -')
  })
  it('cancels obsolete Ops calls and hides unauthorized resources', async () => {
    const identity = ref('')
    const scope = effectScope()
    const api = vi.mocked(getDashboardOverview)
    api.mockReturnValueOnce(new Promise(() => {})).mockRejectedValueOnce({ status: 403 })
    const state = scope.run(() => useUsageDisplaySnapshot(identity, ref(true)))!
    expect(api).not.toHaveBeenCalled()
    identity.value = 'admin1'
    await nextTick()
    identity.value = 'admin2'
    await flushPromises()
    expect(api.mock.calls[0][1]?.signal?.aborted).toBe(true)
    expect(state.showResources.value).toBe(false)
    scope.stop()
  })
})
