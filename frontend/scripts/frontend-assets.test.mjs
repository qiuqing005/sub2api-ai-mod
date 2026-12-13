import assert from 'node:assert/strict'
import { createServer } from 'node:http'
import { mkdtemp, mkdir, readFile, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { test } from 'node:test'
import { buildManifest, verifyCandidate } from './frontend-assets.mjs'

test('matches the locally built site, rejecting stale HTML, altered lazy chunks and false 200s', async t => {
  const dir = await mkdtemp(path.join(process.env.TMPDIR || tmpdir(), 'sub2api-assets-'))
  t.after(() => rm(dir, { recursive: true, force: true }))
  await mkdir(path.join(dir, 'assets'))
  const html = '<script src="/assets/main.js"></script>'
  for (const [name, data] of Object.entries({ 'index.html': html, 'assets/main.js': 'main', 'assets/lazy.js': 'lazy', 'assets/font.woff': 'font' })) {
    await writeFile(path.join(dir, name), data)
  }
  const manifest = await buildManifest(dir)
  assert.deepEqual(await buildManifest(dir), manifest)
  let mode = 'good'
  const server = createServer(async (req, res) => {
    const p = req.url.slice(1)
    if (!p || p === 'login') return res.end(mode === 'old' || (mode === 'old-login' && p === 'login') ? html.replace('main', 'old') : `<meta nonce="123">${html}`)
    if (p === 'assets/lazy.js' && mode === 'wrong') return res.end('nope')
    if (p === 'assets/font.woff' && mode === 'fallback') return res.end(html)
    if (p === 'frontend-build.json' && mode === 'manifest') return res.end('{}')
    res.end(await readFile(path.join(dir, p)))
  })
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
  t.after(() => new Promise(resolve => { server.close(resolve); server.closeAllConnections() }))
  const origin = `http://127.0.0.1:${server.address().port}`
  assert.equal(await verifyCandidate(dir, origin), 4)
  for (mode of ['old', 'old-login', 'wrong', 'fallback', 'manifest']) await assert.rejects(verifyCandidate(dir, origin))
  await writeFile(path.join(dir, 'index.html'), `${html}<link href="/assets/missing.css" rel="stylesheet">`)
  await assert.rejects(buildManifest(dir), /entry references absent asset/)
})
