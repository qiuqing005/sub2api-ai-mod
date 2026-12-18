export const scopes = ['usage', 'error', 'summary', 'report'] as const
export type Scope = typeof scopes[number]
export interface Display {
  order: string[]
  fields: string[]
}
export type Preferences = Record<Scope, Display>
export const latency = ['upload', 'first', 'total', 'speed']
export const resource = (key: string) => key === 'cpu' || key === 'memory' || key === 'cacheDisk'

const list = {
  basic: 'at model account group user username keyName type effort endpoint gateway routeGateway id upstream agent ip status',
  latency: latency.join(' '),
  perf: 'retry retryTime parse queue compress connect wait',
  bill: 'cost accountCost standardCost billing tokens inTokens uncached output cacheTokens cacheWrite rate drain settled',
  optimization: 'raw wire saved encoding seg rust',
}
const groups: Record<Scope, Record<string, string>> = {
  usage: list,
  error: { ...list, errors: 'category reason' },
  summary: { stats: 'requests tokenSum hit spend avg p50', resources: 'cpu memory cacheDisk' },
  report: {
    focus: 'first total speed rate',
    timing: 'major upload parse queue compress connect net retryTime wait outputTime',
    transport: 'raw wire encoding saved seg rust',
    cache: 'inTokens cacheTokens uncached cacheWrite trend delta',
    attempts: 'retry attempts route',
    payment: 'tokens output cost billing accountCost standardCost drain settled',
    request: 'at user username account keyName group endpoint effort type gateway routeGateway ip agent upstream detail',
  },
}

const presets = {
  usage: [
    'at ip user username keyName model effort endpoint account group type billing tokens uncached output rate cacheTokens cacheWrite cost standardCost accountCost upload first total speed retry retryTime',
    'at model effort upload first total speed compress wait retryTime',
    'at user model effort account tokens uncached output rate cacheTokens cacheWrite cost standardCost accountCost settled drain',
  ],
  error: [
    'at ip user keyName model endpoint account group gateway type status category retry reason cost',
    'at model status upload total connect wait retryTime',
    'at model status tokens cost drain settled',
  ],
  summary: ['requests tokenSum hit spend p50 avg cpu memory cacheDisk', 'p50 avg requests hit cpu memory cacheDisk', 'spend tokenSum hit requests'],
  report: ['focus timing transport cache attempts payment request', 'focus timing attempts transport cache request', 'payment cache focus attempts request'],
}

export function fieldGroups(scope: Scope) {
  return Object.entries(groups[scope]).map(([id, keys]) => ({ id, fields: keys.split(' ') }))
}

export function preset(scope: Scope, index = 0): Display {
  const order = presets[scope][index].split(' ')
  return {
    order,
    fields: scope === 'report' ? order.flatMap(id => groups.report[id].split(' ')) : [...order],
  }
}

// Keep hidden positions in storage. Only the active projection crosses the report boundary.
export function activeDisplay(scope: Scope, config: Display): Display {
  const order = config.order.filter(key => scope === 'report'
    ? groups.report[key].split(' ').some(field => config.fields.includes(field))
    : config.fields.includes(key))
  return { order, fields: scope === 'report' ? [...config.fields] : [...order] }
}

export function selectFields(scope: Scope, config: Display, keys: string[], enabled: boolean) {
  config.fields = enabled
    ? [...new Set([...config.fields, ...keys])]
    : config.fields.filter(k => !keys.includes(k))
  if (!enabled) return
  const added = scope === 'report'
    ? fieldGroups(scope).filter(g => g.fields.some(k => keys.includes(k))).map(g => g.id)
    : keys
  for (const key of added) {
    if (config.order.includes(key)) continue
    let at = config.order.length
    if (scope === 'summary' && !resource(key)) {
      const first = config.order.findIndex(resource)
      if (first >= 0) at = first
    } else if (scope !== 'report' && latency.includes(key)) {
      const next = config.order.findIndex(k => latency.indexOf(k) > latency.indexOf(key))
      const last = config.order.map(k => latency.includes(k)).lastIndexOf(true)
      if (last >= 0) at = next < 0 ? last + 1 : next
    }
    config.order.splice(at, 0, key)
  }
}

export function moveField(scope: Scope, config: Display, from: string, to: string) {
  if (scope === 'summary' && resource(from) !== resource(to)) return
  const i = config.order.indexOf(from)
  const j = config.order.indexOf(to)
  if (i >= 0 && j >= 0 && i !== j) config.order.splice(j, 0, ...config.order.splice(i, 1))
}

// Reorder the visible projection only. Hidden fields keep their saved slots.
export function reorderColumns(config: Display, fields: string[]): Display {
  const visible = new Set(config.fields)
  if (fields.length !== visible.size || new Set(fields).size !== fields.length || fields.some(k => !visible.has(k))) return config
  let i = 0
  return { ...config, order: config.order.map(k => visible.has(k) ? fields[i++] : k) }
}

function sanitize(scope: Scope, value?: Display): Display {
  if (!Array.isArray(value?.fields) || !Array.isArray(value.order)) return preset(scope)
  const allowed = fieldGroups(scope).flatMap(g => g.fields)
  const fields = [...new Set(value.fields.filter(k => allowed.includes(k)))]
  if (!fields.length) return preset(scope)
  const validOrder = scope === 'report' ? Object.keys(groups.report) : allowed
  const order = [...new Set(value.order.filter(k => validOrder.includes(k)))]
  if (scope === 'summary') order.sort((a, b) => Number(resource(a)) - Number(resource(b)))
  const result = { fields, order }
  selectFields(scope, result, fields, true)
  return result
}

export const slotKeys: Record<string, string> = {
  at: 'created_at', ip: 'ip_address', keyName: 'api_key', type: 'stream', billing: 'billing_mode',
  effort: 'reasoning_effort', id: 'request_id', upstream: 'upstream_request_id', agent: 'user_agent',
  routeGateway: 'route_gateway', gateway: 'platform', reason: 'message',
}
export const errorSlots = { ...slotKeys, ip: 'client_ip', type: 'type' }

function migrate(scope: 'usage' | 'error', raw: string | null, version?: string | null) {
  const config = preset(scope)
  if (!raw) return config
  let hidden: unknown
  try { hidden = JSON.parse(raw) } catch { return config }
  if (!Array.isArray(hidden) || hidden.some(k => typeof k !== 'string')) return config
  const disabled = new Set(hidden)
  const previous = scope === 'usage' ? ['id', 'upstream', 'routeGateway', 'agent'] : ['agent']
  if (scope === 'usage') {
    const versions = ['request-id', 'upstream-request-id', 'route-gateway'].map(k => `${k}-hidden-by-default`)
    for (const k of ['request_id', 'upstream_request_id', 'route_gateway'].slice(versions.indexOf(version ?? '') + 1)) {
      disabled.add(k)
    }
  }
  const columns: Record<string, string> = scope === 'usage' ? {
    ...slotKeys, uncached: 'tokens', output: 'tokens', cacheTokens: 'tokens', cacheWrite: 'tokens',
    accountCost: 'cost', standardCost: 'cost', upload: 'latency', first: 'latency', total: 'latency', speed: 'latency', retryTime: 'retry',
  } : errorSlots
  config.order.push(...previous)
  config.fields = config.order.filter(k => k === 'user' || k === 'at' || k === 'rate'
    || (scope === 'error' && k === 'status') || !disabled.has(columns[k] ?? k))
  return config
}

export function displayKey(user?: { id: number; role: string } | null) {
  return user?.id && user.role ? `usage-display:v1:admin/usage:${user.role}:${user.id}` : ''
}

export function saveDisplay(key: string, config: Preferences) {
  if (!key) return false
  try {
    localStorage.setItem(key, JSON.stringify({ ...config, layoutVersion: 2 }))
    return true
  } catch { return false }
}

export function loadDisplay(key: string): Preferences {
  const defaults = { usage: preset('usage'), error: preset('error'), summary: preset('summary'), report: preset('report') }
  if (!key) return defaults
  try {
    const raw = localStorage.getItem(key)
    if (raw) {
      const parsed = JSON.parse(raw)
      for (const scope of scopes) defaults[scope] = sanitize(scope, parsed?.[scope])
      if (!parsed?.layoutVersion) {
        // Upgrade untouched daily presets, never re-enable fields in a custom layout.
        for (const scope of ['usage', 'summary'] as const) {
          const old = preset(scope).order.filter(k => !['effort', 'standardCost', 'cacheDisk'].includes(k))
          const saved = defaults[scope]
          if (saved.order.join() === old.join() && saved.fields.join() === old.join()) defaults[scope] = preset(scope)
        }
      }
    } else {
      const usage = localStorage.getItem('usage-hidden-columns')
      const error = localStorage.getItem('usage-error-hidden-columns')
      defaults.usage = migrate('usage', usage, localStorage.getItem('usage-hidden-columns-version'))
      defaults.error = migrate('error', error)
      if (usage || error) saveDisplay(key, defaults)
    }
  } catch { /* Storage can be disabled or malformed. */ }
  return defaults
}

export function hitRate(read?: number | null, input?: number | null, write?: number | null) {
  if (read == null || input == null) return null
  const total = input + read + (write ?? 0)
  return total > 0 && Number.isFinite(total) ? read / total * 100 : null
}

export function duration(ms?: number | null) {
  if (ms == null || !Number.isFinite(ms)) return '-'
  if (ms < 1000) return `${Math.round(ms)}ms`
  if (ms < 60_000) return `${(ms / 1000).toFixed(2)}s`
  const sec = Math.round(ms / 1000)
  return sec < 3600 ? `${Math.floor(sec / 60)}m ${sec % 60}s` : `${Math.floor(sec / 3600)}h ${Math.floor(sec % 3600 / 60)}m`
}
