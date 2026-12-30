import { describe, expect, it, vi, beforeEach } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import BulkEditAccountModal from '../BulkEditAccountModal.vue'
import ModelWhitelistSelector from '../ModelWhitelistSelector.vue'
import { adminAPI } from '@/api/admin'
import { setDialogDraftUserIdResolver } from '@/composables/useDialogDraft'

const { showError, showSuccess, translate } = vi.hoisted(() => ({
  showError: vi.fn(),
  showSuccess: vi.fn(),
  translate: vi.fn((key: string) => key)
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError,
    showSuccess,
    showInfo: vi.fn()
  })
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      bulkUpdate: vi.fn(),
      checkMixedChannelRisk: vi.fn()
    }
  }
}))

vi.mock('@/api/admin/accounts', () => ({
  getAntigravityDefaultModelMapping: vi.fn()
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: translate
    })
  }
})

function mountModal(extraProps: Record<string, unknown> = {}) {
  return mount(BulkEditAccountModal, {
    props: {
      show: true,
      accountIds: [1, 2],
      selectedPlatforms: ['antigravity'],
      selectedTypes: ['apikey'],
      proxies: [],
      groups: [],
      ...extraProps
    } as any,
    global: {
      stubs: {
        BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
        ConfirmDialog: true,
        Select: {
          props: ['modelValue', 'options'],
          emits: ['update:modelValue'],
          template: `
            <select
              v-bind="$attrs"
              :value="modelValue"
              @change="$emit('update:modelValue', $event.target.value)"
            >
              <option v-for="option in options" :key="option.value" :value="option.value">
                {{ option.label }}
              </option>
            </select>
          `
        },
        ProxySelector: true,
        GroupSelector: true,
        Icon: true
      }
    }
  })
}

describe('BulkEditAccountModal', () => {
  beforeEach(() => {
    vi.mocked(adminAPI.accounts.bulkUpdate).mockReset()
    vi.mocked(adminAPI.accounts.checkMixedChannelRisk).mockReset()
    showError.mockReset()
    showSuccess.mockReset()
    translate.mockClear()

    vi.mocked(adminAPI.accounts.bulkUpdate).mockResolvedValue({
      success: 2,
      failed: 0,
      results: []
    } as any)
    vi.mocked(adminAPI.accounts.checkMixedChannelRisk).mockResolvedValue({
      has_risk: false
    } as any)
  })

  it('discards the pending risk check when the selection is cancelled and replaced', async () => {
    let finish!: (result: { has_risk: boolean }) => void
    vi.mocked(adminAPI.accounts.checkMixedChannelRisk).mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    const wrapper = mountModal({
      target: { mode: 'selected', accountIds: [1, 2], selectedPlatforms: ['antigravity'], selectedTypes: ['apikey'] }
    })
    await wrapper.get('#bulk-edit-groups-enabled').setValue(true)
    wrapper.getComponent({ name: 'GroupSelector' }).vm.$emit('update:modelValue', [17])
    await nextTick()
    await wrapper.get('form').trigger('submit')
    expect(adminAPI.accounts.checkMixedChannelRisk).toHaveBeenCalledTimes(1)
    await wrapper.get('button.btn-secondary').trigger('click')
    expect(wrapper.emitted('close')).toBeTruthy()
    await wrapper.setProps({ show: false })
    await wrapper.setProps({ accountIds: [3, 4] })
    finish({ has_risk: false })
    await flushPromises()
    expect(adminAPI.accounts.bulkUpdate).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('binds risk confirmation to the checked groups and original account IDs exactly once', async () => {
    const ids = [1, 2]
    const groups = [17]
    const wrapper = mountModal({ accountIds: [3, 4], target: { mode: 'selected', accountIds: ids } })
    let finish!: (result: { has_risk: boolean }) => void
    vi.mocked(adminAPI.accounts.checkMixedChannelRisk).mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    await wrapper.get('#bulk-edit-groups-enabled').setValue(true)
    wrapper.getComponent({ name: 'GroupSelector' }).vm.$emit('update:modelValue', groups)
    await wrapper.get('form').trigger('submit')
    await wrapper.get('form').trigger('submit')
    expect(adminAPI.accounts.checkMixedChannelRisk).toHaveBeenCalledTimes(1)
    groups.push(18)
    ids.push(5)
    finish({ has_risk: true })
    await flushPromises()
    expect(adminAPI.accounts.checkMixedChannelRisk).toHaveBeenCalledWith({ platform: 'antigravity', group_ids: [17] })
    const dialog = wrapper.getComponent({ name: 'ConfirmDialog' })
    expect(dialog.props('show')).toBe(true)
    expect(adminAPI.accounts.bulkUpdate).not.toHaveBeenCalled()
    dialog.vm.$emit('confirm')
    dialog.vm.$emit('confirm')
    await flushPromises()
    expect(vi.mocked(adminAPI.accounts.bulkUpdate).mock.calls).toEqual([
      [[1, 2], { group_ids: [17], confirm_mixed_channel_risk: true }]
    ])
    wrapper.unmount()
  })

  it('retries a 409 against the submitted filter only and does not carry consent to the next submit', async () => {
    const filters = { group: '2', status: 'active' }
    const wrapper = mountModal({ target: { mode: 'filtered', filters } })
    vi.mocked(adminAPI.accounts.bulkUpdate)
      .mockRejectedValueOnce({ status: 409, error: 'mixed_channel_warning', message: 'risk' })
      .mockResolvedValueOnce({ success: 0, failed: 1, results: [] })
    await wrapper.get('#bulk-edit-status-enabled').setValue(true)
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    filters.group = '3'
    const dialog = wrapper.getComponent({ name: 'ConfirmDialog' })
    expect(dialog.props('message')).toBe('risk')
    dialog.vm.$emit('confirm')
    await flushPromises()
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenLastCalledWith({
      filters: { group: '2', status: 'active' }, status: 'active', confirm_mixed_channel_risk: true
    })
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenLastCalledWith({ filters, status: 'active' })
    wrapper.unmount()
  })

  it.each(['success', '409'])('ignores a late %s when a new bulk dialog opens', async result => {
    let finish!: () => void
    vi.mocked(adminAPI.accounts.bulkUpdate).mockReturnValueOnce(new Promise((resolve, reject) => {
      finish = () => result === 'success' ? resolve({ success: 2, failed: 0, results: [] }) :
        reject({ status: 409, error: 'mixed_channel_warning', message: 'obsolete' })
    }))
    const wrapper = mountModal()
    await wrapper.get('#bulk-edit-status-enabled').setValue(true)
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledTimes(1)
    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true, accountIds: [3, 4] })
    finish()
    await flushPromises()
    const dialog = wrapper.getComponent({ name: 'ConfirmDialog' })
    expect(dialog.props('show')).toBe(false)
    dialog.vm.$emit('confirm')
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledTimes(1)
    expect(wrapper.emitted('updated')).toBeUndefined()
    expect(wrapper.emitted('close')).toBeUndefined()
    expect(showSuccess).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('previews passthrough conflicts and opens the matching section without changing the filter', async () => {
    const wrapper = mountModal({ selectedPlatforms: ['openai'], selectedTypes: ['oauth'] })
    await wrapper.get('#bulk-edit-model-restriction-enabled').setValue(true)
    await wrapper.get('#bulk-edit-openai-passthrough-enabled').setValue(true)
    await wrapper.get('#bulk-edit-openai-passthrough-toggle').trigger('click')
    expect(wrapper.find('[data-testid="locate-conditional"]').exists()).toBe(true)
    await wrapper.get('#bulk-edit-openai-passthrough-model-filter-enabled').setValue(true)
    await wrapper.get('[data-testid="locate-filter"]').trigger('click')
    expect(wrapper.get<HTMLDetailsElement>('[data-account-section="models"]').element.open).toBe(true)
    expect(wrapper.get<HTMLInputElement>('[data-testid="bulk-openai-passthrough-model-filter"]').element.checked).toBe(false)
    expect(adminAPI.accounts.bulkUpdate).not.toHaveBeenCalled()
  })

  it('applies only checked rows and submits no template credentials or unavailable proxy', async () => {
    const key = 'sub2api:account-templates:v1:704'
    setDialogDraftUserIdResolver(() => 704)
    localStorage.setItem(key, JSON.stringify([{ concurrency: 8, priority: 3, flatten: true, proxy_id: 999,
      credentials: { token: 'private' }, extra: { browser_id_mode: 'auto' }, models: [{ from: 'gpt-5.2', to: 'gpt-6' }] }]))
    try {
      const wrapper = mountModal({ selectedPlatforms: ['openai'], selectedTypes: ['oauth'] })
      const details = wrapper.get<HTMLDetailsElement>('[data-testid="account-config-panel"] details')
      details.element.open = true
      await details.trigger('toggle')
      await wrapper.get('[data-testid="template-select"]').setValue('0')
      expect(details.text()).toContain('gpt-5.2 → gpt-6')
      expect(details.text()).not.toContain('private')
      expect(wrapper.get('[data-testid="template-proxy_id"]').attributes('disabled')).toBeDefined()
      expect(wrapper.get('[data-testid="template-confirm"]').attributes('disabled')).toBeDefined()
      await wrapper.get('[data-testid="template-concurrency"]').setValue(true)
      await wrapper.get('[data-testid="template-flatten"]').setValue(true)
      await wrapper.get('[data-testid="template-confirm"]').trigger('click')
      expect(adminAPI.accounts.bulkUpdate).not.toHaveBeenCalled()
      await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
      await flushPromises()
      expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
        concurrency: 8, extra: { openai_responses_flatten_namespaces: true }
      })
    } finally {
      localStorage.removeItem(key)
      setDialogDraftUserIdResolver(null)
    }
  })

  it('批量修改倍率时提示自动同步账号需要先关闭同步', async () => {
    const wrapper = mountModal()

    expect(wrapper.find('[data-testid="bulk-rate-sync-warning"]').exists()).toBe(false)
    await wrapper.get('#bulk-edit-rate-multiplier-enabled').setValue(true)

    expect(wrapper.get('[data-testid="bulk-rate-sync-warning"]').text()).toContain(
      'admin.accounts.bulkEdit.rateSyncWarning'
    )
  })

  it('后端拒绝修改同步账号倍率时展示专用错误', async () => {
    vi.mocked(adminAPI.accounts.bulkUpdate).mockRejectedValueOnce({
      status: 409,
      reason: 'UPSTREAM_BILLING_RATE_SYNC_BULK_CONFLICT',
      metadata: { count: '2' },
      message: 'conflict'
    })
    const wrapper = mountModal()

    await wrapper.get('#bulk-edit-rate-multiplier-enabled').setValue(true)
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(showError).toHaveBeenCalledWith('admin.accounts.bulkEdit.rateSyncConflict')
  })

  it('antigravity 白名单包含 Gemini 图片模型且过滤掉普通 GPT 模型', async () => {
    const wrapper = mountModal()
    const selector = wrapper.findComponent(ModelWhitelistSelector)
    expect(selector.exists()).toBe(true)

    await selector.find('div.cursor-pointer').trigger('click')

    expect(wrapper.text()).toContain('gemini-3.1-flash-image')
    expect(wrapper.text()).toContain('gemini-2.5-flash-image')
    expect(wrapper.text()).not.toContain('gpt-5.3-codex')
  })

  it('antigravity 映射预设包含图片映射并过滤 OpenAI 预设', async () => {
    const wrapper = mountModal()

    const mappingTab = wrapper.findAll('button').find((btn) => btn.text().includes('admin.accounts.modelMapping'))
    expect(mappingTab).toBeTruthy()
    await mappingTab!.trigger('click')

    expect(wrapper.text()).toContain('3.1-Flash-Image透传')
    expect(wrapper.text()).toContain('3-Pro-Image→3.1')
    expect(wrapper.text()).not.toContain('GPT-5.3 Codex Spark')
  })

  it('批量清空模型限制必须确认，取消后不修改账号', async () => {
    const confirm = vi.spyOn(window,'confirm').mockReturnValueOnce(false).mockReturnValueOnce(true)
    const wrapper = mountModal({
      selectedPlatforms: ['anthropic'],
      selectedTypes: ['apikey']
    })

    await wrapper.get('#bulk-edit-model-restriction-enabled').setValue(true)
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(confirm).toHaveBeenCalledTimes(1)
    expect(adminAPI.accounts.bulkUpdate).not.toHaveBeenCalled()
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(confirm).toHaveBeenCalledTimes(2)
    confirm.mockRestore()
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledTimes(1)
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      credentials: {
        model_mapping: {}
      }
    })
  })

  it.each([
    ['filtered', undefined, ['ollama_cloud'], false],
    ['selected', false, ['ollama_cloud'], false],
    ['filtered', true, ['ollama_cloud', 'openai'], false],
    ['filtered', true, ['ollama_cloud'], true],
    ['selected', true, ['ollama_cloud'], true]
  ] as const)('only expands the base URL for verified Ollama targets (%s, complete: %s, %j)', async (mode, metadataComplete, selectedPlatforms, expand) => {
    const filters = { status: 'active' }
    const target = mode === 'filtered' ? { mode, filters, previewCount: 101 } : { mode, accountIds: [1, 2] }
    const wrapper = mountModal({
      target: { ...target, metadataComplete, selectedPlatforms, selectedTypes: ['apikey'] }
    })
    const url = 'https://relay.example.com/v1'
    await wrapper.get('#bulk-edit-base-url-enabled').setValue(true)
    await wrapper.get('#bulk-edit-base-url').setValue(url)
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()
    const credentials = expand ? {
      base_url: url,
      api_base_urls: { chat_completions: url, responses: url, anthropic: 'https://relay.example.com' }
    } : { base_url: url }
    const update = expand ? { credentials, expected_platform: 'ollama_cloud' } : { credentials }
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith(
      ...mode === 'filtered' ? [{ filters, ...update }] : [[1, 2], update]
    )
    wrapper.unmount()
  })

  it.each([
    [true, ['typesafe'], true],
    [true, ['typesafe', 'ollama_cloud'], true],
    [true, ['typesafe', 'openai'], false],
    [false, ['typesafe'], false]
  ] as const)('clears legacy model lists only for verified compatible targets (complete: %s, %j)', async (metadataComplete, selectedPlatforms, clearLegacy) => {
    const wrapper = mountModal({
      target: { mode: 'selected', accountIds: [1, 2], metadataComplete, selectedPlatforms, selectedTypes: ['apikey'] }
    })
    await wrapper.get('#bulk-edit-model-restriction-enabled').setValue(true)
    wrapper.getComponent(ModelWhitelistSelector).vm.$emit('update:modelValue', ['jev-latest'])
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      credentials: { model_mapping: { 'jev-latest': 'jev-latest' } },
      ...(clearLegacy ? { extra: { allowed_models: null } } : {})
    })
    wrapper.unmount()
  })

  it('全部目标为 Grok OAuth 时，官方主机 base_url 作为手动端点切换正常提交', async () => {
    const wrapper = mountModal({
      selectedPlatforms: ['grok'],
      selectedTypes: ['oauth']
    })

    await wrapper.get('#bulk-edit-base-url-enabled').setValue(true)
    await wrapper.get('#bulk-edit-base-url').setValue('https://api.x.ai/v1')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledTimes(1)
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      credentials: {
        base_url: 'https://api.x.ai/v1'
      }
    })
  })

  it('所选全为 grok 时展示快捷端点，点击后填入并自动勾选 base_url', async () => {
    const wrapper = mountModal({
      selectedPlatforms: ['grok'],
      selectedTypes: ['oauth']
    })

    const presets = wrapper.findAll('[data-testid="grok-base-url-preset"]')
    expect(presets.length).toBe(5)

    // 第三个预设为区域 API (us-east-1.api.x.ai/v1)
    await presets[2].trigger('click')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledTimes(1)
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      credentials: {
        base_url: 'https://us-east-1.api.x.ai/v1'
      }
    })
  })

  it('所选含非 grok 平台时不展示快捷端点', async () => {
    const wrapper = mountModal({
      selectedPlatforms: ['grok', 'anthropic'],
      selectedTypes: ['apikey']
    })

    expect(wrapper.findAll('[data-testid="grok-base-url-preset"]').length).toBe(0)
  })

  it.each(['kimi', 'zhipu', 'deepseek', 'minimax'])('全部目标为 %s API Key 时展示请求头覆写', (platform) => {
    const wrapper = mountModal({
      selectedPlatforms: [platform],
      selectedTypes: ['apikey']
    })

    expect(wrapper.find('#bulk-edit-header-override-enabled').exists()).toBe(true)
  })

  it.each(['kimi', 'zhipu', 'deepseek', 'minimax'])('目标为 %s OAuth 时不展示请求头覆写', (platform) => {
    const wrapper = mountModal({
      selectedPlatforms: [platform],
      selectedTypes: ['oauth']
    })

    expect(wrapper.find('#bulk-edit-header-override-enabled').exists()).toBe(false)
  })

  it('全部目标为 Grok OAuth 时，第三方 base_url 正常提交', async () => {
    const wrapper = mountModal({
      selectedPlatforms: ['grok'],
      selectedTypes: ['oauth']
    })

    await wrapper.get('#bulk-edit-base-url-enabled').setValue(true)
    await wrapper.get('#bulk-edit-base-url').setValue('https://relay.example.com/v1')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledTimes(1)
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      credentials: {
        base_url: 'https://relay.example.com/v1'
      }
    })
  })

  it('混合类型选择（含 apikey）时官方主机 base_url 不拦截', async () => {
    const wrapper = mountModal({
      selectedPlatforms: ['grok'],
      selectedTypes: ['apikey', 'oauth']
    })

    await wrapper.get('#bulk-edit-base-url-enabled').setValue(true)
    await wrapper.get('#bulk-edit-base-url').setValue('https://api.x.ai/v1')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledTimes(1)
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      credentials: {
        base_url: 'https://api.x.ai/v1'
      }
    })
  })

  it.each(['oauth', 'apikey'])('OpenAI %s 仅开启自动透传时保留原有模型筛选设置', async (type) => {
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: [type]
    })

    await wrapper.get('#bulk-edit-openai-passthrough-enabled').setValue(true)
    await wrapper.get('#bulk-edit-openai-passthrough-toggle').trigger('click')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledTimes(1)
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: {
        openai_passthrough: true
      }
    })
  })

  it('OpenAI OAuth 批量编辑可开启 namespace 摊平兼容开关', async () => {
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['oauth']
    })

    await wrapper.get('#bulk-edit-openai-flatten-namespaces-enabled').setValue(true)
    await wrapper.get('#bulk-edit-openai-flatten-namespaces-toggle').trigger('click')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledTimes(1)
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: {
        openai_responses_flatten_namespaces: true
      }
    })
  })

  it('namespace 摊平开关不对 setup-token 等非 OAuth 选择展示', async () => {
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['oauth', 'setup-token']
    })

    expect(wrapper.find('#bulk-edit-openai-flatten-namespaces-enabled').exists()).toBe(false)
  })

  it('OpenAI OAuth 批量编辑应提交 OAuth 专属 WS mode 字段（含 http_bridge）', async () => {
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['oauth']
    })

    await wrapper.get('#bulk-edit-openai-ws-mode-enabled').setValue(true)
    await wrapper.get('[data-testid="bulk-edit-openai-ws-mode-select"]').setValue('http_bridge')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledTimes(1)
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: {
        openai_oauth_responses_websockets_v2_mode: 'http_bridge',
        openai_oauth_responses_websockets_v2_enabled: true
      }
    })
  })

  it('OpenAI API Key 批量编辑不显示 WS mode 入口', () => {
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['apikey']
    })

    expect(wrapper.find('#bulk-edit-openai-ws-mode-enabled').exists()).toBe(false)
  })

  it('OpenAI OAuth 批量编辑应提交 codex_cli_only 字段', async () => {
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['oauth']
    })

    await wrapper.get('#bulk-edit-openai-codex-cli-only-enabled').setValue(true)
    await wrapper.get('#bulk-edit-openai-codex-cli-only-toggle').trigger('click')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledTimes(1)
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: {
        codex_cli_only: true
      }
    })
  })

  it('OpenAI OAuth 批量编辑应提交 codex_cli_only_allow_app_server 字段（需同时开启父开关）', async () => {
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['oauth']
    })

    // 子开关从属于 codex_cli_only：必须同时批量开启父开关才写入
    await wrapper.get('#bulk-edit-openai-codex-cli-only-enabled').setValue(true)
    await wrapper.get('#bulk-edit-openai-codex-cli-only-toggle').trigger('click')
    await wrapper.get('#bulk-edit-openai-codex-app-server-enabled').setValue(true)
    await wrapper.get('#bulk-edit-openai-codex-app-server-toggle').trigger('click')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledTimes(1)
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: {
        codex_cli_only: true,
        codex_cli_only_allow_app_server: true
      }
    })
  })

  it('未同时开启父开关时不应写入 codex_cli_only_allow_app_server', async () => {
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['oauth']
    })

    // 仅开启子开关、不批量设置父开关 codex_cli_only：不应写入孤立字段，也不应调用接口
    await wrapper.get('#bulk-edit-openai-codex-app-server-enabled').setValue(true)
    await wrapper.get('#bulk-edit-openai-codex-app-server-toggle').trigger('click')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).not.toHaveBeenCalled()
  })

  it('OpenAI API Key 批量编辑应提交 API Key 专属 WS mode 字段', async () => {
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['apikey']
    })

    await wrapper.get('#bulk-edit-openai-apikey-ws-mode-enabled').setValue(true)
    await wrapper.get('[data-testid="bulk-edit-openai-apikey-ws-mode-select"]').setValue('ctx_pool')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledTimes(1)
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: {
        openai_apikey_responses_websockets_v2_mode: 'ctx_pool',
        openai_apikey_responses_websockets_v2_enabled: true
      }
    })
  })

  it('OpenAI 支持类型展示长上下文设置，混合平台隐藏全部新增设置', () => {
    for (const selectedTypes of [['oauth'], ['setup-token'], ['apikey'], ['oauth', 'setup-token', 'apikey']]) {
      const wrapper = mountModal({
        selectedPlatforms: ['openai'],
        selectedTypes
      })
      expect(wrapper.find('#bulk-edit-openai-long-context-billing-enabled').exists()).toBe(true)
      wrapper.unmount()
    }

    const mixed = mountModal({
      selectedPlatforms: ['openai', 'anthropic'],
      selectedTypes: ['apikey']
    })
    expect(mixed.find('#bulk-edit-openai-long-context-billing-enabled').exists()).toBe(false)
    expect(mixed.find('#bulk-edit-openai-endpoint-capabilities-enabled').exists()).toBe(false)
    expect(mixed.find('#bulk-edit-openai-responses-mode-enabled').exists()).toBe(false)
  })

  it('端点能力与 Responses 路由仅对全部 OpenAI API Key 目标展示', () => {
    const apiKey = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['apikey']
    })
    expect(apiKey.find('#bulk-edit-openai-endpoint-capabilities-enabled').exists()).toBe(true)
    expect(apiKey.find('#bulk-edit-openai-responses-mode-enabled').exists()).toBe(true)
    apiKey.unmount()

    const oauth = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['oauth']
    })
    expect(oauth.find('#bulk-edit-openai-endpoint-capabilities-enabled').exists()).toBe(false)
    expect(oauth.find('#bulk-edit-openai-responses-mode-enabled').exists()).toBe(false)
  })

  it('长上下文设置独立启用并提交布尔值', async () => {
    const enabledWrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['oauth']
    })

    await enabledWrapper.get('#bulk-edit-openai-long-context-billing-enabled').setValue(true)
    await enabledWrapper.get('[data-testid="bulk-edit-openai-long-context-billing-toggle"]').trigger('click')
    await enabledWrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenLastCalledWith([1, 2], {
      extra: { openai_long_context_billing_enabled: true }
    })
    enabledWrapper.unmount()

    vi.mocked(adminAPI.accounts.bulkUpdate).mockClear()
    const disabledWrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['setup-token']
    })
    await disabledWrapper.get('#bulk-edit-openai-long-context-billing-enabled').setValue(true)
    await disabledWrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: { openai_long_context_billing_enabled: false }
    })
  })

  it('生图尺寸档位独立启用，全选时提交空列表表示不限', async () => {
    const restricted = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['oauth', 'apikey']
    })
    await restricted.get('#bulk-edit-openai-image-size-tiers-enabled').setValue(true)
    await restricted.get('[data-testid="bulk-edit-openai-image-size-tier-4K"]').setValue(false)
    await restricted.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenLastCalledWith([1, 2], {
      extra: { openai_image_size_tiers: ['1K', '2K'] }
    })
    restricted.unmount()

    vi.mocked(adminAPI.accounts.bulkUpdate).mockClear()
    const unrestricted = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['apikey']
    })
    await unrestricted.get('#bulk-edit-openai-image-size-tiers-enabled').setValue(true)
    await unrestricted.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: { openai_image_size_tiers: [] }
    })
    unrestricted.unmount()

    const mixed = mountModal({
      selectedPlatforms: ['openai', 'anthropic'],
      selectedTypes: ['apikey']
    })
    expect(mixed.find('#bulk-edit-openai-image-size-tiers-enabled').exists()).toBe(false)
  })

  it('端点能力默认值提交 null，表示恢复两个默认端点', async () => {
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['apikey']
    })

    await wrapper.get('#bulk-edit-openai-endpoint-capabilities-enabled').setValue(true)
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      credentials: { openai_capabilities: null }
    })
  })

  it('Responses 路由独立启用，auto 提交 null，强制模式提交明确值', async () => {
    const autoWrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['apikey']
    })
    await autoWrapper.get('#bulk-edit-openai-responses-mode-enabled').setValue(true)
    await autoWrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenLastCalledWith([1, 2], {
      extra: { openai_responses_mode: null }
    })
    autoWrapper.unmount()

    vi.mocked(adminAPI.accounts.bulkUpdate).mockClear()
    const forcedWrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['apikey']
    })
    await forcedWrapper.get('#bulk-edit-openai-responses-mode-enabled').setValue(true)
    await forcedWrapper.get('[data-testid="bulk-edit-openai-responses-mode-select"]').setValue('force_responses')
    await forcedWrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: { openai_responses_mode: 'force_responses' }
    })
  })

  it('仅启用 Embeddings 时恢复 Responses 自动模式并精确提交联动字段', async () => {
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['apikey']
    })

    await wrapper.get('#bulk-edit-openai-endpoint-capabilities-enabled').setValue(true)
    await wrapper.get('#bulk-edit-openai-responses-mode-enabled').setValue(true)
    await wrapper.get('[data-testid="bulk-edit-openai-responses-mode-select"]').setValue('force_chat_completions')
    await wrapper.get('[data-testid="bulk-edit-openai-endpoint-capability-chat_completions"]').setValue(false)

    expect((wrapper.get('[data-testid="bulk-edit-openai-responses-mode-select"]').element as HTMLSelectElement).value)
      .toBe('auto')
    expect(wrapper.find('[data-testid="bulk-edit-openai-responses-mode-not-applicable"]').exists()).toBe(true)

    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      credentials: { openai_capabilities: ['embeddings'] },
      extra: { openai_responses_mode: null }
    })
  })

  it('persists Seedance in a two-capability bulk update', async () => {
    const wrapper = mountModal({ selectedPlatforms: ['openai'], selectedTypes: ['apikey'] })
    await wrapper.get('#bulk-edit-openai-endpoint-capabilities-enabled').setValue(true)
    await wrapper.get('[data-testid="bulk-edit-openai-endpoint-capability-embeddings"]').setValue(false)
    await wrapper.get('[data-testid="bulk-edit-openai-endpoint-capability-seedance"]').setValue(true)
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      credentials: { openai_capabilities: ['chat_completions', 'seedance'] }
    })
  })

  it('关闭端点能力修改后 Responses 路由恢复独立可编辑', async () => {
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['apikey']
    })

    await wrapper.get('#bulk-edit-openai-endpoint-capabilities-enabled').setValue(true)
    await wrapper.get('[data-testid="bulk-edit-openai-endpoint-capability-chat_completions"]').setValue(false)
    await wrapper.get('#bulk-edit-openai-endpoint-capabilities-enabled').setValue(false)
    await wrapper.get('#bulk-edit-openai-responses-mode-enabled').setValue(true)

    const select = wrapper.get('[data-testid="bulk-edit-openai-responses-mode-select"]')
    expect(select.attributes('disabled')).toBeUndefined()
    await select.setValue('force_responses')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: { openai_responses_mode: 'force_responses' }
    })
  })

  it('目标变化后不提交已经隐藏的 OpenAI 设置', async () => {
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['apikey']
    })

    await wrapper.get('#bulk-edit-openai-long-context-billing-enabled').setValue(true)
    await wrapper.get('#bulk-edit-openai-endpoint-capabilities-enabled').setValue(true)
    await wrapper.get('#bulk-edit-openai-responses-mode-enabled').setValue(true)
    await wrapper.setProps({ selectedPlatforms: ['anthropic'], selectedTypes: ['apikey'] })
    await wrapper.get('#bulk-edit-status-enabled').setValue(true)
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      status: 'active'
    })
  })

  it('至少保留一个端点能力', async () => {
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['apikey']
    })
    await wrapper.get('#bulk-edit-openai-endpoint-capabilities-enabled').setValue(true)
    await wrapper.get('[data-testid="bulk-edit-openai-endpoint-capability-chat_completions"]').setValue(false)
    await wrapper.get('[data-testid="bulk-edit-openai-endpoint-capability-embeddings"]').setValue(false)

    expect((wrapper.get('[data-testid="bulk-edit-openai-endpoint-capability-embeddings"]').element as HTMLInputElement).checked)
      .toBe(true)
  })

  it('关闭弹窗后重置新增设置的启用状态和值', async () => {
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['apikey']
    })
    await wrapper.get('#bulk-edit-openai-long-context-billing-enabled').setValue(true)
    await wrapper.get('[data-testid="bulk-edit-openai-long-context-billing-toggle"]').trigger('click')
    await wrapper.get('#bulk-edit-openai-endpoint-capabilities-enabled').setValue(true)
    await wrapper.get('[data-testid="bulk-edit-openai-endpoint-capability-chat_completions"]').setValue(false)
    await wrapper.get('#bulk-edit-openai-responses-mode-enabled').setValue(true)

    await wrapper.setProps({ show: false })
    await nextTick()

    expect((wrapper.get('#bulk-edit-openai-long-context-billing-enabled').element as HTMLInputElement).checked).toBe(false)
    expect(wrapper.get('[data-testid="bulk-edit-openai-long-context-billing-toggle"]').attributes('aria-checked')).toBe('false')
    expect((wrapper.get('#bulk-edit-openai-endpoint-capabilities-enabled').element as HTMLInputElement).checked).toBe(false)
    expect((wrapper.get('[data-testid="bulk-edit-openai-endpoint-capability-chat_completions"]').element as HTMLInputElement).checked).toBe(true)
    expect((wrapper.get('[data-testid="bulk-edit-openai-responses-mode-select"]').element as HTMLSelectElement).value).toBe('auto')
  })

  it('筛选全量模式固定展示影子继承说明并按 filters 提交', async () => {
    const wrapper = mountModal({
      accountIds: [],
      selectedPlatforms: [],
      selectedTypes: [],
      target: {
        mode: 'filtered',
        filters: { platform: 'openai', type: 'oauth', status: 'active' },
        previewCount: 20,
        selectedPlatforms: ['openai'],
        selectedTypes: ['oauth']
      }
    })

    expect(wrapper.get('[data-testid="bulk-edit-openai-long-context-shadow-hint"]').text())
      .toContain('admin.accounts.bulkEdit.longContextShadowHint')
    await wrapper.get('#bulk-edit-openai-long-context-billing-enabled').setValue(true)
    await wrapper.get('[data-testid="bulk-edit-openai-long-context-billing-toggle"]').trigger('click')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith({
      filters: { platform: 'openai', type: 'oauth', status: 'active' },
      extra: { openai_long_context_billing_enabled: true }
    })
  })

  it('成功响应包含影子继承数量时展示专用提示', async () => {
    vi.mocked(adminAPI.accounts.bulkUpdate).mockResolvedValueOnce({
      success: 2,
      failed: 0,
      long_context_inherited_count: 1,
      results: []
    } as any)
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['oauth']
    })
    await wrapper.get('#bulk-edit-openai-long-context-billing-enabled').setValue(true)
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(showSuccess).toHaveBeenCalledWith('admin.accounts.bulkEdit.successWithInherited')
    expect(translate).toHaveBeenCalledWith('admin.accounts.bulkEdit.successWithInherited', {
      count: 2,
      inherited: 1
    })
  })

  it('部分成功且包含影子继承数量时展示组合提示', async () => {
    vi.mocked(adminAPI.accounts.bulkUpdate).mockResolvedValueOnce({
      success: 1,
      failed: 1,
      long_context_inherited_count: 1,
      results: []
    } as any)
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['oauth']
    })
    await wrapper.get('#bulk-edit-openai-long-context-billing-enabled').setValue(true)
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(showError).toHaveBeenCalledWith('admin.accounts.bulkEdit.partialSuccessWithInherited')
    expect(translate).toHaveBeenCalledWith('admin.accounts.bulkEdit.partialSuccessWithInherited', {
      success: 1,
      failed: 1,
      inherited: 1
    })
  })

  it('全影子长上下文错误使用专用提示并保持弹窗打开', async () => {
    vi.mocked(adminAPI.accounts.bulkUpdate).mockRejectedValueOnce({
      status: 400,
      reason: 'OPENAI_LONG_CONTEXT_PARENT_REQUIRED',
      message: 'select parent'
    })
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['oauth']
    })
    await wrapper.get('#bulk-edit-openai-long-context-billing-enabled').setValue(true)
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(showError).toHaveBeenCalledWith('admin.accounts.bulkEdit.longContextParentRequired')
    expect(wrapper.emitted('close')).toBeUndefined()
  })

  it('only writes an explicitly selected alert and keeps automatic probing independent', async () => {
    const wrapper = mountModal({ selectedPlatforms: ['openai'], selectedTypes: ['apikey'] })
    await wrapper.get('#bulk-balance-alert').setValue(true)
    await wrapper.get('#bulk-balance-alert').element.closest('[data-account-extension]')?.querySelector('button')?.click()
    await nextTick()
    await wrapper.get('[data-testid="balance-threshold"]').setValue('8.25')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: { upstream_balance_alert: { enabled: true, threshold: 8.25, cooldown_minutes: 60,
        scope: 'auto', custom_emails: [], notify_recovery: true } }
    })
    await wrapper.get('#bulk-balance-alert').setValue(false)
    await wrapper.get('#bulk-edit-concurrency-enabled').setValue(true)
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenLastCalledWith([1, 2], { concurrency: 1 })
  })

  it('OpenAI API Key 批量编辑可统一开启上游倍率自动探测', async () => {
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['apikey']
    })

    await wrapper.get('#bulk-edit-upstream-billing-auto-probe-enabled').setValue(true)
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledTimes(1)
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      upstream_billing_probe_enabled: true
    })
  })

  it('非 OpenAI 平台的 API Key 批量编辑同样可开启上游倍率自动探测', async () => {
    // 探测已放宽到全部 API-key 平台，混合平台选择只要求类型全为 apikey。
    const wrapper = mountModal({
      selectedPlatforms: ['grok', 'anthropic'],
      selectedTypes: ['apikey']
    })

    await wrapper.get('#bulk-edit-upstream-billing-auto-probe-enabled').setValue(true)
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledTimes(1)
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      upstream_billing_probe_enabled: true
    })
  })

  it('OpenAI API Key 批量编辑可统一关闭上游倍率自动探测', async () => {
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['apikey']
    })

    await wrapper.get('#bulk-edit-upstream-billing-auto-probe-enabled').setValue(true)
    await wrapper.get('[data-testid="bulk-edit-upstream-billing-auto-probe-select"]').setValue('disabled')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledTimes(1)
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      upstream_billing_probe_enabled: false
    })
  })

  it('非 OpenAI API Key 目标不显示上游倍率自动探测批量开关', () => {
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['oauth']
    })

    expect(wrapper.find('#bulk-edit-upstream-billing-auto-probe-enabled').exists()).toBe(false)
  })

  it('筛选结果批量编辑可统一开启上游倍率自动探测', async () => {
    const wrapper = mountModal({
      accountIds: [],
      selectedPlatforms: [],
      selectedTypes: [],
      target: {
        mode: 'filtered',
        filters: { platform: 'openai', type: 'apikey', status: 'active' },
        previewCount: 20,
        selectedPlatforms: ['openai'],
        selectedTypes: ['apikey']
      }
    })

    await wrapper.get('#bulk-edit-upstream-billing-auto-probe-enabled').setValue(true)
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledTimes(1)
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith({
      filters: { platform: 'openai', type: 'apikey', status: 'active' },
      upstream_billing_probe_enabled: true
    })
  })

  it('筛选 OpenAI 账号批量编辑应提交 Compact 模式和专属模型映射', async () => {
    const wrapper = mountModal({
      accountIds: [],
      selectedPlatforms: [],
      selectedTypes: [],
      target: {
        mode: 'filtered',
        filters: { platform: 'openai' },
        previewCount: 12,
        selectedPlatforms: ['openai'],
        selectedTypes: ['oauth', 'apikey']
      }
    })

    await wrapper.get('#bulk-edit-openai-compact-mode-enabled').setValue(true)
    await wrapper.get('[data-testid="bulk-edit-openai-compact-mode-select"]').setValue('force_on')
    await wrapper.get('#bulk-edit-openai-compact-model-mapping-enabled').setValue(true)
    await wrapper.get('[data-testid="bulk-edit-openai-compact-model-mapping-add"]').trigger('click')
    const inputs = wrapper.findAll('[data-testid="bulk-edit-openai-compact-model-mapping-input"]')
    await inputs[0].setValue('gpt-5.4')
    await inputs[1].setValue('gpt-5.4-openai-compact')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledTimes(1)
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith({
      filters: { platform: 'openai' },
      extra: {
        openai_compact_mode: 'force_on'
      },
      credentials: {
        compact_model_mapping: {
          'gpt-5.4': 'gpt-5.4-openai-compact'
        }
      }
    })
  })

  it.each(['oauth', 'apikey'])('OpenAI %s 仅关闭自动透传时保留原有模型筛选设置', async (type) => {
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: [type]
    })

    await wrapper.get('#bulk-edit-openai-passthrough-enabled').setValue(true)
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledTimes(1)
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: {
        openai_passthrough: false,
        openai_oauth_passthrough: false
      }
    })
  })

  it('明确关闭模型筛选并开启 OpenAI 自动透传时不再同时提交模型限制', async () => {
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['oauth']
    })

    await wrapper.get('#bulk-edit-openai-passthrough-enabled').setValue(true)
    await wrapper.get('#bulk-edit-openai-passthrough-toggle').trigger('click')
    await wrapper.get('#bulk-edit-openai-passthrough-model-filter-enabled').setValue(true)
    await wrapper.get('#bulk-edit-model-restriction-enabled').setValue(true)
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledTimes(1)
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: {
        openai_passthrough: true,
        openai_passthrough_model_filter: false
      }
    })
    expect(wrapper.text()).toContain('admin.accounts.openai.modelRestrictionDisabledByPassthrough')
  })

  it('can bulk-enable passthrough model filtering and submit an explicit whitelist', async () => {
    const wrapper = mountModal({ selectedPlatforms: ['openai'], selectedTypes: ['apikey'] })
    await wrapper.get('#bulk-edit-openai-passthrough-enabled').setValue(true)
    await wrapper.get('#bulk-edit-openai-passthrough-toggle').trigger('click')
    await wrapper.get('#bulk-edit-openai-passthrough-model-filter-enabled').setValue(true)
    await wrapper.get('[data-testid="bulk-openai-passthrough-model-filter"]').setValue(true)
    await wrapper.get('#bulk-edit-model-restriction-enabled').setValue(true)
    wrapper.findComponent({ name: 'ModelWhitelistSelector' }).vm.$emit('update:modelValue', ['qwen3.8-max'])
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: { openai_passthrough: true, openai_passthrough_model_filter: true },
      credentials: { model_mapping: { 'qwen3.8-max': 'qwen3.8-max' } }
    })
  })

  it.each([
    ['oauth', true],
    ['oauth', false],
    ['apikey', true],
    ['apikey', false]
  ])('can set model filtering to %s/%s without changing passthrough', async (type, enabled) => {
    const wrapper = mountModal({ selectedPlatforms: ['openai'], selectedTypes: [type] })
    const filter = wrapper.get('[data-testid="bulk-openai-passthrough-model-filter"]')
    expect(filter.attributes('disabled')).toBeDefined()
    await wrapper.get('#bulk-edit-openai-passthrough-model-filter-enabled').setValue(true)
    await filter.setValue(enabled)
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledTimes(1)
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: { openai_passthrough_model_filter: enabled }
    })
  })

  it('can update a whitelist while preserving existing passthrough model filtering', async () => {
    const wrapper = mountModal({ selectedPlatforms: ['openai'], selectedTypes: ['oauth'] })
    await wrapper.get('#bulk-edit-openai-passthrough-enabled').setValue(true)
    await wrapper.get('#bulk-edit-openai-passthrough-toggle').trigger('click')
    await wrapper.get('#bulk-edit-model-restriction-enabled').setValue(true)
    wrapper.findComponent(ModelWhitelistSelector).vm.$emit('update:modelValue', ['qwen3.8-max'])
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: { openai_passthrough: true },
      credentials: { model_mapping: { 'qwen3.8-max': 'qwen3.8-max' } }
    })
    expect(wrapper.text()).not.toContain('admin.accounts.openai.modelRestrictionDisabledByPassthrough')
  })

  it('can independently disable model filtering for filtered results', async () => {
    const wrapper = mountModal({
      accountIds: [],
      target: {
        mode: 'filtered',
        filters: { platform: 'openai', status: 'active' },
        previewCount: 12,
        selectedPlatforms: ['openai'],
        selectedTypes: ['oauth', 'apikey']
      }
    })
    await wrapper.get('#bulk-edit-openai-passthrough-model-filter-enabled').setValue(true)
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith({
      filters: { platform: 'openai', status: 'active' },
      extra: { openai_passthrough_model_filter: false }
    })
  })

  it('omits model filtering after its modification checkbox is cleared', async () => {
    const wrapper = mountModal({ selectedPlatforms: ['openai'], selectedTypes: ['apikey'] })
    await wrapper.get('#bulk-edit-openai-passthrough-model-filter-enabled').setValue(true)
    await wrapper.get('[data-testid="bulk-openai-passthrough-model-filter"]').setValue(true)
    await wrapper.get('#bulk-edit-openai-passthrough-model-filter-enabled').setValue(false)
    await wrapper.get('#bulk-edit-status-enabled').setValue(true)
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], { status: 'active' })
  })

  it('resets model filtering and its modification checkbox when reopened', async () => {
    const wrapper = mountModal({ selectedPlatforms: ['openai'], selectedTypes: ['apikey'] })
    await wrapper.get('#bulk-edit-openai-passthrough-model-filter-enabled').setValue(true)
    await wrapper.get('[data-testid="bulk-openai-passthrough-model-filter"]').setValue(true)
    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true })
    expect((wrapper.get('#bulk-edit-openai-passthrough-model-filter-enabled').element as HTMLInputElement).checked).toBe(false)
    expect((wrapper.get('[data-testid="bulk-openai-passthrough-model-filter"]').element as HTMLInputElement).checked).toBe(false)
    await wrapper.get('#bulk-edit-status-enabled').setValue(true)
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], { status: 'active' })
  })

  it('omits model filtering when the target changes to mixed platforms', async () => {
    const wrapper = mountModal({
      accountIds: [],
      target: {
        mode: 'filtered',
        filters: { platform: 'openai' },
        previewCount: 12,
        selectedPlatforms: ['openai'],
        selectedTypes: ['apikey']
      }
    })
    await wrapper.get('#bulk-edit-openai-passthrough-model-filter-enabled').setValue(true)
    await wrapper.get('[data-testid="bulk-openai-passthrough-model-filter"]').setValue(true)
    await wrapper.setProps({
      target: {
        mode: 'filtered',
        filters: { status: 'active' },
        previewCount: 20,
        selectedPlatforms: ['openai', 'anthropic'],
        selectedTypes: ['apikey']
      }
    })
    expect(wrapper.find('#bulk-edit-openai-passthrough-model-filter-enabled').exists()).toBe(false)
    await wrapper.get('#bulk-edit-status-enabled').setValue(true)
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith({
      filters: { status: 'active' },
      status: 'active'
    })
  })

  it('filtered-results 模式下应提交 filters 而不是 account_ids', async () => {
    const wrapper = mountModal({
      accountIds: [],
      target: {
        mode: 'filtered',
        filters: {
          platform: 'openai',
          type: 'oauth',
          status: 'active',
          group: '12',
          search: 'bulk-target',
          privacy_mode: 'training_set_cf_blocked'
        },
        previewCount: 5,
        selectedPlatforms: ['openai'],
        selectedTypes: ['oauth']
      }
    })

    await wrapper.get('#bulk-edit-status-enabled').setValue(true)
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledTimes(1)
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith({
      filters: {
        platform: 'openai',
        type: 'oauth',
        status: 'active',
        group: '12',
        search: 'bulk-target',
        privacy_mode: 'training_set_cf_blocked'
      },
      status: 'active'
    })
  })
  // issue #6327：批量编辑无法把 Codex 指纹收敛关掉。
  //
  // 批量更新走 JSONB 顶层合并（extra = COALESCE(extra,'{}') || payload），删掉 payload
  // 里的键只表示「本次不更新该键」，清不掉账号已有的 device/session/full；而且只删不写会让
  // payload 退化成 {extra:{}}，被后端 len(req.Extra) > 0 判为空更新直接 400
  // "No updates provided"。Create/Edit 那两个表单能删键，是因为它们提交完整 extra 对象、
  // 后端整体 SetExtra 覆盖——两种持久化语义不能共用同一套写法。
  it('only offers the existing bulk strategy for an all-OpenAI OAuth selection', async () => {
    const wrapper = mountModal({ selectedPlatforms: ['openai'], selectedTypes: ['oauth', 'setup-token'] })
    const section = '[data-account-section="environment"] #bulk-edit-openai-codex-fingerprint-mode-enabled'
    expect(wrapper.find(section).exists()).toBe(true)
    await wrapper.get('#bulk-edit-openai-codex-fingerprint-mode-enabled').setValue(true)
    await wrapper.setProps({ target: { mode: 'selected', codexStrategyEligible: false } })
    expect(wrapper.find(section).exists()).toBe(false)
    await wrapper.setProps({ target: undefined })
    await wrapper.setProps({ selectedTypes: ['apikey', 'oauth'] })
    expect(wrapper.find(section).exists()).toBe(false)
    await wrapper.setProps({ selectedTypes: ['apikey'] })
    expect(wrapper.find(section).exists()).toBe(false)
    await wrapper.setProps({ selectedPlatforms: ['gemini'], selectedTypes: ['oauth'] })
    expect(wrapper.find(section).exists()).toBe(false)
    await wrapper.get('#bulk-edit-priority-enabled').setValue(true)
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(vi.mocked(adminAPI.accounts.bulkUpdate).mock.calls[0][1]).not.toHaveProperty('extra')
  })

  it('applies sparse environment changes across providers without submitting a Codex strategy', async () => {
    const wrapper = mountModal({ selectedPlatforms: ['gemini', 'anthropic', 'grok'], selectedTypes: ['oauth', 'setup-token', 'apikey'] })
    await wrapper.get('[data-testid="bulk-environment-browser"]').setValue('true')
    await wrapper.get('[data-testid="bulk-environment-tls"]').setValue('false')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], { environment: { browser: true, tls: false } })
    await wrapper.setProps({ target: { mode: 'selected', environmentEligible: false } })
    expect(wrapper.find('[data-account-section="environment"]').exists()).toBe(false)
    await wrapper.setProps({ target: undefined, selectedTypes: ['apikey'] })
    expect(wrapper.find('[data-testid="bulk-environment-tls"]').exists()).toBe(false)
  })

  it('applies an explicit browser opt-out across a filter without resetting TLS', async () => {
    const wrapper = mountModal({ target: { mode: 'filtered', filters: { group: '2' }, environmentEligible: true, previewCount: 200 } })
    await wrapper.get('[data-testid="bulk-environment-browser"]').setValue('false')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith({ filters: { group: '2' }, environment: { browser: false } })
  })

  it('OpenAI OAuth 批量编辑选择「关闭」时应显式提交 codex_fingerprint_mode=off（issue #6327）', async () => {
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['oauth']
    })

    // 下拉框默认就是 off，用户只勾选「编辑该项」即提交——正是 issue 描述的操作路径。
    await wrapper.get('#bulk-edit-openai-codex-fingerprint-mode-enabled').setValue(true)
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledTimes(1)
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: {
        codex_fingerprint_mode: 'off'
      }
    })

    // 缺陷时期的形状：extra 为空对象，后端必然回 400。显式钉死不得回退。
    const payload = vi.mocked(adminAPI.accounts.bulkUpdate).mock.calls[0][1] as {
      extra: Record<string, unknown>
    }
    expect(Object.keys(payload.extra).length).toBeGreaterThan(0)
  })

  it('submits only the selected Claude gzip override for a compatible batch', async () => {
    const wrapper = mountModal({ selectedPlatforms: ['anthropic'], selectedTypes: ['oauth', 'apikey'] })
    await wrapper.get('[data-testid="bulk-compression"]').setValue('false')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], { extra: { claude_request_gzip_enabled: false } })
    await wrapper.setProps({ selectedPlatforms: ['anthropic', 'openai'] })
    expect(wrapper.find('[data-testid="bulk-compression"]').exists()).toBe(false)
  })

  it('keeps zstd independent from both selected Codex options', async () => {
    const wrapper = mountModal({ selectedPlatforms: ['openai'], selectedTypes: ['oauth', 'setup-token'] })
    await wrapper.get('[data-testid="bulk-compression"]').setValue('false')
    await wrapper.get('#bulk-edit-openai-codex-fingerprint-mode-enabled').setValue(true)
    await wrapper.get('[data-testid="bulk-strategy-all"]').trigger('click')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: { codex_fingerprint_mode: 'full', codex_experimental_fingerprint_convergence: true, codex_request_compression: false }
    })
  })

  // 与兄弟字段 codex_cli_only 的写法对齐：关闭态同样落显式值，不靠省略表达。
  it('OpenAI OAuth 批量编辑显式 opt-in 模式仍原样提交', async () => {
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['oauth']
    })

    await wrapper.get('#bulk-edit-openai-codex-fingerprint-mode-enabled').setValue(true)
    await wrapper
      .get('[data-testid="bulk-codex-fingerprint-mode-select"]')
      .setValue('session')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: {
        codex_fingerprint_mode: 'session'
      }
    })
  })

  // 未勾选「编辑该项」时不得写入该键，否则批量编辑别的字段会顺手清掉账号的收敛设置。
  it('未勾选编辑该项时不写入 codex_fingerprint_mode', async () => {
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['oauth']
    })

    await wrapper.get('#bulk-edit-openai-codex-cli-only-enabled').setValue(true)
    await wrapper.get('#bulk-edit-openai-codex-cli-only-toggle').trigger('click')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: {
        codex_cli_only: true
      }
    })
  })

  it('仅对全 OpenAI API Key 账号显示忽略上游 default 档位降级开关并独立提交布尔值', async () => {
    const nonApiKey = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['oauth']
    })
    expect(
      nonApiKey.find('#bulk-edit-openai-ignore-default-service-tier-downgrade-enabled').exists()
    ).toBe(false)
    nonApiKey.unmount()

    const mixedTypes = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['oauth', 'apikey']
    })
    expect(
      mixedTypes.find('#bulk-edit-openai-ignore-default-service-tier-downgrade-enabled').exists()
    ).toBe(false)
    mixedTypes.unmount()

    const enabledWrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['apikey']
    })
    await enabledWrapper
      .get('#bulk-edit-openai-ignore-default-service-tier-downgrade-enabled')
      .setValue(true)
    await enabledWrapper
      .get('[data-testid="bulk-edit-openai-ignore-default-service-tier-downgrade-toggle"]')
      .trigger('click')
    await enabledWrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenLastCalledWith([1, 2], {
      extra: {
        openai_ignore_default_service_tier_downgrade: true
      }
    })
    enabledWrapper.unmount()

    vi.mocked(adminAPI.accounts.bulkUpdate).mockClear()
    const disabledWrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['apikey']
    })
    await disabledWrapper
      .get('#bulk-edit-openai-ignore-default-service-tier-downgrade-enabled')
      .setValue(true)
    await disabledWrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: {
        openai_ignore_default_service_tier_downgrade: false
      }
    })
    disabledWrapper.unmount()
  })

  it('支持筛选结果批量编辑并能通过取消勾选或重新打开弹窗重置忽略上游 default 档位降级开关', async () => {
    vi.mocked(adminAPI.accounts.bulkUpdate).mockClear()
    const filteredWrapper = mountModal({
      accountIds: [],
      selectedPlatforms: [],
      selectedTypes: [],
      target: {
        mode: 'filtered',
        previewCount: 5,
        filters: { platform: 'openai', type: 'apikey' },
        selectedPlatforms: ['openai'],
        selectedTypes: ['apikey']
      }
    })

    await filteredWrapper
      .get('#bulk-edit-openai-ignore-default-service-tier-downgrade-enabled')
      .setValue(true)
    await filteredWrapper
      .get('[data-testid="bulk-edit-openai-ignore-default-service-tier-downgrade-toggle"]')
      .trigger('click')
    await filteredWrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith({
      filters: {
        platform: 'openai',
        type: 'apikey'
      },
      extra: { openai_ignore_default_service_tier_downgrade: true }
    })

    // 关闭再重新打开后复选框与开关均应复位
    await filteredWrapper.setProps({ show: false })
    await filteredWrapper.setProps({ show: true })
    expect(
      (
        filteredWrapper.get('#bulk-edit-openai-ignore-default-service-tier-downgrade-enabled')
          .element as HTMLInputElement
      ).checked
    ).toBe(false)
    expect(
      filteredWrapper
        .get('[data-testid="bulk-edit-openai-ignore-default-service-tier-downgrade-toggle"]')
        .attributes('aria-checked')
    ).toBe('false')

    // 勾选后再取消勾选并仅修改状态时，不应提交该 extra 键
    vi.mocked(adminAPI.accounts.bulkUpdate).mockClear()
    await filteredWrapper
      .get('#bulk-edit-openai-ignore-default-service-tier-downgrade-enabled')
      .setValue(true)
    await filteredWrapper
      .get('[data-testid="bulk-edit-openai-ignore-default-service-tier-downgrade-toggle"]')
      .trigger('click')
    await filteredWrapper
      .get('#bulk-edit-openai-ignore-default-service-tier-downgrade-enabled')
      .setValue(false)
    await filteredWrapper.get('#bulk-edit-status-enabled').setValue(true)
    await filteredWrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledTimes(1)
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith({
      filters: {
        platform: 'openai',
        type: 'apikey'
      },
      status: 'active'
    })
    filteredWrapper.unmount()
  })

  it('批量视频桥接支持 OpenAI OAuth 三态和 API Key 显式开关，排除 setup-token', async () => {
    const setupTokenWrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['setup-token']
    })
    expect(setupTokenWrapper.find('#bulk-edit-codex-video-read-bridge-enabled').exists()).toBe(false)
    setupTokenWrapper.unmount()

    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['oauth']
    })
    expect(wrapper.find('#bulk-edit-codex-video-read-bridge-enabled').exists()).toBe(true)

    vi.mocked(adminAPI.accounts.bulkUpdate).mockClear()
    await wrapper.get('#bulk-edit-codex-video-read-bridge-enabled').setValue(true)
    await wrapper.get('[data-testid="bulk-codex-video-read-bridge-select"]').setValue('enabled')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: {
        codex_video_read_bridge: true,
        codex_video_read_bridge_enabled: null
      }
    })

    vi.mocked(adminAPI.accounts.bulkUpdate).mockClear()
    await wrapper.get('[data-testid="bulk-codex-video-read-bridge-select"]').setValue('disabled')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: {
        codex_video_read_bridge: false,
        codex_video_read_bridge_enabled: null
      }
    })

    vi.mocked(adminAPI.accounts.bulkUpdate).mockClear()
    await wrapper.get('[data-testid="bulk-codex-video-read-bridge-select"]').setValue('inherit')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: {
        codex_video_read_bridge: null,
        codex_video_read_bridge_enabled: null
      }
    })
    wrapper.unmount()

    // OpenAI API Key 批量编辑仅展示启用/禁用两态：启用写 true，禁用清为 null
    const apiKeyWrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['apikey']
    })
    expect(apiKeyWrapper.find('#bulk-edit-codex-video-read-bridge-enabled').exists()).toBe(true)
    const apiKeySelect = apiKeyWrapper.get('[data-testid="bulk-codex-video-read-bridge-select"]')
    expect(apiKeySelect.attributes('disabled')).toBeDefined()
    expect((apiKeySelect.element as HTMLSelectElement).value).toBe('disabled')
    expect(apiKeySelect.findAll('option').map(o => o.attributes('value'))).toEqual(['disabled', 'enabled'])

    vi.mocked(adminAPI.accounts.bulkUpdate).mockClear()
    await apiKeyWrapper.get('#bulk-edit-codex-video-read-bridge-enabled').setValue(true)
    expect(apiKeySelect.attributes('disabled')).toBeUndefined()
    await apiKeySelect.setValue('enabled')
    await apiKeyWrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: {
        codex_video_read_bridge: true,
        codex_video_read_bridge_enabled: null
      }
    })

    vi.mocked(adminAPI.accounts.bulkUpdate).mockClear()
    await apiKeySelect.setValue('disabled')
    await apiKeyWrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: {
        codex_video_read_bridge: null,
        codex_video_read_bridge_enabled: null
      }
    })
    apiKeyWrapper.unmount()
  })

  it('allows clearing concurrency, priority, and rate multiplier with placeholder 1 and resolves defaults on submit', async () => {
    const wrapper = mountModal()

    await wrapper.get('#bulk-edit-concurrency-enabled').setValue(true)
    await wrapper.get('#bulk-edit-priority-enabled').setValue(true)
    await wrapper.get('#bulk-edit-rate-multiplier-enabled').setValue(true)

    const concurrencyInput = wrapper.get<HTMLInputElement>('#bulk-edit-concurrency')
    const priorityInput = wrapper.get<HTMLInputElement>('#bulk-edit-priority')
    const rateInput = wrapper.get<HTMLInputElement>('#bulk-edit-rate-multiplier')

    expect(concurrencyInput.attributes('placeholder')).toBe('1')
    expect(priorityInput.attributes('placeholder')).toBe('1')
    expect(rateInput.attributes('placeholder')).toBe('1')

    // Typing a value then clearing it must stay empty (not snap back to 1)
    await concurrencyInput.setValue('5')
    await concurrencyInput.setValue('')
    await concurrencyInput.trigger('blur')
    expect(concurrencyInput.element.value).toBe('')

    await priorityInput.setValue('3')
    await priorityInput.setValue('')
    await priorityInput.trigger('blur')
    expect(priorityInput.element.value).toBe('')

    await rateInput.setValue('0.5')
    await rateInput.setValue('')
    await rateInput.trigger('blur')
    expect(rateInput.element.value).toBe('')

    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      concurrency: 1,
      priority: 1,
      rate_multiplier: 1
    })

    // Explicit 0 for rate multiplier must be preserved rather than treated as blank
    vi.mocked(adminAPI.accounts.bulkUpdate).mockClear()
    await concurrencyInput.setValue('4')
    await priorityInput.setValue('2')
    await rateInput.setValue('0')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      concurrency: 4,
      priority: 2,
      rate_multiplier: 0
    })

    wrapper.unmount()
  })
})
