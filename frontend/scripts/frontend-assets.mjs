import { createHash } from 'node:crypto'
import { readdir, readFile, writeFile } from 'node:fs/promises'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const manifestName = 'frontend-build.json'
const sha = (buf) => createHash('sha256').update(buf).digest('hex')
const check = (ok, why) => { if (!ok) throw new Error(why) }
const assetRefs = html => [...html.matchAll(/\b(?:src|href)\s*=\s*["'](\/?assets\/[^"']+)["']/g)].map(m => m[1]).sort()

function verifyEntryFiles(html, files) {
  const expected = assetRefs(html)
  const paths = new Set(files.map(f => f.path))
  check(expected.some(ref => ref.endsWith('.js')), 'no entry script')
  for (const ref of expected) {
    check(paths.has(ref.replace(/^\//, '')), `entry references absent asset: ${ref}`)
  }
  return expected
}

export async function buildManifest(dir) {
  const files = []
  async function walk(prefix) {
    for (const entry of await readdir(path.join(dir, prefix), { withFileTypes: true })) {
      const name = path.posix.join(prefix, entry.name)
      if (name === manifestName) continue
      if (entry.isDirectory()) await walk(name)
      else {
        check(entry.isFile(), `unexpected non-regular entry: ${name}`)
        const data = await readFile(path.join(dir, name))
        files.push({ path: name, size: data.length, sha256: sha(data) })
      }
    }
  }
  await walk('')
  check(files.some(f => f.path === 'index.html') && files.some(f => /^assets\/.*\.js$/.test(f.path)), 'missing HTML or bundled JS')
  verifyEntryFiles(await readFile(path.join(dir, 'index.html'), 'utf8'), files)
  files.sort((a, b) => a.path < b.path ? -1 : a.path > b.path ? 1 : 0)
  const manifest = { schema: 1, product: 'sub2api-frontend', entry: 'index.html', files }
  await writeFile(path.join(dir, manifestName), JSON.stringify(manifest) + '\n')
  return manifest
}

export async function verifyCandidate(dir, base) {
  const origin = new URL(base)
  check(['http:', 'https:'].includes(origin.protocol) && origin.pathname === '/' && !origin.search && !origin.hash && !origin.username && !origin.password, 'expected a bare candidate origin')
  const get = async (p) => {
    const response = await fetch(new URL('/' + p.split('/').map(encodeURIComponent).join('/'), origin), {
      redirect: 'error', signal: AbortSignal.timeout(15000), headers: { 'Cache-Control': 'no-cache' }
    })
    check(response.status === 200, `${p}: HTTP ${response.status}`)
    return Buffer.from(await response.arrayBuffer())
  }
  const local = await readFile(path.join(dir, manifestName))
  check((await get(manifestName)).equals(local), 'candidate manifest differs from local build')
  const manifest = JSON.parse(local)
  check(manifest.product === 'sub2api-frontend' && manifest.schema === 1 && manifest.entry === 'index.html', 'unrecognized manifest')
  const htmlEntry = manifest.files.find(f => f.path === manifest.entry)
  const localHtml = await readFile(path.join(dir, manifest.entry))
  check(htmlEntry && sha(localHtml) === htmlEntry.sha256, 'invalid local entry')
  const expected = verifyEntryFiles(localHtml.toString(), manifest.files)
  for (const page of ['', 'login']) {
    const actual = assetRefs((await get(page)).toString())
    check(JSON.stringify(expected) === JSON.stringify(actual), `/${page}: served HTML references different assets`)
  }
  for (const f of manifest.files) {
    if (f.path === manifest.entry) continue // Public settings and CSP nonces change the served HTML.
    check(f.path.split('/').every(s => s && s !== '.' && s !== '..'), 'invalid asset path')
    const content = await get(f.path)
    check(content.length === f.size && sha(content) === f.sha256, `candidate asset mismatch: ${f.path}`)
  }
  return manifest.files.length
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  const [mode, dir, base] = process.argv.slice(2)
  if (mode === 'build' && dir && !base) console.log(`Manifest: ${(await buildManifest(dir)).files.length} files`)
  else if (mode === 'verify' && dir && base) console.log(`Verified: ${await verifyCandidate(dir, base)} files`)
  else throw new Error('usage: frontend-assets.mjs build DIST | verify DIST ORIGIN')
}
