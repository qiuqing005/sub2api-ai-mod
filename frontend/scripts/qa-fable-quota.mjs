import assert from 'node:assert/strict'
import { mkdir } from 'node:fs/promises'
import { createRequire } from 'node:module'
import { createServer } from 'vite'

const { chromium } = createRequire(import.meta.url)(process.env.QA_PLAYWRIGHT || 'playwright')
process.env.VITE_DEV_PROXY_TARGET = 'http://127.0.0.1:1'
const server = await createServer({ server: { host: '127.0.0.1', port: 0, hmr: false }, logLevel: 'error' })
let browser
try {
  await server.listen()
  const origin = `http://127.0.0.1:${server.httpServer.address().port}`
  browser = await chromium.launch({ channel: 'chrome', headless: true })
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 }, locale: 'zh-CN' })
  const user = { id: 1, email: 'admin@example.invalid', role: 'admin', status: 'active' }
  await ctx.addInitScript(u => {
    localStorage.setItem('auth_token', 'fixture')
    localStorage.setItem('auth_user', JSON.stringify(u))
    localStorage.setItem('admin_guide_1_admin_v4_interactive', 'true')
  }, user)
  const account = { id: 501, name: 'Fable QA', type: 'oauth', platform: 'anthropic', notes: '',
    groups: [], group_ids: [], credentials: {}, extra: {}, status: 'active', schedulable: true, concurrency: 1, priority: 1 }
  const sample = new Date(Date.now() - 3600000).toISOString()
  const progress = { utilization: 20, resets_at: new Date(Date.now() + 86400000).toISOString(), sampled_at: sample,
    remaining_seconds: 86400, window_stats: { requests: 3, tokens: 1000, cost: 30, user_cost: 60 } }
  const usage = { seven_day_fable: progress, source: 'passive' }
  let activeReads = 0
  await ctx.route('**/*', route => {
    const url = new URL(route.request().url()), path = url.pathname
    if (url.origin !== origin || /^\/v1(?:beta)?\//.test(path)) return route.abort()
    if (!/^\/(?:api|setup)\//.test(path)) return route.continue()
    let data = []
    if (path.endsWith('/auth/me')) data = user
    else if (path.endsWith('/admin/accounts')) data = { items: [account], total: 1, page: 1, page_size: 20, pages: 1 }
    else if (path.endsWith('/usage/batch')) data = { usage: { 501: usage }, errors: {} }
    else if (path.endsWith('/501/usage')) {
      if (url.searchParams.get('source') === 'active') activeReads++
      data = usage
    } else if (path.includes('settings')) data = {}
    return route.fulfill({ json: { code: 0, data } })
  })
  const page = await ctx.newPage()
  await page.goto(`${origin}/admin/accounts`)
  const row = page.getByRole('row').filter({ hasText: 'Fable QA' })
  const amount = row.locator('[data-test="estimated-total-cost"]')
  await amount.filter({ hasText: '150.00' }).waitFor()
  assert.equal(await row.locator('time').getAttribute('datetime'), sample)
  for (const field of [amount, row.locator('time')]) {
    assert.ok(await field.evaluate(el => {
      const rect = el.getBoundingClientRect()
      return el.contains(document.elementFromPoint(rect.right - 1, rect.top + rect.height / 2))
    }), 'Estimate or timestamp covered by the pinned actions column')
  }
  await mkdir('../output/playwright/fable-quota', { recursive: true })
  await row.screenshot({ path: '../output/playwright/fable-quota/valid.png' })
  const query = row.getByRole('button', { name: /^(Query|查询)$/i })
  for (const [name, changes] of [
    ['stale', { sampled_at: new Date(Date.now() - 25 * 3600000).toISOString() }],
    ['legacy', { sampled_at: null }],
    ['zero', { sampled_at: sample, utilization: 0 }],
    ['reset', { utilization: 20, resets_at: new Date(Date.now() - 60000).toISOString() }],
  ]) {
    Object.assign(progress, changes)
    const response = page.waitForResponse(r => new URL(r.url()).pathname.endsWith('/501/usage'))
    await query.click()
    await response
    await amount.filter({ hasText: '—' }).waitFor()
    console.log(`${name}: unavailable`)
  }
  assert.equal(activeReads, 4)
  await row.screenshot({ path: '../output/playwright/fable-quota/expired.png' })
} finally {
  await browser?.close()
  await server.close()
}
