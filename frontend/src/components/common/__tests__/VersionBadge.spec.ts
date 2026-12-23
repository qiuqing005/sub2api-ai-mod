import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { reactive, ref } from 'vue'
import VersionBadge from '../VersionBadge.vue'

const mocks = vi.hoisted(() => ({
  fetchVersion: vi.fn(),
  clearVersionCache: vi.fn(),
  getRollbackVersions: vi.fn(),
  rollback: vi.fn(),
  performUpdate: vi.fn(),
  restartService: vi.fn(),
  copy: vi.fn()
}))

const store = reactive({
  versionLoading: false,
  currentVersion: '0.2.29-q5',
  latestVersion: '0.2.29-q5',
  hasUpdate: false,
  buildType: 'release',
  releaseInfo: { html_url: 'https://github.com/qiuqing005/sub2api-ai-mod/releases/tag/v0.2.29-q5' },
  fetchVersion: mocks.fetchVersion,
  clearVersionCache: mocks.clearVersionCache
})

vi.mock('@/stores', () => ({ useAppStore: () => store, useAuthStore: () => ({ isAdmin: true }) }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
vi.mock('@/api/admin/system', () => ({
  performUpdate: mocks.performUpdate,
  restartService: mocks.restartService,
  getRollbackVersions: mocks.getRollbackVersions,
  rollback: mocks.rollback
}))
vi.mock('@/composables/useClipboard', () => ({
  useClipboard: () => ({ copied: ref(false), copyToClipboard: mocks.copy })
}))

enableAutoUnmount(afterEach)

beforeEach(() => {
  vi.resetAllMocks()
  Object.assign(store, {
    versionLoading: false,
    currentVersion: '0.2.29-q5',
    latestVersion: '0.2.29-q5',
    hasUpdate: false,
    buildType: 'release',
    releaseInfo: { html_url: 'https://github.com/qiuqing005/sub2api-ai-mod/releases/tag/v0.2.29-q5' }
  })
  mocks.fetchVersion.mockResolvedValue({})
  mocks.getRollbackVersions.mockResolvedValue({ versions: [{ version: '0.2.29-q4', published_at: '', html_url: '' }] })
})

async function openBadge() {
  const wrapper = mount(VersionBadge, { global: { stubs: { Icon: true, Transition: true } } })
  await flushPromises()
  await wrapper.get('button').trigger('click')
  return wrapper
}

function button(wrapper: Awaited<ReturnType<typeof openBadge>>, label: string) {
  return wrapper.findAll('button').find(item => item.text().includes(label))!
}

describe('VersionBadge fork releases', () => {
  it.each([
    ['release', false],
    ['release', true],
    ['source', true]
  ])('uses the returned fork release link for %s build, update=%s', async (buildType, hasUpdate) => {
    store.buildType = buildType
    store.hasUpdate = hasUpdate
    const wrapper = await openBadge()
    expect(wrapper.get('a').attributes('href')).toBe(store.releaseInfo.html_url)
    expect(wrapper.text()).toContain('v0.2.29-q5')
    expect(wrapper.text()).toContain('version.officialBaseline: v0.2.29')
  })

  it('offers both fork packages and a local image build while preserving online rollback', async () => {
    const wrapper = await openBadge()
    await button(wrapper, 'version.rollback').trigger('click')
    await flushPromises()
    await button(wrapper, 'v0.2.29-q4').trigger('click')
    const links = wrapper.findAll('a').map(link => link.attributes('href'))
    for (const arch of ['amd64', 'arm64']) {
      expect(links).toContain(`https://github.com/qiuqing005/sub2api-ai-mod/releases/download/v0.2.29-q4/sub2api_0.2.29-q4_linux_${arch}.tar.gz`)
    }
    await button(wrapper, 'version.deployDocker').trigger('click')
    const command = wrapper.get('code').text()
    expect(command).toContain('git clone --branch v0.2.29-q4 --depth 1 https://github.com/qiuqing005/sub2api-ai-mod.git')
    expect(command).toContain('docker build -t sub2api-ai-mod:0.2.29-q4 .')
    expect(command).not.toContain('weishaw/sub2api')
    expect(command).not.toContain('install.sh')
    mocks.rollback.mockResolvedValue({ need_restart: true })
    await button(wrapper, 'version.rollbackConfirm').trigger('click')
    await flushPromises()
    expect(mocks.rollback).toHaveBeenCalledWith('0.2.29-q4')
    expect(wrapper.text()).toContain('version.rollbackComplete')
  })

  it('shows check failures and warnings without claiming the version is current', async () => {
    mocks.fetchVersion.mockResolvedValueOnce(null).mockResolvedValueOnce({ warning: 'release unavailable' }).mockResolvedValueOnce({})
    const wrapper = await openBadge()
    expect(wrapper.text()).toContain('version.checkFailed')
    expect(wrapper.text()).not.toContain('version.upToDate')
    await wrapper.get('button[title="version.refresh"]').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('release unavailable')
    expect(wrapper.text()).not.toContain('version.upToDate')
    await wrapper.get('button[title="version.refresh"]').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('version.upToDate')
  })

  it('reports rollback list errors and retries loading', async () => {
    mocks.getRollbackVersions.mockRejectedValueOnce(new Error('list unavailable'))
      .mockResolvedValueOnce({ versions: [{ version: '0.2.29-q4', published_at: '', html_url: '' }] })
    const wrapper = await openBadge()
    await button(wrapper, 'version.rollback').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('list unavailable')
    await button(wrapper, 'version.retry').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('v0.2.29-q4')
  })

  it('blocks another swap and distinguishes unmanaged restarts after a reload', async () => {
    mocks.fetchVersion.mockResolvedValueOnce({ pending_restart: true, pending_version: '0.2.29-q4' })
    const wrapper = await openBadge()
    expect(wrapper.text()).toContain('version.pendingVersion')
    expect(wrapper.text()).not.toContain('version.upToDate')
    expect(wrapper.get('button[title="version.refresh"]').attributes('disabled')).toBeDefined()
    expect(button(wrapper, 'version.restartNow').attributes('disabled')).toBeDefined()
    await wrapper.get('input[type="checkbox"]').setValue(true)
    expect(button(wrapper, 'version.restartNow').attributes('disabled')).toBeUndefined()
    expect(mocks.restartService).not.toHaveBeenCalled()
  })

  it('keeps the current page if the service still returns its previous version', async () => {
    mocks.fetchVersion.mockResolvedValueOnce({ pending_restart: true, pending_version: '0.2.29-q4' })
    const wrapper = await openBadge()
    vi.useFakeTimers()
    const fetchService = vi.fn((url: string) => Promise.resolve(url.endsWith('/health')
      ? new Response('{"status":"ok"}')
      : new Response('{"data":{"version":"0.2.29-q5"}}')))
    vi.stubGlobal('fetch', fetchService)
    try {
      await wrapper.get('input[type="checkbox"]').setValue(true)
      await button(wrapper, 'version.restartNow').trigger('click')
      await vi.advanceTimersByTimeAsync(14000)
      expect(mocks.restartService).toHaveBeenCalledTimes(1)
      expect(fetchService).toHaveBeenCalledWith(expect.stringContaining('/settings/public?restart='), expect.anything())
      expect(wrapper.text()).toContain('version.restartUnconfirmed')
    } finally {
      vi.unstubAllGlobals()
      vi.useRealTimers()
    }
  })

  it.each([true, false])('requires a new worker for an immediate restore with unchanged version (replaced=%s)', async (replaced) => {
    mocks.fetchVersion.mockResolvedValueOnce({ pending_restart: true, pending_version: store.currentVersion })
    mocks.restartService.mockResolvedValueOnce({ boot_id: 'old' })
    const wrapper = await openBadge()
    vi.useFakeTimers()
    const reload = vi.fn()
    let boot = 'old'
    vi.stubGlobal('window', Object.create(window, {
      location: { value: { origin: window.location.origin, reload } }
    }))
    vi.stubGlobal('fetch', async (url: string) => url.endsWith('/health')
      ? new Response('{"status":"ok"}', { headers: { 'X-Sub2API-Boot-ID': boot } })
      : new Response(JSON.stringify({ data: { version: store.currentVersion } })))
    try {
      await wrapper.get('input[type="checkbox"]').setValue(true)
      await button(wrapper, 'version.restartNow').trigger('click')
      await vi.advanceTimersByTimeAsync(1100)
      expect(reload).not.toHaveBeenCalled()
      boot = replaced ? 'new' : 'old'
      await vi.advanceTimersByTimeAsync(34000)
      expect(reload).toHaveBeenCalledTimes(replaced ? 1 : 0)
      if (!replaced) expect(wrapper.text()).toContain('version.restartUnconfirmed')
    } finally {
      vi.unstubAllGlobals()
      vi.useRealTimers()
    }
  })

  it('does not interpolate an invalid rollback version into a link or command', async () => {
    mocks.getRollbackVersions.mockResolvedValue({ versions: [{ version: '0.2.29;bad', published_at: '', html_url: '' }] })
    const wrapper = await openBadge()
    await button(wrapper, 'version.rollback').trigger('click')
    await flushPromises()
    await button(wrapper, 'v0.2.29;bad').trigger('click')
    expect(wrapper.findAll('a').map(link => link.attributes('href')).join(' ')).not.toContain('0.2.29;bad')
    await button(wrapper, 'version.deployDocker').trigger('click')
    expect(wrapper.get('code').text()).toBe('')
  })

  it('keeps update and rollback errors visible and retryable', async () => {
    store.hasUpdate = true
    mocks.performUpdate.mockRejectedValue(new Error('update failed'))
    const wrapper = await openBadge()
    await button(wrapper, 'version.updateNow').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('update failed')
    expect(button(wrapper, 'version.retry').exists()).toBe(true)
    store.hasUpdate = false
    await wrapper.get('button[title="version.refresh"]').trigger('click')
    await button(wrapper, 'version.rollback').trigger('click')
    await flushPromises()
    await button(wrapper, 'v0.2.29-q4').trigger('click')
    mocks.rollback.mockRejectedValue(new Error('rollback failed'))
    await button(wrapper, 'version.rollbackConfirm').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('rollback failed')
    expect(button(wrapper, 'version.rollbackConfirm').exists()).toBe(true)
  })
})
