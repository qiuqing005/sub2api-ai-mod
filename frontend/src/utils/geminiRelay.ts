import { isOfficialGeminiBaseUrl } from './geminiExplicitCache'

type Bridge = 'chat_completions' | 'responses'
export type GeminiRelaySettings = { protocol: Bridge | 'native'; urls: Record<Bridge, string> }

export function readGeminiRelay(credentials: Record<string, unknown> = {}): GeminiRelaySettings {
  const raw = credentials.api_protocol
  const protocol = typeof raw === 'string' ? raw.trim() : ''
  const urls = credentials.api_base_urls as Record<string, unknown> | undefined
  return {
    protocol: protocol === 'chat_completions' || protocol === 'responses' ? protocol : 'native',
    urls: {
      chat_completions: typeof urls?.chat_completions === 'string' ? urls.chat_completions : '',
      responses: typeof urls?.responses === 'string' ? urls.responses : '',
    },
  }
}

export function applyGeminiRelay(credentials: Record<string, unknown>, settings: GeminiRelaySettings): boolean {
  const { protocol, urls } = settings
  if (protocol === 'native') {
    // Absent and legacy "adaptive" both mean native. Preserve unrelated settings.
    if (readGeminiRelay(credentials).protocol !== 'native') delete credentials.api_protocol
    return true
  }
  const override = urls[protocol].trim()
  const base = override || String(credentials.base_url || '').trim()
  if (isOfficialGeminiBaseUrl(base)) return false
  try {
    const target = new URL(base)
    if (!['http:', 'https:'].includes(target.protocol) || target.username || target.password || target.search || target.hash) return false
  } catch { return false }
  credentials.api_protocol = protocol
  const overrides = { ...(credentials.api_base_urls as Record<string, unknown> | undefined) }
  if (override) overrides[protocol] = override
  else delete overrides[protocol]
  if (Object.keys(overrides).length) credentials.api_base_urls = overrides
  else delete credentials.api_base_urls
  return true
}
