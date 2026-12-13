import assert from 'node:assert/strict'
import { mkdir } from 'node:fs/promises'
import { createRequire } from 'node:module'
import { createServer } from 'vite'

const { chromium } = createRequire(import.meta.url)(process.env.QA_PLAYWRIGHT || 'playwright')
process.env.VITE_DEV_PROXY_TARGET = 'http://127.0.0.1:1'
const vite = await createServer({ server: { host: '127.0.0.1', port: 0, hmr: false }, logLevel: 'error' })
let browser
try {
  await vite.listen()
  const origin = `http://127.0.0.1:${vite.httpServer.address().port}`
  browser = await chromium.launch({ channel: 'chrome', headless: true })
  const user = { id: 1, role: 'admin', email: 'admin@example.invalid', status: 'active' }
  const ctx = await browser.newContext({ locale: 'en-US', viewport: { width: 1440, height: 900 } })
  await ctx.addInitScript(user => {
    localStorage.setItem('auth_token', 'fixture')
    localStorage.setItem('auth_user', JSON.stringify(user))
    localStorage.setItem('admin_guide_1_admin_v4_interactive', 'true')
  }, user)
  let account = { id: 123, name: 'Relay QA', type: 'apikey', platform: 'gemini', group_ids: [], groups: [], notes: '',
    credentials: { base_url: 'https://relay.example.invalid' }, credentials_status: { has_api_key: true },
    extra: {}, schedulable: true, status: 'active', concurrency: 3, priority: 1, rate_multiplier: 1, expires_at: null }
  const now = new Date().toISOString(), before = new Date(Date.now() - 60000).toISOString()
  const rows = [
    { observed_at: now, last_success_at: before, status: 'failed', http_status: 403 },
    { observed_at: before, last_success_at: before, status: 'ok', reading: { key_remaining: 0, quota_per_unit: 10, display_unit: 'USD' } }
  ]
  let reads = 0, probes = 0
  const page = await ctx.newPage()
  await ctx.route('**/*', route => {
    const req = route.request(), url = new URL(req.url()), p = url.pathname
    if (url.origin !== origin || /^\/v1(?:beta)?\//.test(p)) return route.abort()
    if (!/^\/(?:api|setup)\//.test(p)) return route.continue()
    let data = []
    if (p.endsWith('/auth/me')) data = user
    else if (p.endsWith('/admin/accounts')) data = { items: [account], total: 1, page: 1, page_size: 20, pages: 1 }
    else if (p.endsWith('/accounts/123')) {
      if (req.method() === 'PUT') {
        const patch = req.postDataJSON()
        assert.equal(patch.credentials.api_key, undefined)
        account = { ...account, ...patch, load_factor: patch.load_factor || null }
      }
      data = account
    } else if (p.endsWith('/newapi-balance-history')) {
      assert.equal(req.method(), 'GET')
      if (++reads === 1) return route.fulfill({ status: 503, json: { code: 503, message: 'fixture' } })
      data = { items: rows }
    } else if (p.includes('billing-probe') && req.method() === 'POST') probes++
    else if (p.includes('check-mixed-channel-risk')) data = { has_risk: false }
    else if (p.includes('settings')) data = {}
    return route.fulfill({ json: { code: 0, data } })
  })
  const edit = async () => {
    await page.goto(origin + '/admin/accounts', { waitUntil: 'domcontentloaded' })
    await page.getByRole('row').filter({ hasText: 'Relay QA' }).getByRole('button', { name: /^(edit|编辑)$/i }).click()
    return page.locator('#billing-probe-source')
  }
  const save = () => Promise.all([
    page.waitForResponse(r => r.request().method() === 'PUT' && r.url().endsWith('/accounts/123'), {timeout: 9000}),
    page.locator('button[form="edit-account-form"][type="submit"]').click()
  ])
  const select = await edit()
  assert.equal(await select.inputValue(), 'false')
  await select.selectOption({ label: 'New API' })
  await save()
  assert.equal(account.credentials.upstream_billing_kind, 'newapi')
  assert.equal(await (await edit()).inputValue(), 'true')
  assert.equal(reads, 0)
  const details = page.locator('details').filter({ hasText: /Upstream balance history|上游余额历史/ })
  await details.locator('summary').click()
  await details.getByRole('button', { name: /retry|重试/i }).click()
  await details.getByText(/403/).waitFor()
  assert.match(await details.innerText(), /Last successful read|上次成功时间/)
  assert.match(await details.innerText(), /\$0\.00/)
  assert.match(await details.innerText(), /Unknown|未知/)
  await mkdir('../output/playwright/20261119', { recursive: true })
  for (const width of [1440, 375]) {
    await page.setViewportSize({ width, height: 900 })
    await page.waitForFunction(w => innerWidth === w, width)
    await details.scrollIntoViewIfNeeded()
    // Wait for the responsive sidebar transition to settle before measuring overflow.
    await page.waitForFunction(w => document.documentElement.scrollWidth === w, width, { timeout: 2500 }).catch(() => {})
    const layout = await page.evaluate(() => ({
      width: document.documentElement.scrollWidth,
      overflow: Array.from(document.querySelectorAll('body > *')).filter(el => el.scrollWidth > innerWidth)
        .map(el => [el.tagName, el.className, el.scrollWidth]),
      beyond: Array.from(document.querySelectorAll('body *')).filter(el => el.getBoundingClientRect().right > innerWidth && !el.closest('table'))
        .map(el => [el.tagName, el.className?.toString().slice(0, 80), el.getBoundingClientRect().right]).slice(0, 12)
    }))
    assert.equal(layout.width, width, JSON.stringify(layout))
    await details.screenshot({ path: `../output/playwright/20261119/newapi-balance-${width}.png` })
  }
  await select.selectOption({ label: 'Sub2API' })
  await save()
  assert.equal(account.credentials.upstream_billing_kind, undefined)
  await page.setViewportSize({ width: 1440, height: 900 })
  assert.equal(await (await edit()).inputValue(), 'false')
  assert.equal(await details.count(), 0)
  assert.equal(probes, 0)
  assert.equal(reads, 2)
  console.log('New API save/reopen/revert, local history/retry/403/zero/unknown, desktop/mobile and no POST probe passed.')
} finally {
  await browser?.close()
  await vite.close()
}
