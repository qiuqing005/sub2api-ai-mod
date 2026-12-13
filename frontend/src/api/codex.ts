export interface CodexModelsManifestResult {
  content: string
  modelCount: number
  responseBytes: number
}

function normalizeCodexBaseUrl(baseUrl: string): string {
  const fallback = typeof window !== 'undefined' ? window.location.origin : ''
  const value = (baseUrl || fallback).trim().replace(/\/+$/, '')
  if (!value) return '/v1'
  return /\/v1$/i.test(value) ? value : `${value}/v1`
}

export function buildCodexModelsManifestUrl(
  baseUrl: string,
  clientVersion?: string
): string {
  // Downloads use the gateway's automatically maintained identity. Only real
  // clients that need version-specific negotiation should supply a version.
  const params = new URLSearchParams(clientVersion
    ? { client_version: clientVersion }
    : { format: 'codex' })
  return `${buildCodexModelCatalogUrl(baseUrl)}?${params.toString()}`
}

export function buildCodexModelCatalogUrl(baseUrl: string): string {
  return `${normalizeCodexBaseUrl(baseUrl)}/models`
}

export async function fetchKeyModels(apiKey: string, prefix: string, signal: AbortSignal): Promise<string[]> {
  const response = await fetch(`${prefix}/v1/models`, {
    headers: { Accept: 'application/json', Authorization: `Bearer ${apiKey}` },
    redirect: 'error', cache: 'no-store', signal
  })
  if (!response.ok) throw new Error(`Model directory HTTP ${response.status}`)
  const payload = await response.json()
  if (!Array.isArray(payload?.data)) throw new Error('Invalid model directory')
  // These identifiers are also inserted into copyable shell and TOML snippets.
  return [...new Set<string>(payload.data.map((item: {id?: unknown} | null) => item?.id)
    .filter((id: unknown): id is string => typeof id === 'string' && /^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,254}$/.test(id)))]
}

function isCodexModelsManifest(value: unknown): value is { models: unknown[] } {
  return typeof value === 'object' && value !== null && Array.isArray((value as { models?: unknown }).models)
}

export async function fetchCodexModelsManifest(
  baseUrl: string,
  apiKey: string,
  signal?: AbortSignal
): Promise<CodexModelsManifestResult> {
  const response = await fetch(buildCodexModelsManifestUrl(baseUrl), {
    method: 'GET',
    headers: {
      Accept: 'application/json',
      Authorization: `Bearer ${apiKey}`
    },
    cache: 'no-store',
    signal
  })

  if (!response.ok) {
    throw new Error(`Codex models request failed with status ${response.status}`)
  }

  const text = await response.text()
  const payload: unknown = JSON.parse(text)
  if (!isCodexModelsManifest(payload)) {
    throw new Error('Codex models response is not a valid manifest')
  }

  return {
    content: JSON.stringify(payload, null, 2),
    modelCount: payload.models.length,
    responseBytes: new TextEncoder().encode(text).byteLength
  }
}
