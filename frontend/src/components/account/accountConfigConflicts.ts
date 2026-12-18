export interface AccountConfigCheck {
  scope: 'edit' | 'create' | 'bulk'
  openai: boolean
  models: boolean
  mapping: boolean
  canPassthrough?: boolean
  passthrough?: boolean
  filter?: boolean
  rawRelay?: boolean
  headers?: boolean
  compactOff?: boolean
  compactMapping?: boolean
  textDisabled?: boolean
  proxyMissing?: boolean
  mixed?: boolean
  codexMode?: string
  experimental?: boolean
  compression?: boolean
  cliOff?: boolean
  appServer?: boolean
}

export function accountConfigConflicts(draft: AccountConfigCheck, zh: boolean) {
  const items: { field: string; selector: string; text: string }[] = []
  function add(field: string, selector: string, cn: string, en: string) {
    items.push({ field, selector, text: zh ? cn : en })
  }
  const bulk = draft.scope === 'bulk'
  const pass = bulk ? '#bulk-edit-openai-passthrough-enabled' : `[data-testid="${draft.scope}-openai-passthrough-toggle"]`
  const filter = bulk ? '#bulk-edit-openai-passthrough-model-filter-enabled' : `[data-testid="${draft.scope}-openai-passthrough-model-filter"]`
  if (draft.proxyMissing) add('proxy', bulk ? '#bulk-edit-proxy-enabled' : '[data-config-proxy]',
    '代理引用已不在可选列表中。请核对代理后再保存，避免出口与预期不符。',
    'The selected proxy is unavailable. Check the proxy reference before saving.')
  if (draft.mixed && draft.models) add('mixed', '#bulk-edit-model-restriction-enabled',
    '跨平台写入同一份模型规则。只有上游支持的目标模型才能调用。',
    'The same model rules will be written across platforms. Each upstream must support the target models.')
  if (!draft.openai) return items

  if (draft.rawRelay && (draft.models || draft.headers)) {
    add('relay', '[data-testid="edit-openai-raw-relay-toggle"]',
      '原样中继会跳过账号模型映射和自定义请求头。关闭原样中继后这些配置才生效。',
      'Raw relay bypasses account model mapping and header overrides. Turn it off to use these settings.')
  }
  if (draft.passthrough && draft.filter === false && (draft.models || bulk)) {
    add('filter', filter, '自动透传已开启，未启用模型筛选。白名单和映射不参与筛选，本次不会写入模型规则。',
      'Passthrough without filtering bypasses the allowlist and mappings. Model rules will not be written.')
  } else if (draft.passthrough && draft.filter && draft.mapping) {
    add('mapping', pass, '透传筛选只匹配来源模型，映射目标不会改写请求。需要改写时请关闭自动透传。',
      'Passthrough checks source models only. Turn it off to rewrite requests to the mapped targets.')
  } else if (bulk && draft.passthrough === false && draft.filter) {
    add('inactiveFilter', pass, '透传筛选仅在自动透传开启时生效。本次将关闭自动透传。',
      'Model filtering requires passthrough, which this update turns off.')
  } else if (bulk && draft.canPassthrough !== false && draft.passthrough !== false && (draft.models || draft.passthrough || draft.filter !== undefined)) {
    add('conditional', draft.passthrough === undefined ? pass : filter,
      '未勾选的透传或筛选项沿用各账号原值。透传时仅开启筛选的账号检查来源模型，映射目标不改写。',
      'Unselected flags keep each account’s values. With passthrough, filtering only checks sources and never rewrites targets.')
  }
  if (draft.compactOff && draft.compactMapping) add('compact',
    bulk ? '#bulk-edit-openai-compact-mode-enabled' : '[data-config-compact]',
    'Compact 已强制关闭，Compact 映射只在允许压缩请求时生效。',
    'Compact is forced off. Compact mappings require Compact requests to be allowed.')
  if (draft.textDisabled) add('responses',
    bulk ? '#bulk-edit-openai-endpoint-capabilities-enabled' : '[data-testid="openai-endpoint-capability-chat_completions"]',
    '文本生成能力已关闭，Responses 模式将回到自动。启用文本生成后才能指定模式。',
    'Without text generation, Responses mode resets to automatic. Enable text generation to select a mode.')
  if (draft.cliOff && draft.appServer) add('cli', bulk ? '#bulk-edit-openai-codex-cli-only-enabled' : '[data-config-cli]',
    '额外放行 app-server 依赖「仅 Codex CLI」。父开关关闭时，子项不会生效。',
    'The app-server exception requires Codex CLI only. The exception is inactive while the parent is off.')
  if (draft.codexMode === 'full' && draft.experimental) {
    add('codex', `[data-testid="${draft.scope}-codex-strategy"] summary`,
      'full + klno 不包含 device 专属功能，不能触发自动 Zstd。显式压缩设置独立生效。',
      'full + klno excludes device-only features and does not trigger automatic Zstd. Explicit compression is independent.')
  } else if (draft.codexMode === 'device' && draft.experimental && draft.compression === false) {
    add('compression', bulk ? '[data-testid="bulk-compression"]' : `[data-testid="${draft.scope}-codex-request-compression-toggle"]`,
      'Zstd 已显式关闭，会覆盖 device + klno 的自动压缩。',
      'Explicitly disabling Zstd overrides automatic compression for device + klno.')
  }
  return items
}
