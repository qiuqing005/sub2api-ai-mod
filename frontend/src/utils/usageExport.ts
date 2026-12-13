export function escapeUsageCSV(value: unknown): string {
  if (value == null) return ''
  const str = String(value)
  const escaped = str.replace(/"/g, '""')
  if (str === '-') return str
  if (typeof value === 'string' && /^(?:[\t\r\n]|\s*[=+\-@])/.test(str)) return `"'${escaped}"`
  return /[",\r\n]/.test(str) ? `"${escaped}"` : str
}

export const usageCSVLine = (row: readonly unknown[]) => row.map(escapeUsageCSV).join(',')
