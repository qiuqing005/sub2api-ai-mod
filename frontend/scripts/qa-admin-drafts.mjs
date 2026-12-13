import assert from 'node:assert/strict'
import { createRequire } from 'node:module'
import { preview } from 'vite'
import { verifyCandidate } from './frontend-assets.mjs'

const { chromium } = createRequire(import.meta.url)(process.env.QA_PLAYWRIGHT || 'playwright')
const server = await preview({ configFile: false, build: { outDir: '../backend/internal/web/dist' },
  preview: { host: '127.0.0.1', port: 0 }, logLevel: 'error' })
const origin = `http://127.0.0.1:${server.httpServer.address().port}`
let browser
try {
  const files = await verifyCandidate('../backend/internal/web/dist', origin)
  browser = await chromium.launch({ channel: 'chrome', headless: true })
  const page = await browser.newPage({ viewport: { width: 1440, height: 900 }, locale: 'en-US' })
  page.setDefaultTimeout(15000)
  let uid = 11
  const writes = []
  const user = () => ({ id: uid, role: 'admin', email: `${uid}@example.invalid`, status: 'active' })
  await page.addInitScript(() => {
    const id = Number(sessionStorage.getItem('qa-user') || '11')
    localStorage.setItem('auth_token', 'fixture')
    localStorage.setItem('auth_user', JSON.stringify({ id, role: 'admin', email: `${id}@example.invalid`, status: 'active' }))
    localStorage.setItem(`admin_guide_${id}_admin_v4_interactive`, 'true')
  })
  await page.route('**/*', route => {
    const req = route.request(), url = new URL(req.url())
    if (url.origin !== origin) return route.abort()
    if (!/^\/(?:api|setup)\//.test(url.pathname)) return route.continue()
    if (/^(POST|PUT|PATCH|DELETE)$/.test(req.method()) && /^\/api\/v1\/admin\/(?:accounts|groups)$/.test(url.pathname)) writes.push(url.pathname)
    const data = url.pathname.endsWith('/auth/me') ? user()
      : /\/admin\/(?:accounts|groups)$/.test(url.pathname) ? { items: [], total: 0, page: 1, page_size: 20, pages: 0 }
      : url.pathname.includes('settings') ? {} : []
    return route.fulfill({ json: { code: 0, data } })
  })
  async function open(kind) {
    await page.goto(`${origin}/admin/${kind}s`)
    const button = page.getByRole('button', { name: kind === 'account' ? /^(create account|创建账号|添加账号)$/i : /^(create group|创建分组|添加分组)$/i }).first()
    await button.click()
    const form = page.locator(`#create-${kind}-form`)
    const field = form.locator('input[type=text], input:not([type])').first()
    await field.waitFor({ state: 'visible' })
    return field
  }
  const close = async kind => {
    await page.keyboard.press('Escape')
    await page.locator(`#create-${kind}-form`).waitFor({ state: 'hidden' })
  }
  for (const kind of ['account','group']) {
    for (const [id, expected, update] of [[11,'',`first-${kind}`],[11,`first-${kind}`,null],[22,'',`second-${kind}`],[11,`first-${kind}`,null],[22,`second-${kind}`,null]]) {
      uid = id
      if (page.url().startsWith(origin)) await page.evaluate(id => sessionStorage.setItem('qa-user', String(id)), id)
      const field = await open(kind)
      assert.equal(await field.inputValue(), expected, `${kind} owner ${id}`)
      if (update) await field.fill(update)
      await close(kind)
    }
  }
  assert.deepEqual(writes, [])
  console.log(`Verified ${files} built assets and ten real form opens across two administrator identities; no account/group mutations.`)
} finally {
  await browser?.close()
  await server.close()
}
