import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import AdminOrdersView from '../AdminOrdersView.vue'

const api = vi.hoisted(() => ({ getOrders: vi.fn(), queryRefund: vi.fn(), refundOrder: vi.fn() }))
vi.mock('@/api/admin/payment', () => ({ adminPaymentAPI: api, default: api }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showSuccess: vi.fn(), showError: vi.fn() }) }))
vi.mock('vue-i18n', async (original) => ({
  ...await original<typeof import('vue-i18n')>(),
  useI18n: () => ({ t: (key: string) => key })
}))
enableAutoUnmount(afterEach)

describe('admin refund recovery', () => {
  it.each(['REFUNDING', 'REFUND_PENDING'])('queries %s without submitting another refund', async (status) => {
    vi.clearAllMocks()
    api.getOrders.mockResolvedValue({ data: { items: [{ id: 81, status }], total: 1 } })
    let finish!: () => void
    api.queryRefund.mockImplementation(() => new Promise(resolve => {
      finish = () => resolve({ data: { success: true } })
    }))
    const wrapper = mount(AdminOrdersView, {
      global: { stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        OrderTable: { props: ['orders'], template: '<div v-for="row in orders" :key="row.id"><slot name="actions" :row="row" /></div>' },
        Icon: true, BaseDialog: true, AdminRefundDialog: true, Pagination: true, Select: true
      } }
    })
    await flushPromises()
    const query = wrapper.findAll('button').find(b => b.text() === 'payment.admin.queryRefundStatus')!
    expect(wrapper.text()).not.toContain('payment.admin.retryRefund')
    await query.trigger('click')
    expect(query.attributes('disabled')).toBeDefined()
    await query.trigger('click')
    expect(api.queryRefund).toHaveBeenCalledTimes(1)
    expect(api.queryRefund).toHaveBeenCalledWith(81)
    finish()
    await flushPromises()
    expect(api.getOrders).toHaveBeenCalledTimes(2)
    expect(api.refundOrder).not.toHaveBeenCalled()
  })
})
