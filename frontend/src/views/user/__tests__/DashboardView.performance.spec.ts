import { expect, it, vi } from 'vitest'
import { flushPromises, shallowMount } from '@vue/test-utils'
import Dashboard from '../DashboardView.vue'

const mocks = vi.hoisted(() => ({
  user: vi.fn(), summary: vi.fn(), recent: vi.fn()
}))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ refreshUser: mocks.user, isSimpleMode: false, user: { balance: 42 } }) }))
vi.mock('@/api/user', () => ({ getMyPlatformQuotas: async () => ({}) }))
vi.mock('@/api/usage', () => ({ usageAPI: {
  getDashboardStats: mocks.summary, query: mocks.recent,
  getDashboardTrend: async () => ({}), getDashboardModels: async () => ({})
} }))

it('loads summary alongside the profile and requests exactly the visible recent rows', async () => {
  let release!: () => void
  mocks.user.mockReturnValue(new Promise<void>(resolve => { release = resolve }))
  mocks.summary.mockResolvedValue({ total_requests: 7 })
  const rows = Array.from({ length: 5 }, (_, id) => ({ id }))
  mocks.recent.mockResolvedValue({ items: rows })
  const page = shallowMount(Dashboard, { global: { stubs: {
    AppLayout: { template: '<main><slot/></main>' }
  } } })
  expect(mocks.summary).toHaveBeenCalledTimes(1)
  expect(mocks.recent).toHaveBeenCalledWith({
    page: 1, page_size: 5, start_date: expect.any(String), end_date: expect.any(String)
  })
  expect(page.findComponent({ name: 'UserDashboardStats' }).exists()).toBe(false)
  release()
  await flushPromises()
  expect(page.getComponent({ name: 'UserDashboardStats' }).props('balance')).toBe(42)
  expect(page.getComponent({ name: 'UserDashboardRecentUsage' }).props('data')).toEqual(rows)
  page.unmount()
})
