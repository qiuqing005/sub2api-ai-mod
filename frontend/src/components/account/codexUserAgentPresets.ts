export const devices = [
  { id: 'win10', label: 'Windows 10 · x64', suffix: '(Windows 10; x86_64) WindowsTerminal' },
  { id: 'win11', label: 'Windows 11 · x64', suffix: '(Windows 11; x86_64) WindowsTerminal' },
  { id: 'linux', label: 'Linux · x64', suffix: '(Linux; x86_64) xterm-256color' },
  { id: 'linux-arm', label: 'Linux · ARM64', suffix: '(Linux; aarch64) xterm-256color' },
  { id: 'mac', label: 'macOS · Apple Silicon', suffix: '(Mac OS X; arm64) iTerm.app' },
  { id: 'mac-intel', label: 'macOS · Intel', suffix: '(Mac OS X; x86_64) iTerm.app' }
] as const

export function selectedDevice(value: string) {
  if (!value.trim()) return 'default'
  const suffix = value.trim().match(/^codex_cli_rs\/[\d.]+(?:-[\w.]+)? (.+)$/)?.[1]
  return devices.find(device => device.suffix === suffix)?.id ?? 'custom'
}
