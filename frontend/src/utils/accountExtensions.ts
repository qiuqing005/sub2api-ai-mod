export type CodexFingerprintMode = 'off' | 'device' | 'session' | 'full'
export type ClaudeCompression = 'auto' | 'on' | 'off'

export function supportsClaudeCompression(platform: string, type: string) {
  return platform === 'anthropic' && ['oauth', 'setup-token', 'apikey'].includes(type)
}

export function readClaudeCompression(extra?: Record<string, unknown> | null): ClaudeCompression {
  if (!extra || !('claude_request_gzip_enabled' in extra)) return 'auto'
  const value = extra.claude_request_gzip_enabled
  return value === true || (typeof value === 'string' && /^(1|true|t)$/i.test(value.trim())) ? 'on' : 'off'
}

export function applyClaudeCompression(extra: Record<string, unknown> | undefined, value: ClaudeCompression) {
  const result = { ...extra }
  if (value === 'auto') delete result.claude_request_gzip_enabled
  else result.claude_request_gzip_enabled = value === 'on'
  return result
}

export function readExperimentalStrategy(value: unknown): boolean {
  return value === true || (typeof value === 'number' && value !== 0) ||
    (typeof value === 'string' && /^(true|1)$/i.test(value.trim()))
}
