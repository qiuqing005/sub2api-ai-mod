import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'

import AccountsView from '../AccountsView.vue'

const {
  listAccounts,
  listWithEtag,
  batchRefresh,
  getBatchTodayStats,
  getUpstreamBillingProbeSettings,
  getAllProxies,
  getAllGroups,
  showError
} = vi.hoisted(() => ({
  listAccounts: vi.fn(),
  listWithEtag: vi.fn(),
  batchRefresh: vi.fn(),
  getBatchTodayStats: vi.fn(),
  getUpstreamBillingProbeSettings: vi.fn(),
  getAllProxies: vi.fn(),
  getAllGroups: vi.fn(),
  showError: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      list: listAccounts,
      listWithEtag,
      getBatchTodayStats,
      getUpstreamBillingProbeSettings,
      batchDelete: vi.fn(),
      batchClearError: vi.fn(),
      batchRefresh,
      bulkUpdate: vi.fn()
    },
    proxies: {
      getAllWithCount: getAllProxies
    },
    groups: {
      getAll: getAllGroups
    }
  }
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError,
    showSuccess: vi.fn(),
    showInfo: vi.fn()
  })
}))

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({
    token: 'test-token'
  })
}))

vi.mock('@/composables/useAdminExtensions', async () => ({
  ...await vi.importActual<typeof import('@/composables/useAdminExtensions')>('@/composables/useAdminExtensions'),
  provideAdminExtensions: () => ({ value: { codex_strategy_enabled: true } })
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      locale: { value: 'zh' },
      t: (key: string) => key
    })
  }
})

const makeAccounts = (count: number) => Array.from({ length: count }, (_, index) => ({
  id: index + 1,
  name: `account-${index + 1}`,
  platform: 'grok',
  type: 'oauth',
  status: 'active',
  schedulable: true,
  created_at: '2026-07-23T00:00:00Z',
  updated_at: '2026-07-23T00:00:00Z'
}))

const AccountBulkActionsBarStub = {
  props: ['selectedIds', 'totalResults', 'selectingAll', 'allResultsSelected'],
  emits: ['select-all-results', 'select-page', 'clear', 'refresh-token', 'edit-selected', 'edit-filtered'],
  template: `
    <div>
      <span data-test="selected-count">{{ selectedIds.length }}</span>
      <span data-test="total-results">{{ totalResults }}</span>
      <span data-test="all-results-selected">{{ String(allResultsSelected) }}</span>
      <button data-test="select-page" @click="$emit('select-page')">select page</button>
      <button data-test="select-all-results" @click="$emit('select-all-results')">select all</button>
      <button data-test="edit-selected" @click="$emit('edit-selected')">edit selected</button>
      <button data-test="edit-filtered" @click="$emit('edit-filtered')">edit filtered</button>
      <button data-test="clear" @click="$emit('clear')">clear</button>
      <button data-test="refresh-token" @click="$emit('refresh-token')">refresh token</button>
    </div>
  `
}

const AccountTableFiltersStub = {
  emits: ['change'],
  template: '<button data-test="change-filter" @click="$emit(\'change\')">change filter</button>'
}

const mountView = () => mount(AccountsView, {
  global: {
    stubs: {
      AppLayout: { template: '<div><slot /></div>' },
      TablePageLayout: {
        template: '<div><slot name="filters" /><slot name="table" /><slot name="pagination" /></div>'
      },
      DataTable: {
        props: ['data'],
        template: '<div data-test="data-table"><div v-for="row in data" :key="row.id"><slot name="cell-select" :row="row" /></div></div>'
      },
      Pagination: true,
      ConfirmDialog: true,
      AccountTableActions: { template: '<div><slot name="beforeCreate" /><slot name="after" /></div>' },
      AccountTableFilters: AccountTableFiltersStub,
      AccountBulkActionsBar: AccountBulkActionsBarStub,
      UpstreamBatchPanel: true,
      AccountActionMenu: true,
      ImportDataModal: true,
      ReAuthAccountModal: true,
      AccountTestModal: true,
      AccountStatsModal: true,
      ScheduledTestsPanel: true,
      SyncFromCrsModal: true,
      TempUnschedStatusModal: true,
      ErrorPassthroughRulesModal: true,
      TLSFingerprintProfilesModal: true,
      CreateAccountModal: true,
      EditAccountModal: true,
      BulkEditAccountModal: {
        props: ['target', 'accountIds'],
        template: `<div data-test="eligible" :data-mode="target?.mode" :data-ids="accountIds.join()"
          :data-platforms="target?.selectedPlatforms.join()" :data-types="target?.selectedTypes.join()"
          :data-complete="target?.metadataComplete" :data-environment="target?.environmentEligible">{{ target?.codexStrategyEligible }}</div>`
      },
      PlatformTypeBadge: true,
      AccountCapacityCell: true,
      AccountStatusIndicator: true,
      AccountTodayStatsCell: true,
      AccountGroupsCell: true,
      AccountUsageCell: true,
      Icon: true
    }
  }
})

describe('admin AccountsView select all filtered results', () => {
  beforeEach(() => {
    localStorage.clear()
    listAccounts.mockReset()
    listWithEtag.mockReset()
    batchRefresh.mockReset()
    getBatchTodayStats.mockReset()
    getUpstreamBillingProbeSettings.mockReset()
    getAllProxies.mockReset()
    getAllGroups.mockReset()
    showError.mockReset()

    listWithEtag.mockResolvedValue({
      notModified: true,
      etag: null,
      data: null
    })
    getBatchTodayStats.mockResolvedValue({ stats: {} })
    getUpstreamBillingProbeSettings.mockResolvedValue({ enabled: true, interval_minutes: 30 })
    getAllProxies.mockResolvedValue([])
    getAllGroups.mockResolvedValue([])
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('keeps the opened selection independent of a late filtered preview and live checkboxes', async () => {
    const page = { items: makeAccounts(2), total: 2, page: 1, page_size: 20, pages: 1 }
    listAccounts.mockResolvedValue(page)
    const wrapper = mountView()
    await flushPromises()
    let finish!: (value: typeof page) => void
    listAccounts.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    await wrapper.get('[data-test="edit-filtered"]').trigger('click')
    await wrapper.get('[data-test="select-page"]').trigger('click')
    await wrapper.get('[data-test="edit-selected"]').trigger('click')
    finish(page)
    await flushPromises()
    const modal = wrapper.get('[data-test="eligible"]')
    expect(modal.attributes('data-mode')).toBe('selected')
    await wrapper.get('[data-test="clear"]').trigger('click')
    expect(modal.attributes('data-ids')).toBe('1,2')
    wrapper.unmount()
  })

  it.each([
    ['openai', 101, 'ollama_cloud,openai'],
    ['ollama_cloud', 101, 'ollama_cloud'],
    ['ollama_cloud', 100, '']
  ] as const)('checks the 101st filtered row (%s, id %i) before authorizing platform settings', async (platform, id, expected) => {
    const items = makeAccounts(100).map(row => ({ ...row, platform: 'ollama_cloud', type: 'apikey' }))
    const first = { items, total: 101, page: 1, page_size: 100, pages: 2 }
    listAccounts.mockResolvedValue(first)
    const wrapper = mountView()
    await flushPromises()
    let finish!: (result: typeof first) => void
    listAccounts.mockResolvedValueOnce(first).mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    await wrapper.get('[data-test="edit-filtered"]').trigger('click')
    await flushPromises()
    const modal = wrapper.get('[data-test="eligible"]')
    expect(modal.attributes('data-platforms')).toBe('')
    expect(modal.attributes('data-types')).toBe('')
    expect(modal.attributes('data-complete')).toBe('false')
    expect(listAccounts).toHaveBeenLastCalledWith(2, 100, expect.objectContaining({ lite: '1' }))
    finish({ ...first, page: 2, items: [{ ...items[0], id, platform }] })
    await flushPromises()
    expect(modal.attributes('data-platforms')).toBe(expected)
    expect(modal.attributes('data-complete')).toBe(String(id === 101))
    wrapper.unmount()
  })

  it.each(['openai', 'ollama_cloud'])('keeps off-page %s metadata and rejects an unknown selected ID', async platform => {
    const first = { ...makeAccounts(1)[0], platform: 'ollama_cloud', type: 'apikey' }
    const last = { ...first, id: 2, platform }
    listAccounts.mockImplementation(async (page: number, size: number) => size === 1000
      ? { items: [first, last], total: 2, page, page_size: size, pages: 1 }
      : { items: [first], total: 2, page, page_size: 1, pages: 2 })
    const wrapper = mountView()
    await flushPromises()
    await wrapper.get('[data-test="select-all-results"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-test="edit-selected"]').trigger('click')
    const modal = wrapper.get('[data-test="eligible"]')
    expect(modal.attributes('data-platforms')).toBe(platform === 'openai' ? 'ollama_cloud,openai' : 'ollama_cloud')
    expect(modal.attributes('data-complete')).toBe('true')

    wrapper.getComponent({ name: 'UpstreamBatchPanel' }).vm.$emit('select', [1, 3])
    await flushPromises()
    await wrapper.get('[data-test="edit-selected"]').trigger('click')
    expect(modal.attributes('data-ids')).toBe('1,3')
    expect(modal.attributes('data-platforms')).toBe('')
    expect(modal.attributes('data-types')).toBe('')
    expect(modal.attributes('data-complete')).toBe('false')
    wrapper.unmount()
  })

  it.each([
    { name: 'keeps only failed accounts selected', result: { total: 3, success: 2, failed: 1, errors: [{ account_id: 2, error: 'no refresh token available' }] }, expectedIds: [2] },
    { name: 'clears the selection after every account succeeds', result: { total: 3, success: 3, failed: 0 }, expectedIds: [] },
    { name: 'keeps the original selection when failure details are missing', result: { total: 3, success: 2, failed: 1 }, expectedIds: [1, 2, 3] },
  ])('$name after a batch token refresh and table reload', async ({ result, expectedIds }) => {
    listAccounts.mockResolvedValue({ items: makeAccounts(3), total: 3, page: 1, page_size: 20, pages: 1 })
    batchRefresh.mockResolvedValue(result)
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    const wrapper = mountView()
    await flushPromises()
    await wrapper.get('[data-test="select-page"]').trigger('click')
    await wrapper.get('[data-test="refresh-token"]').trigger('click')
    await flushPromises()

    expect(batchRefresh).toHaveBeenCalledWith([1, 2, 3])
    expect(listAccounts).toHaveBeenCalledTimes(2)
    expect(wrapper.getComponent(AccountBulkActionsBarStub).props('selectedIds')).toEqual(expectedIds)
    expect(wrapper.findAll<HTMLInputElement>('[data-test="data-table"] input').map(input => input.element.checked))
      .toEqual([1, 2, 3].map(id => expectedIds.includes(id)))
    if (result.failed > 0) {
      expect(showError).toHaveBeenCalledWith('admin.accounts.bulkActions.partialSuccess')
      await wrapper.get('[data-test="refresh-token"]').trigger('click')
      await flushPromises()
      expect(batchRefresh).toHaveBeenLastCalledWith(expectedIds)
    }
    wrapper.unmount()
  })

  it.each([
    ['oauth', null, true], ['setup-token', null, true], ['apikey', null, false], ['oauth', 1, false]
  ] as const)('checks off-page %s (parent %s) for selected and filtered Codex strategies', async (type, parent, eligible) => {
    const first = { ...makeAccounts(1)[0], platform: 'openai' }
    const last = { ...first, id: 2, type, parent_account_id: parent }
    listAccounts.mockImplementation(async (page: number, size: number) => size === 1000
      ? { items: [first, last], total: 2, page: 1, page_size: size, pages: 1 }
      : { items: [page === 1 ? first : last], total: 2, page, page_size: 1, pages: 2 })
    const wrapper = mountView()
    await flushPromises()
    await wrapper.get('[data-test="select-all-results"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-test="edit-selected"]').trigger('click')
    expect(wrapper.get('[data-test="eligible"]').text()).toBe(String(eligible))
    await wrapper.get('[data-test="edit-filtered"]').trigger('click')
    await flushPromises()
    expect(listAccounts).toHaveBeenCalledWith(2, 1, expect.objectContaining({ lite: '1', include_scheduler_score: '0' }))
    expect(wrapper.get('[data-test="eligible"]').text()).toBe(String(eligible))
    wrapper.unmount()
  })

  it('keeps the environment editor available when the only eligible login is on a later page', async () => {
    const first = { ...makeAccounts(1)[0], type: 'apikey' }
    const last = { ...first, id: 2, type: 'oauth', platform: 'gemini' }
    listAccounts.mockImplementation(async (page: number, size: number) => size === 1000
      ? { items: [first, last], total: 2, page: 1, page_size: size, pages: 1 }
      : { items: [page === 1 ? first : last], total: 2, page, page_size: 1, pages: 2 })
    const wrapper = mountView()
    await flushPromises()
    await wrapper.get('[data-test="select-all-results"]').trigger('click')
    await flushPromises()
    for (const mode of ['selected', 'filtered']) {
      await wrapper.get(`[data-test="edit-${mode}"]`).trigger('click')
      await flushPromises()
      expect(wrapper.get('[data-test="eligible"]').attributes('data-environment')).toBe('true')
      expect(wrapper.get('[data-test="eligible"]').text()).toBe('false')
    }
    wrapper.unmount()
  })

  it('selects all matching IDs in one commit and clears the selection when filters change', async () => {
    const allAccounts = makeAccounts(45)
    listAccounts.mockImplementation(async (_page: number, pageSize: number) => {
      if (pageSize === 1000) {
        return {
          items: allAccounts,
          total: 45,
          page: 1,
          page_size: 1000,
          pages: 1
        }
      }
      return {
        items: allAccounts.slice(0, 20),
        total: 45,
        page: 1,
        page_size: 20,
        pages: 3
      }
    })

    const wrapper = mountView()
    await flushPromises()

    await wrapper.get('[data-test="select-all-results"]').trigger('click')
    await flushPromises()

    expect(wrapper.get('[data-test="selected-count"]').text()).toBe('45')
    expect(wrapper.get('[data-test="total-results"]').text()).toBe('45')
    expect(wrapper.get('[data-test="all-results-selected"]').text()).toBe('true')
    expect(listAccounts).toHaveBeenCalledWith(1, 1000, expect.objectContaining({
      lite: '1',
      include_scheduler_score: '0'
    }))

    vi.useFakeTimers()
    listAccounts.mockResolvedValueOnce({ items: makeAccounts(1), total: 1, page: 1, page_size: 20, pages: 1 })
    await wrapper.get('[data-test="change-filter"]').trigger('click')

    expect(wrapper.get('[data-test="selected-count"]').text()).toBe('0')
    expect(wrapper.get('[data-test="all-results-selected"]').text()).toBe('false')

    await vi.advanceTimersByTimeAsync(300)
    await flushPromises()
    expect(wrapper.get('[data-test="total-results"]').text()).toBe('1')
    wrapper.unmount()
  })

  it('keeps the original page selection when loading all results fails', async () => {
    const currentPage = makeAccounts(20)
    listAccounts.mockImplementation(async (_page: number, pageSize: number) => {
      if (pageSize === 1000) {
        throw new Error('load all failed')
      }
      return {
        items: currentPage,
        total: 45,
        page: 1,
        page_size: 20,
        pages: 3
      }
    })

    const wrapper = mountView()
    await flushPromises()

    await wrapper.get('[data-test="select-page"]').trigger('click')
    expect(wrapper.get('[data-test="selected-count"]').text()).toBe('20')

    await wrapper.get('[data-test="select-all-results"]').trigger('click')
    await flushPromises()

    expect(wrapper.get('[data-test="selected-count"]').text()).toBe('20')
    expect(wrapper.get('[data-test="all-results-selected"]').text()).toBe('false')
    expect(showError).toHaveBeenCalledWith('admin.accounts.bulkActions.selectAllFailed')
    wrapper.unmount()
  })
})
