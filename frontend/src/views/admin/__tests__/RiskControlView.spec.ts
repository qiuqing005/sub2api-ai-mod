import { beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent, h } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import type { DOMWrapper, VueWrapper } from '@vue/test-utils'

import RiskControlView from '../RiskControlView.vue'
import type {
  ContentModerationAPIKeyStatus,
  ContentModerationConfig,
  ContentModerationLog,
  ContentModerationLogInput,
  UpdateContentModerationConfig,
} from '@/api/admin/riskControl'

const {
  getConfig,
  updateConfig,
  searchAccounts,
  getStatus,
  listLogs,
  getLogInput,
  testAPIKeys,
  getGroups,
  getProxies,
  showError,
  showSuccess,
} = vi.hoisted(() => ({
  getConfig: vi.fn(),
  updateConfig: vi.fn(),
  searchAccounts: vi.fn(),
  getStatus: vi.fn(),
  listLogs: vi.fn(),
  getLogInput: vi.fn(),
  testAPIKeys: vi.fn(),
  getGroups: vi.fn(),
  getProxies: vi.fn(),
  showError: vi.fn(),
  showSuccess: vi.fn(),
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    riskControl: {
      getConfig,
      updateConfig,
      searchAccounts,
      getStatus,
      listLogs,
      getLogInput,
      testAPIKeys,
      deleteFlaggedHash: vi.fn(),
      clearFlaggedHashes: vi.fn(),
      unbanUser: vi.fn(),
    },
    groups: {
      getAll: getGroups,
    },
    proxies: {
      getAll: getProxies,
    },
  },
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError,
    showSuccess,
  }),
}))

vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ user: { id: 7 } }) }))

vi.mock('@/utils/apiError', () => ({
  extractApiErrorMessage: (_err: unknown, fallback: string) => fallback,
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: Record<string, string | number>) => {
        if (key === 'admin.riskControl.preBlockAPIKeyLoadSummary') {
          return `同步并发 ${params?.active} / 可用 Key ${params?.available}，累计 ${params?.total} 次，worker：${params?.workerActive} / ${params?.workerTotal}`
        }
        if (key === 'admin.riskControl.inputDetailTruncatedHint') {
          return `truncated original length ${params?.count}`
        }
        return key.replace(/\{(\w+)\}/g, (_, token) => String(params?.[token] ?? `{${token}}`))
      },
    }),
  }
})

const baseConfig = (): ContentModerationConfig => ({
  enabled: true,
  mode: 'pre_block',
  base_url: 'https://api.openai.com',
  model: 'omni-moderation-latest',
  proxy_id: null,
  api_key_configured: false,
  api_key_masked: '',
  api_key_count: 0,
  api_key_masks: [],
  api_key_statuses: [],
  timeout_ms: 3000,
  sample_rate: 100,
  excluded_account_ids: [],
  excluded_accounts: [],
  all_groups: true,
  group_ids: [],
  record_non_hits: false,
  worker_count: 4,
  queue_size: 32768,
  block_status: 403,
  block_message: '内容审计命中风险规则，请调整输入后重试',
  email_on_hit: true,
  auto_ban_enabled: true,
  cyber_policy_exclude_from_ban_count: false,
  ban_threshold: 10,
  violation_window_hours: 720,
  retry_count: 2,
  hit_retention_days: 180,
  non_hit_retention_days: 3,
  pre_hash_check_enabled: false,
  blocked_keywords: [],
  keyword_blocking_mode: 'keyword_and_api',
  thresholds: {
    harassment: 0.98,
    sexual: 0.65,
  },
  model_filter: {
    type: 'all',
    models: [],
  },
})

const runtimeStatus = () => ({
  enabled: true,
  risk_control_enabled: true,
  mode: 'pre_block',
  worker_count: 4,
  max_workers: 32,
  active_workers: 0,
  idle_workers: 4,
  queue_size: 32768,
  queue_length: 0,
  queue_usage_percent: 0,
  enqueued: 0,
  dropped: 0,
  processed: 0,
  errors: 0,
  pre_block_active: 0,
  pre_block_checked: 0,
  pre_block_allowed: 0,
  pre_block_blocked: 0,
  pre_block_errors: 0,
  pre_block_avg_latency_ms: 0,
  pre_block_api_key_active: 0,
  pre_block_api_key_available_count: 0,
  pre_block_api_key_total_calls: 0,
  pre_block_api_key_loads: [],
  api_key_statuses: [],
  flagged_hash_count: 0,
  last_cleanup_deleted_hit: 0,
  last_cleanup_deleted_non_hit: 0,
})

const moderationLog = (overrides: Partial<ContentModerationLog> = {}): ContentModerationLog => ({
  id: 41,
  request_id: 'req-41',
  user_id: 7,
  user_email: 'admin@example.com',
  api_key_id: 9,
  api_key_name: 'test-key',
  group_id: 3,
  group_name: 'default',
  endpoint: '/v1/chat/completions',
  provider: 'openai',
  model: 'gpt-5.6-sol',
  mode: 'pre_block',
  action: 'keyword_block',
  flagged: true,
  highest_category: 'keyword',
  highest_score: 1,
  matched_keyword: 'blocked phrase',
  category_scores: { keyword: 1 },
  threshold_snapshot: {},
  input_excerpt: 'saved [已脱敏] preview',
  upstream_latency_ms: null,
  error: '',
  violation_count: 1,
  auto_banned: false,
  email_sent: false,
  user_status: 'active',
  queue_delay_ms: null,
  created_at: '2026-08-28T00:00:00Z',
  ...overrides,
})

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((resolvePromise, rejectPromise) => {
    resolve = resolvePromise
    reject = rejectPromise
  })
  return { promise, resolve, reject }
}

const AppLayoutStub = { template: '<div><slot /></div>' }
const BaseDialogStub = defineComponent({
  props: {
    show: {
      type: Boolean,
      default: false,
    },
  },
  template: '<div v-if="show"><slot /><slot name="footer" /></div>',
})
const ModelWhitelistSelectorStub = defineComponent({
  props: {
    modelValue: {
      type: Array,
      default: () => [],
    },
  },
  emits: ['update:modelValue'],
  setup(props, { emit }) {
    const onInput = (event: Event) => {
      const value = (event.target as HTMLInputElement).value
      emit(
        'update:modelValue',
        value
          .split(/[,\n]/)
          .map((item) => item.trim())
          .filter(Boolean)
      )
    }
    return () =>
      h('input', {
        'data-test': 'model-filter-input',
        value: (props.modelValue as string[]).join('\n'),
        onInput,
      })
  },
})

function findButtonByText(wrapper: VueWrapper, text: string): DOMWrapper<HTMLButtonElement> {
  const button = wrapper.findAll<HTMLButtonElement>('button').find((item) => item.text().includes(text))
  if (!button) {
    throw new Error(`button not found: ${text}`)
  }
  return button
}

async function showRawInput(wrapper: VueWrapper) {
  await wrapper.get('[data-test="risk-control-show-raw-input"]').trigger('click')
  await flushPromises()
}

describe('admin RiskControlView', () => {
  beforeEach(() => {
    getConfig.mockReset()
    updateConfig.mockReset()
    searchAccounts.mockReset()
    getStatus.mockReset()
    listLogs.mockReset()
    getLogInput.mockReset()
    testAPIKeys.mockReset()
    getGroups.mockReset()
    showError.mockReset()
    showSuccess.mockReset()

    getConfig.mockResolvedValue(baseConfig())
    getStatus.mockResolvedValue(runtimeStatus())
    listLogs.mockResolvedValue({ items: [], total: 0, page: 1, page_size: 20, pages: 1 })
    getLogInput.mockResolvedValue({ id: 1, content: '', is_raw: false, truncated: false, original_length: 0 })
    getGroups.mockResolvedValue([])
    getProxies.mockResolvedValue([])
    updateConfig.mockImplementation(async (payload: UpdateContentModerationConfig) => ({
      ...baseConfig(),
      ...payload,
      model_filter: payload.model_filter ?? baseConfig().model_filter,
      api_key_configured: false,
      api_key_masked: '',
      api_key_count: 0,
      api_key_masks: [],
      api_key_statuses: [],
    }))
  })

  it.each(['openai', 'typesafe'] as const)('shows the selected draft engine keys while %s remains active', async (activeEngine) => {
    const openaiKey: ContentModerationAPIKeyStatus = {
      index: 1, key_hash: 'openai-hash', masked: '********oa01', status: 'frozen',
      failure_count: 1, success_count: 0, last_error: '', last_latency_ms: 100,
      last_http_status: 429, last_tested: false, configured: true,
    }
    const typesafeKey: ContentModerationAPIKeyStatus = { ...openaiKey, key_hash: 'typesafe-hash', masked: '********ts02', status: 'ok', failure_count: 0, success_count: 1, last_http_status: 200 }
    const profiles = {
      openai: { ...baseConfig(), engine: 'openai' as const, api_key_configured: true, api_key_count: 1, api_key_statuses: [openaiKey] },
      typesafe: { ...baseConfig(), engine: 'typesafe' as const, api_key_configured: true, api_key_count: 1, api_key_statuses: [typesafeKey] },
    }
    const otherEngine = activeEngine === 'openai' ? 'typesafe' : 'openai'
    getConfig.mockResolvedValue({ ...profiles[activeEngine], engine_configs: profiles })
    getStatus.mockResolvedValue({ ...runtimeStatus(), engine: activeEngine, api_key_statuses: profiles[activeEngine].api_key_statuses })
    const wrapper = mount(RiskControlView, { global: { stubs: { AppLayout: AppLayoutStub, BaseDialog: BaseDialogStub, Icon: true, Select: true, Toggle: true, Pagination: true, ModelWhitelistSelector: ModelWhitelistSelectorStub, ProxySelector: true } } })
    await flushPromises()
    await findButtonByText(wrapper, 'admin.riskControl.openSettings').trigger('click')
    const engine = () => wrapper.findComponent('[data-test="audit-engine-select"]')
    const keyPanel = () => wrapper.get('[data-test="audit-key-statuses"]')
    expect(keyPanel().text()).toContain(profiles[activeEngine].api_key_statuses[0].masked)
    engine().vm.$emit('update:modelValue', otherEngine)
    await flushPromises()
    expect(keyPanel().text()).toContain(profiles[otherEngine].api_key_statuses[0].masked)
    expect(keyPanel().text()).not.toContain(profiles[activeEngine].api_key_statuses[0].masked)
    expect(keyPanel().text()).toContain(otherEngine === 'openai' ? 'admin.riskControl.apiKeyStatusFrozen' : 'admin.riskControl.apiKeyStatusOk')
    await findButtonByText(wrapper, 'admin.riskControl.refreshStatus').trigger('click')
    await flushPromises()
    expect(keyPanel().text()).toContain(profiles[otherEngine].api_key_statuses[0].masked)
    expect(keyPanel().text()).not.toContain(profiles[activeEngine].api_key_statuses[0].masked)
    engine().vm.$emit('update:modelValue', activeEngine)
    await flushPromises()
    expect(keyPanel().text()).toContain(profiles[activeEngine].api_key_statuses[0].masked)
    expect(keyPanel().text()).not.toContain(profiles[otherEngine].api_key_statuses[0].masked)
    expect(updateConfig).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('distinguishes log-only safety hits from local blocks even with upstream errors', async () => {
    const row: ContentModerationLog = {
      id: 1, request_id: 'req-1', user_id: 100, user_email: 'u@example.com',
      api_key_id: 9, api_key_name: 'key', group_id: 7, group_name: 'img', endpoint: '/v1/images/generations',
      provider: 'openai', model: 'gpt-image-2', mode: 'risk_control_log_only', action: 'image_safety', flagged: true,
      highest_category: 'image_safety', highest_score: 1, matched_keyword: '', category_scores: {}, threshold_snapshot: {},
      input_excerpt: 'draw something', upstream_latency_ms: null,
      error: 'upstream_status=400\nYour request was rejected by the safety system.',
      violation_count: 0, auto_banned: false, email_sent: false, user_status: 'active', queue_delay_ms: null,
      created_at: '2026-11-27T00:00:00Z',
    }
    const items = [
      row,
      { ...row, id: 2, action: 'openai_safety' },
      { ...row, id: 3, action: 'cyber_policy', mode: 'cyber_log_only' },
      { ...row, id: 4, action: 'hash_block', mode: 'block' }
    ]
    listLogs.mockResolvedValue({ items, total: items.length, page: 1, page_size: 20, pages: 1 })
    const wrapper = mount(RiskControlView, { global: { stubs: { AppLayout: AppLayoutStub, BaseDialog: BaseDialogStub, Icon: true, Select: true, Toggle: true, Pagination: true, ModelWhitelistSelector: ModelWhitelistSelectorStub, ProxySelector: true } } })
    await flushPromises()

    const badges = wrapper.findAll('span.rounded-md')
    const badge = (name: string) => badges.find(el => el.text() === `admin.riskControl.action.${name}`)
    for (const action of ['imageSafety', 'openaiSafety', 'cyberPolicy']) {
      expect(badge(action)?.classes()).toContain('bg-pink-100')
      expect(badge(action)?.classes()).not.toContain('bg-amber-100')
    }
    expect(badge('hashBlock')?.classes()).toContain('bg-red-100')
    wrapper.unmount()
  })

  it('renders claude_safeguard and openai_safety badges and shows both prompt and upstream detail in modal', async () => {
    const safeguardRow: ContentModerationLog = {
      engine_meta: null, id: 11, request_id: 'req-sg', user_id: 100, user_email: 'u@example.com',
      api_key_id: 9, api_key_name: 'key', group_id: 7, group_name: 'claude', endpoint: '/v1/messages',
      provider: 'anthropic', model: 'claude-opus-4-6', mode: 'post_upstream', action: 'claude_safeguard', flagged: true,
      highest_category: 'claude_safeguard:cyber', highest_score: 1, matched_keyword: '', category_scores: {}, threshold_snapshot: {},
      input_excerpt: 'audit https://target.example.com/api/login', upstream_latency_ms: null,
      error: 'This request triggered cyber-related safeguards.',
      violation_count: 1, auto_banned: false, email_sent: true, user_status: 'active', queue_delay_ms: null,
      created_at: '2026-12-19T00:00:00Z',
    }
    const oaiSafetyRow: ContentModerationLog = {
      ...safeguardRow,
      id: 12,
      request_id: 'req-oai',
      endpoint: '/v1/responses',
      provider: 'openai',
      model: 'gpt-5.4',
      mode: 'post_upstream',
      action: 'openai_safety',
      highest_category: 'openai_safety:invalid_prompt',
      input_excerpt: 'flagged reasoning prompt',
      error: 'upstream_status=400 code=invalid_prompt\nYour prompt was flagged as potentially violating our usage policy.',
      violation_count: 2,
      email_sent: true,
    }
    listLogs.mockResolvedValue({ items: [safeguardRow, oaiSafetyRow], total: 2, page: 1, page_size: 20, pages: 1 })
    const wrapper = mount(RiskControlView, { global: { stubs: { AppLayout: AppLayoutStub, BaseDialog: BaseDialogStub, Icon: true, Select: true, Toggle: true, Pagination: true, ModelWhitelistSelector: ModelWhitelistSelectorStub, ProxySelector: true } } })
    await flushPromises()

    const sgBadge = wrapper.findAll('span.rounded-md').find((el) => el.text() === 'admin.riskControl.action.claudeSafeguard')
    expect(sgBadge).toBeDefined()
    expect(sgBadge!.classes()).toContain('bg-red-100')

    const oaiBadge = wrapper.findAll('span.rounded-md').find((el) => el.text() === 'admin.riskControl.action.openaiSafety')
    expect(oaiBadge).toBeDefined()
    expect(oaiBadge!.classes()).toContain('bg-red-100')

    await findButtonByText(wrapper, 'audit https://target.example.com/api/login').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-test="input-detail-summary"]').text()).toContain(safeguardRow.input_excerpt)
    expect(wrapper.find('[data-test="risk-control-show-raw-input"]').exists()).toBe(false)
    expect(wrapper.get('[data-test="input-detail-upstream-error"]').text()).toContain('This request triggered cyber-related safeguards.')
    await findButtonByText(wrapper, 'flagged reasoning prompt').trigger('click')
    await flushPromises()
    expect(getLogInput).not.toHaveBeenCalled()
    expect(wrapper.get('[data-test="input-detail-summary"]').text()).toContain(oaiSafetyRow.input_excerpt)
    expect(wrapper.get('[data-test="input-detail-upstream-error"]').text()).toContain('code=invalid_prompt')
    expect(wrapper.find('[data-test="risk-control-show-raw-input"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('shows an empty key panel for an unconfigured draft engine', async () => {
    getStatus.mockResolvedValue({ ...runtimeStatus(), api_key_statuses: [{ masked: '********oa01', configured: true, status: 'ok' }] })
    const wrapper = mount(RiskControlView, { global: { stubs: { AppLayout: AppLayoutStub, BaseDialog: BaseDialogStub, Icon: true, Select: true, Toggle: true, Pagination: true, ModelWhitelistSelector: ModelWhitelistSelectorStub, ProxySelector: true } } })
    await flushPromises()
    await findButtonByText(wrapper, 'admin.riskControl.openSettings').trigger('click')
    wrapper.findComponent('[data-test="audit-engine-select"]').vm.$emit('update:modelValue', 'typesafe')
    await flushPromises()
    expect(wrapper.get('[data-test="audit-key-statuses"]').text()).toContain('admin.riskControl.apiKeyHealthEmpty')
    expect(wrapper.get('[data-test="audit-key-statuses"]').text()).not.toContain('********oa01')
    expect(updateConfig).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('preserves both engine drafts and saves thresholds independently', async () => {
    const wrapper = mount(RiskControlView, { global: { stubs: { AppLayout: AppLayoutStub, BaseDialog: BaseDialogStub, Icon: true, Select: true, Toggle: true, Pagination: true, ModelWhitelistSelector: ModelWhitelistSelectorStub, ProxySelector: true } } })
    await flushPromises()
    await findButtonByText(wrapper, 'admin.riskControl.openSettings').trigger('click')
    await wrapper.get('[data-test="audit-base-url"]').setValue('https://openai-edited.example')
    await findButtonByText(wrapper, 'admin.riskControl.tabs.riskThresholds').trigger('click')
    await wrapper.get('[data-test="risk-threshold-sexual"]').setValue('73')
    await findButtonByText(wrapper, 'admin.riskControl.tabs.basic').trigger('click')
    const engine = () => wrapper.findComponent('[data-test="audit-engine-select"]')
    engine().vm.$emit('update:modelValue', 'typesafe')
    await flushPromises()
    expect((wrapper.get('[data-test="audit-model"]').element as HTMLInputElement).value).toBe('jev-latest')
    await wrapper.get('[data-test="audit-base-url"]').setValue('https://typesafe-edited.example')
    await findButtonByText(wrapper, 'admin.riskControl.tabs.riskThresholds').trigger('click')
    expect((wrapper.get('[data-test="risk-threshold-sexual"]').element as HTMLInputElement).value).toBe('65')
    await wrapper.get('[data-test="risk-threshold-sexual"]').setValue('91')
    await findButtonByText(wrapper, 'admin.riskControl.tabs.basic').trigger('click')
    engine().vm.$emit('update:modelValue', 'openai')
    await flushPromises()
    expect((wrapper.get('[data-test="audit-base-url"]').element as HTMLInputElement).value).toBe('https://openai-edited.example')
    await findButtonByText(wrapper, 'admin.riskControl.saveConfig').trigger('click')
    await flushPromises()
    expect(updateConfig).toHaveBeenCalledWith(expect.objectContaining({ engine: 'openai', engine_configs: {
      openai: expect.objectContaining({ base_url: 'https://openai-edited.example', thresholds: expect.objectContaining({ sexual: 0.73 }) }),
      typesafe: expect.objectContaining({ base_url: 'https://typesafe-edited.example', thresholds: expect.objectContaining({ sexual: 0.91 }) }),
    } }))
    expect(showError).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('tests the draft engine without switching the active engine', async () => {
    testAPIKeys.mockResolvedValue({ items: [{ status: 'ok', configured: false }], image_count: 0 })
    const wrapper = mount(RiskControlView, { global: { stubs: { AppLayout: AppLayoutStub, BaseDialog: BaseDialogStub, Icon: true, Select: true, Toggle: true, Pagination: true, ModelWhitelistSelector: ModelWhitelistSelectorStub, ProxySelector: true } } })
    await flushPromises()
    await findButtonByText(wrapper, 'admin.riskControl.openSettings').trigger('click')
    wrapper.findComponent('[data-test="audit-engine-select"]').vm.$emit('update:modelValue', 'typesafe')
    await flushPromises()
    await wrapper.get('textarea[autocomplete="new-password"]').setValue('test-only-key')
    await findButtonByText(wrapper, 'admin.riskControl.testInputApiKeys').trigger('click')
    await flushPromises()
    expect(testAPIKeys).toHaveBeenCalledWith(expect.objectContaining({ engine: 'typesafe', api_keys: ['test-only-key'], model: 'jev-latest', thresholds: expect.objectContaining({ sexual: 0.65 }) }))
    expect(updateConfig).not.toHaveBeenCalled()
    expect(wrapper.get('[data-test="active-audit-engine"]').text()).not.toContain('TypeSafe AI')
    wrapper.unmount()
  })

  it.each(['openai', 'typesafe'] as const)('restores the shared defaults for %s without replacing saved thresholds on load', async (engine) => {
    getConfig.mockResolvedValue({ ...baseConfig(), engine, thresholds: { sexual: 0.8, harassment: 0.8 } })
    const wrapper = mount(RiskControlView, { global: { stubs: { AppLayout: AppLayoutStub, BaseDialog: BaseDialogStub, Icon: true, Select: true, Toggle: true, Pagination: true, ModelWhitelistSelector: ModelWhitelistSelectorStub, ProxySelector: true } } })
    await flushPromises()
    await findButtonByText(wrapper, 'admin.riskControl.openSettings').trigger('click')
    await findButtonByText(wrapper, 'admin.riskControl.tabs.riskThresholds').trigger('click')
    expect((wrapper.get('[data-test="risk-threshold-sexual"]').element as HTMLInputElement).value).toBe('80')
    await findButtonByText(wrapper, 'admin.riskControl.riskThresholdReset').trigger('click')
    const defaults = {
      harassment: 98, 'harassment/threatening': 90, hate: 65, 'hate/threatening': 65,
      illicit: 95, 'illicit/violent': 95, 'self-harm': 65, 'self-harm/intent': 85,
      'self-harm/instructions': 65, sexual: 65, 'sexual/minors': 65, violence: 95, 'violence/graphic': 95,
    }
    for (const [category, value] of Object.entries(defaults)) {
      expect((wrapper.get(`[data-test="risk-threshold-${category}"]`).element as HTMLInputElement).value).toBe(String(value))
    }
    if (engine === 'typesafe') expect(wrapper.text()).toContain('admin.riskControl.typeSafeThresholds')
    expect(updateConfig).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('saves the selected model filter mode and models', async () => {
    const wrapper = mount(RiskControlView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          BaseDialog: BaseDialogStub,
          Icon: true,
          Select: true,
          Toggle: true,
          Pagination: true,
          ModelWhitelistSelector: ModelWhitelistSelectorStub,
          ProxySelector: true,
        },
      },
    })

    await flushPromises()

    await findButtonByText(wrapper, 'admin.riskControl.openSettings').trigger('click')
    await findButtonByText(wrapper, 'admin.riskControl.tabs.scope').trigger('click')
    await findButtonByText(wrapper, 'admin.riskControl.modelFilterInclude').trigger('click')
    await wrapper.get('[data-test="model-filter-input"]').setValue('gpt-5.5, gpt-5.4')
    await findButtonByText(wrapper, 'admin.riskControl.saveConfig').trigger('click')
    await flushPromises()

    expect(updateConfig).toHaveBeenCalledWith(expect.objectContaining({
      model_filter: {
        type: 'include',
        models: ['gpt-5.5', 'gpt-5.4'],
      },
    }))
    expect(showError).not.toHaveBeenCalled()
  })

  it('loads unredacted blocked input only when the admin opens a log detail', async () => {
    listLogs.mockResolvedValue({
      items: [moderationLog()],
      total: 1,
      page: 1,
      page_size: 20,
      pages: 1,
    })
    getLogInput.mockResolvedValue({
      id: 41,
      content: 'original unredacted blocked input sk-test-secret',
      is_raw: true,
      truncated: false,
      original_length: 48,
    })
    const wrapper = mount(RiskControlView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          BaseDialog: BaseDialogStub,
          Icon: true,
          Select: true,
          Toggle: true,
          Pagination: true,
          ModelWhitelistSelector: ModelWhitelistSelectorStub,
          ProxySelector: true,
        },
      },
    })
    await flushPromises()

    const detailButton = wrapper.findAll<HTMLButtonElement>('button')
      .find((item) => item.text().includes('saved [已脱敏] preview'))
    expect(detailButton).toBeDefined()
    await detailButton!.trigger('click')
    await flushPromises()

    expect(getLogInput).toHaveBeenCalledWith(41)
    await showRawInput(wrapper)
    expect(wrapper.get('[data-test="risk-control-raw-input"]').text())
      .toContain('original unredacted blocked input sk-test-secret')
    expect(wrapper.find('[data-test="risk-control-raw-input-truncated"]').exists()).toBe(false)
  })

  it('allows an administrator to inspect an upstream cyber-policy prompt', async () => {
    listLogs.mockResolvedValue({
      items: [moderationLog({
        action: 'cyber_policy',
        highest_category: 'cyber_policy',
        matched_keyword: '',
        input_excerpt: 'cyber policy rejection',
      })],
      total: 1,
      page: 1,
      page_size: 20,
      pages: 1,
    })
    getLogInput.mockResolvedValue({
      id: 41,
      content: 'original upstream-blocked cyber prompt',
      is_raw: true,
      truncated: true,
      original_length: 90_000,
      conversation_json: JSON.stringify({
        version: 1,
        protocol: 'gateway_snapshot',
        messages: [
          { role: 'system', text: 'Follow the cyber safety policy.' },
          { role: 'user', text: 'original upstream-blocked cyber prompt' },
        ],
        truncated: false,
      }),
    })
    const wrapper = mount(RiskControlView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          BaseDialog: BaseDialogStub,
          Icon: true,
          Select: true,
          Toggle: true,
          Pagination: true,
          ModelWhitelistSelector: ModelWhitelistSelectorStub,
          ProxySelector: true,
        },
      },
    })
    await flushPromises()

    await findButtonByText(wrapper, 'cyber policy rejection').trigger('click')
    await flushPromises()

    expect(getLogInput).toHaveBeenCalledWith(41)
    expect(wrapper.get('[data-test="audit-conversation"]').isVisible()).toBe(true)
    expect(wrapper.findAll('[data-test="audit-conversation-message"]')
      .some((message) => message.text().includes('original upstream-blocked cyber prompt'))).toBe(true)
    expect(wrapper.find('[data-test="risk-control-raw-input"]').exists()).toBe(false)
    expect(wrapper.get('[data-test="risk-control-show-conversation"]').attributes('aria-selected')).toBe('true')

    await showRawInput(wrapper)
    expect(wrapper.get('[data-test="risk-control-show-raw-input"]').attributes('aria-selected')).toBe('true')
    expect(wrapper.get('[data-test="risk-control-raw-input"]').exists()).toBe(true)
    expect(wrapper.get('[data-test="risk-control-raw-input"]').text())
      .toContain('original upstream-blocked cyber prompt')
    expect(wrapper.get('[data-test="risk-control-raw-input-truncated"]').text())
      .toContain('truncated original length 90000')

    await wrapper.get('[data-test="risk-control-show-conversation"]').trigger('click')
    await showRawInput(wrapper)
    expect(wrapper.get('[data-test="risk-control-raw-input"]').text())
      .toContain('original upstream-blocked cyber prompt')
  })

  it('ignores a stale raw-input response after another log is opened', async () => {
    const first = deferred<ContentModerationLogInput>()
    const second = deferred<ContentModerationLogInput>()
    listLogs.mockResolvedValue({
      items: [
        moderationLog({ id: 41, input_excerpt: 'summary for request 41' }),
        moderationLog({ id: 42, request_id: 'req-42', input_excerpt: 'summary for request 42' }),
      ],
      total: 2,
      page: 1,
      page_size: 20,
      pages: 1,
    })
    getLogInput.mockImplementation((id: number) => (id === 41 ? first.promise : second.promise))
    const wrapper = mount(RiskControlView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          BaseDialog: BaseDialogStub,
          Icon: true,
          Select: true,
          Toggle: true,
          Pagination: true,
          ModelWhitelistSelector: ModelWhitelistSelectorStub,
          ProxySelector: true,
        },
      },
    })
    await flushPromises()

    await findButtonByText(wrapper, 'summary for request 41').trigger('click')
    await findButtonByText(wrapper, 'summary for request 42').trigger('click')
    second.resolve({ id: 42, content: 'raw input for request 42', is_raw: true, truncated: false, original_length: 24 })
    await flushPromises()
    await showRawInput(wrapper)
    expect(wrapper.get('[data-test="risk-control-raw-input"]').text()).toContain('raw input for request 42')

    first.resolve({ id: 41, content: 'raw input for request 41', is_raw: true, truncated: false, original_length: 24 })
    await flushPromises()
    expect(wrapper.get('[data-test="risk-control-raw-input"]').text()).toContain('raw input for request 42')
    expect(wrapper.get('[data-test="risk-control-raw-input"]').text()).not.toContain('raw input for request 41')
  })

  it('keeps the newer request loading when the stale request finishes first', async () => {
    const first = deferred<ContentModerationLogInput>()
    const second = deferred<ContentModerationLogInput>()
    listLogs.mockResolvedValue({
      items: [
        moderationLog({ id: 41, input_excerpt: 'summary for request 41' }),
        moderationLog({ id: 42, request_id: 'req-42', input_excerpt: 'summary for request 42' }),
      ],
      total: 2,
      page: 1,
      page_size: 20,
      pages: 1,
    })
    getLogInput.mockImplementation((id: number) => (id === 41 ? first.promise : second.promise))
    const wrapper = mount(RiskControlView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          BaseDialog: BaseDialogStub,
          Icon: true,
          Select: true,
          Toggle: true,
          Pagination: true,
          ModelWhitelistSelector: ModelWhitelistSelectorStub,
          ProxySelector: true,
        },
      },
    })
    await flushPromises()

    await findButtonByText(wrapper, 'summary for request 41').trigger('click')
    await findButtonByText(wrapper, 'summary for request 42').trigger('click')
    first.resolve({ id: 41, content: 'raw input for request 41', is_raw: true, truncated: false, original_length: 24 })
    await flushPromises()
    expect(wrapper.get('[aria-busy="true"]').exists()).toBe(true)

    second.resolve({ id: 42, content: 'raw input for request 42', is_raw: true, truncated: false, original_length: 24 })
    await flushPromises()
    expect(wrapper.find('[aria-busy="true"]').exists()).toBe(false)
    await showRawInput(wrapper)
    expect(wrapper.get('[data-test="risk-control-raw-input"]').text()).toContain('raw input for request 42')
  })

  it('discards a pending raw-input failure after the detail is closed', async () => {
    const pending = deferred<ContentModerationLogInput>()
    listLogs.mockResolvedValue({
      items: [moderationLog()],
      total: 1,
      page: 1,
      page_size: 20,
      pages: 1,
    })
    getLogInput.mockReturnValue(pending.promise)
    const wrapper = mount(RiskControlView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          BaseDialog: BaseDialogStub,
          Icon: true,
          Select: true,
          Toggle: true,
          Pagination: true,
          ModelWhitelistSelector: ModelWhitelistSelectorStub,
          ProxySelector: true,
        },
      },
    })
    await flushPromises()

    await findButtonByText(wrapper, 'saved [已脱敏] preview').trigger('click')
    await findButtonByText(wrapper, 'common.close').trigger('click')
    pending.reject(new Error('late network failure'))
    await flushPromises()

    expect(showError).not.toHaveBeenCalled()
    expect(wrapper.find('[data-test="risk-control-raw-input"]').exists()).toBe(false)
  })

  it('labels a legacy blocked record as a saved summary when raw text is unavailable', async () => {
    listLogs.mockResolvedValue({
      items: [moderationLog()],
      total: 1,
      page: 1,
      page_size: 20,
      pages: 1,
    })
    getLogInput.mockResolvedValue({
      id: 41,
      content: 'legacy [已脱敏] preview',
      is_raw: false,
      truncated: false,
      original_length: 0,
    })
    const wrapper = mount(RiskControlView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          BaseDialog: BaseDialogStub,
          Icon: true,
          Select: true,
          Toggle: true,
          Pagination: true,
          ModelWhitelistSelector: ModelWhitelistSelectorStub,
          ProxySelector: true,
        },
      },
    })
    await flushPromises()

    await findButtonByText(wrapper, 'saved [已脱敏] preview').trigger('click')
    await flushPromises()

    expect(wrapper.text()).toContain('admin.riskControl.inputDetailSummaryContent')
    expect(wrapper.text()).toContain('admin.riskControl.inputDetailUnavailableHint')
    await showRawInput(wrapper)
    expect(wrapper.get('[data-test="risk-control-raw-input"]').text()).toContain('legacy [已脱敏] preview')
  })

  it('keeps the redacted summary visibly marked when raw input loading fails', async () => {
    listLogs.mockResolvedValue({
      items: [moderationLog()],
      total: 1,
      page: 1,
      page_size: 20,
      pages: 1,
    })
    getLogInput.mockRejectedValue(new Error('network failure'))
    const wrapper = mount(RiskControlView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          BaseDialog: BaseDialogStub,
          Icon: true,
          Select: true,
          Toggle: true,
          Pagination: true,
          ModelWhitelistSelector: ModelWhitelistSelectorStub,
          ProxySelector: true,
        },
      },
    })
    await flushPromises()

    await findButtonByText(wrapper, 'saved [已脱敏] preview').trigger('click')
    await flushPromises()

    expect(showError).toHaveBeenCalledWith('admin.riskControl.inputDetailLoadFailed')
    await showRawInput(wrapper)
    expect(wrapper.get('[data-test="risk-control-raw-input"]').text()).toContain('saved [已脱敏] preview')
    expect(wrapper.get('[data-test="risk-control-raw-input-error"]').exists()).toBe(true)
  })

  it('does not offer raw-input loading for non-blocking audit rows', async () => {
    listLogs.mockResolvedValue({
      items: [moderationLog({
        action: 'allow',
        flagged: false,
        highest_category: '',
        highest_score: 0,
        matched_keyword: '',
        input_excerpt: 'ordinary allowed summary',
      })],
      total: 1,
      page: 1,
      page_size: 20,
      pages: 1,
    })
    const wrapper = mount(RiskControlView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          BaseDialog: BaseDialogStub,
          Icon: true,
          Select: true,
          Toggle: true,
          Pagination: true,
          ModelWhitelistSelector: ModelWhitelistSelectorStub,
          ProxySelector: true,
        },
      },
    })
    await flushPromises()

    const detailButton = wrapper.findAll<HTMLButtonElement>('button')
      .find((item) => item.text().includes('ordinary allowed summary'))
    expect(detailButton).toBeUndefined()
    expect(getLogInput).not.toHaveBeenCalled()
  })

  it('submits edited risk control thresholds when saving moderation config', async () => {
    const wrapper = mount(RiskControlView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          BaseDialog: BaseDialogStub,
          Icon: true,
          Select: true,
          Toggle: true,
          Pagination: true,
          ModelWhitelistSelector: ModelWhitelistSelectorStub,
          ProxySelector: true,
        },
      },
    })

    await flushPromises()

    await findButtonByText(wrapper, 'admin.riskControl.openSettings').trigger('click')
    await findButtonByText(wrapper, 'admin.riskControl.tabs.riskThresholds').trigger('click')
    await wrapper.get('[data-test="risk-threshold-sexual"]').setValue('72')
    await wrapper.get('[data-test="risk-threshold-harassment"]').setValue('99')
    await findButtonByText(wrapper, 'admin.riskControl.saveConfig').trigger('click')
    await flushPromises()

    expect(updateConfig).toHaveBeenCalledWith(expect.objectContaining({
      thresholds: expect.objectContaining({
        sexual: 0.72,
        harassment: 0.99,
      }),
    }))
    expect(showError).not.toHaveBeenCalled()
  })

  it('describes worker runtime as async audit and pre-block record processing', async () => {
    getStatus.mockResolvedValue({
      ...runtimeStatus(),
      mode: 'observe',
      processed: 12,
      queue_length: 2,
    })

    const wrapper = mount(RiskControlView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          BaseDialog: BaseDialogStub,
          Icon: true,
          Select: true,
          Toggle: true,
          Pagination: true,
          ModelWhitelistSelector: ModelWhitelistSelectorStub,
          ProxySelector: true,
        },
      },
    })

    await flushPromises()

    expect(wrapper.text()).toContain('admin.riskControl.workerStatusHint')
    expect(wrapper.text()).not.toContain('admin.riskControl.preBlockSyncStatus')
    expect(wrapper.text()).toContain('admin.riskControl.records')
    expect(wrapper.text()).toContain('12')
    expect(wrapper.text()).toContain('2 / 32,768')
  })

  it('shows pre-block synchronous moderation metrics separately from worker queue', async () => {
    getStatus.mockResolvedValue({
      ...runtimeStatus(),
      pre_block_active: 2,
      pre_block_checked: 128,
      pre_block_allowed: 120,
      pre_block_blocked: 8,
      pre_block_errors: 1,
      pre_block_avg_latency_ms: 86,
      pre_block_api_key_active: 2,
      pre_block_api_key_available_count: 2,
      pre_block_api_key_total_calls: 128,
      active_workers: 3,
      worker_count: 7,
      pre_block_api_key_loads: [
        {
          index: 0,
          key_hash: 'hash-one',
          masked: 'sk-...one',
          status: 'ok',
          active: 1,
          total: 72,
          success: 70,
          errors: 2,
          avg_latency_ms: 84,
          last_latency_ms: 80,
          last_http_status: 200,
        },
        {
          index: 1,
          key_hash: 'hash-two',
          masked: 'sk-...two',
          status: 'ok',
          active: 1,
          total: 56,
          success: 56,
          errors: 0,
          avg_latency_ms: 90,
          last_latency_ms: 92,
          last_http_status: 200,
        },
      ],
    })

    const wrapper = mount(RiskControlView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          BaseDialog: BaseDialogStub,
          Icon: true,
          Select: true,
          Toggle: true,
          Pagination: true,
          ModelWhitelistSelector: ModelWhitelistSelectorStub,
          ProxySelector: true,
        },
      },
    })

    await flushPromises()

    expect(wrapper.text()).toContain('admin.riskControl.preBlockSyncStatus')
    expect(wrapper.text()).toContain('admin.riskControl.preBlockSyncHint')
    expect(wrapper.text()).not.toContain('admin.riskControl.workerStatus')
    expect(wrapper.text()).toContain('admin.riskControl.records')
    expect(wrapper.text()).toContain('128')
    expect(wrapper.text()).toContain('120')
    expect(wrapper.text()).toContain('8')
    expect(wrapper.text()).toContain('86 ms')
    expect(wrapper.text()).toContain('admin.riskControl.preBlockAPIKeyLoad')
    expect(wrapper.text()).toContain('sk-...one')
    expect(wrapper.text()).toContain('sk-...two')
    expect(wrapper.text()).toContain('72')
    expect(wrapper.text()).toContain('56')
    expect(wrapper.text()).toContain('同步并发 2 / 可用 Key 2，累计 128 次，worker：3 / 7')

    const runtimeCards = wrapper.get('[data-test="pre-block-runtime-cards"]')
    const syncCard = wrapper.get('[data-test="pre-block-sync-card"]')
    const apiKeyLoadCard = wrapper.get('[data-test="pre-block-api-key-load-card"]')

    expect(runtimeCards.classes()).toEqual(expect.arrayContaining([
      'grid',
      'grid-cols-1',
      'xl:grid-cols-[minmax(0,520px)_minmax(0,1fr)]',
    ]))
    expect(syncCard.element.parentElement).toBe(runtimeCards.element)
    expect(apiKeyLoadCard.element.parentElement).toBe(runtimeCards.element)
    expect(syncCard.classes()).toContain('card')
    expect(apiKeyLoadCard.classes()).toContain('card')
    expect(syncCard.get('h2').text()).toBe('admin.riskControl.preBlockSyncStatus')
    expect(syncCard.text()).toContain('admin.riskControl.preBlockSyncHint')
    expect(apiKeyLoadCard.get('h2').text()).toBe('admin.riskControl.preBlockAPIKeyLoad')
    expect(apiKeyLoadCard.text()).toContain('admin.riskControl.preBlockAPIKeyLoadHint')
    expect(wrapper.get('[data-test="pre-block-api-key-load-list"]').classes()).toEqual(expect.arrayContaining([
      'max-h-[280px]',
      'overflow-y-auto',
    ]))
  })

  it('loads and saves excluded_account_ids under scope settings', async () => {
    getConfig.mockResolvedValue({
      ...baseConfig(),
      all_groups: false,
      group_ids: [1, 2],
      excluded_account_ids: [101],
      excluded_accounts: [
        { id: 101, name: 'Anthropic-OAuth-1', platform: 'anthropic', type: 'oauth' },
      ],
    })
    searchAccounts.mockResolvedValue([
      { id: 101, name: 'Anthropic-OAuth-1', platform: 'anthropic', type: 'oauth' },
      { id: 202, name: 'OpenAI-APIKey-2', platform: 'openai', type: 'apikey' },
    ])
    updateConfig.mockImplementation(async (payload: UpdateContentModerationConfig) => ({
      ...baseConfig(),
      all_groups: payload.all_groups ?? false,
      group_ids: payload.group_ids ?? [],
      excluded_account_ids: payload.excluded_account_ids ?? [],
      excluded_accounts: [
        { id: 101, name: 'Anthropic-OAuth-1', platform: 'anthropic', type: 'oauth' },
        { id: 202, name: 'OpenAI-APIKey-2', platform: 'openai', type: 'apikey' },
      ],
    }))

    const wrapper = mount(RiskControlView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          BaseDialog: BaseDialogStub,
          Icon: true,
          Select: true,
          Toggle: true,
          Pagination: true,
          ModelWhitelistSelector: ModelWhitelistSelectorStub,
          ProxySelector: true,
        },
      },
    })

    await flushPromises()
    expect(wrapper.get('[data-test="excluded-accounts-overview"]').text()).toContain('Anthropic-OAuth-1')

    await findButtonByText(wrapper, 'admin.riskControl.openSettings').trigger('click')
    await findButtonByText(wrapper, 'admin.riskControl.tabs.scope').trigger('click')

    const searchInput = wrapper.get('[data-test="excluded-account-search"]')
    await searchInput.trigger('focus')
    await flushPromises()

    expect(searchAccounts).toHaveBeenCalledWith({
      search: undefined,
      all_groups: false,
      group_ids: [1, 2],
      limit: 20,
    })

    await wrapper.get('[data-test="excluded-account-option-202"]').trigger('click')
    await findButtonByText(wrapper, 'admin.riskControl.saveConfig').trigger('click')
    await flushPromises()

    expect(updateConfig).toHaveBeenCalledWith(
      expect.objectContaining({
        all_groups: false,
        group_ids: [1, 2],
        excluded_account_ids: [101, 202],
      })
    )
    wrapper.unmount()
  })
})
