import assert from 'node:assert/strict'
import { mkdir, readFile } from 'node:fs/promises'
import { createRequire } from 'node:module'
import { createServer } from 'vite'

const { chromium } = createRequire(import.meta.url)(process.env.QA_PLAYWRIGHT || 'playwright')
process.env.VITE_DEV_PROXY_TARGET = 'http://127.0.0.1:1'
const vite = await createServer({server:{host:'127.0.0.1',port:0,hmr:false},logLevel:'error'})
let browser
try {
  await vite.listen()
  const origin = `http://127.0.0.1:${vite.httpServer.address().port}`
  browser = await chromium.launch({channel:'chrome',headless:true})
  const user = {id: 5, role:'admin', email:'admin@example.invalid',status:'active'}
  const groups = [1,2].map(i=>({id:i,name:`Group ${i}`,models:[
    {name:'fixture-text',platform:'test',comparison_rate:i-1,pricing:{billing_mode:'token',input_price:3e-6,output_price:12e-6,intervals:[]}},
    {name:'fixture-image',platform:'test',comparison_rate:i,pricing:{billing_mode:'image',per_request_price:.5,intervals:[]}}]}))
  await mkdir('../output/playwright/20261119',{recursive:true})
  for (const width of [1440,375]) {
    const ctx = await browser.newContext({locale:'en-US',viewport:{width,height:900}})
    await ctx.addInitScript(u=>{
      localStorage.setItem('auth_token','fixture')
      localStorage.setItem('auth_user',JSON.stringify(u))
      localStorage.setItem('admin_guide_5_admin_v4_interactive','true')
    },user)
    let deny=false, reads=0, probes=0
    await ctx.route('**/*',r=>{
      const url=new URL(r.request().url()), p=url.pathname
      if (url.origin!==origin || /^\/v1(?:beta)?\//.test(p)) {probes++; return r.abort()}
      if (!/^\/(?:api|setup)\//.test(p)) return r.continue()
      let data={}
      if(p.endsWith('/auth/me')) data=user
      else if(p.endsWith('/model-comparison')){
        assert.equal(r.request().method(),'GET'); reads++
        if(deny)return r.fulfill({status:403,json:{code:403,message:'denied'}})
        data={quoted_at:'2026-11-19T00:00:00Z',groups}
      } else if(/list|announcements|active|available|notices/.test(p))data=[]
      return r.fulfill({json:{code:0,data}})
    })
    const page=await ctx.newPage()
    await page.goto(origin+'/admin/model-comparison', {waitUntil:'domcontentloaded'})
    const rows=page.locator('tbody tr')
    await rows.nth(1).waitFor()
    assert.match(await rows.first().innerText(),/\$0/)
    await page.getByLabel('Price component',{exact:true}).selectOption('output_price')
    assert.match(await rows.nth(1).innerText(),/\$12/)
    await page.getByLabel('Billing',{exact:true}).selectOption('image')
    await page.getByLabel('Group',{exact:true}).selectOption('2')
    assert.equal(await rows.count(),1)
    assert.match(await rows.innerText(),/fixture-image/)
    const [file]=await Promise.all([page.waitForEvent('download'),page.getByRole('button',{name:'Export',exact:true}).click()])
    const csv=await readFile(await file.path(),'utf8')
    assert.match(csv,/fixture-image/);assert.doesNotMatch(csv,/Group 1|fixture-text/)
    assert.equal(csv.split('\r\n').length,2)
    await page.locator('section[aria-labelledby="comparison-title"]').screenshot({path:`../output/playwright/20261119/model-comparison-${width}.png`})
    assert.equal(await page.evaluate(()=>document.documentElement.scrollWidth),width)
    deny=true
    await page.getByRole('button',{name:'Refresh',exact:true}).click()
    await page.getByText(/all-group prices are unavailable/i).waitFor()
    assert.equal(await rows.count(),0)
    assert.equal(reads,2);assert.equal(probes,0)
    await ctx.close()
    console.log(`Passed ${width}px: group default quotes, dimensions, filtered CSV, 403 privacy and read-only network.`)
  }
} finally {await browser?.close(); await vite.close()}
