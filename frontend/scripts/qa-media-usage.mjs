import assert from 'node:assert/strict'
import { mkdir } from 'node:fs/promises'
import { createRequire } from 'node:module'
import { createServer } from 'vite'

const {chromium} = createRequire(import.meta.url)(process.env.QA_PLAYWRIGHT || 'playwright')
process.env.VITE_DEV_PROXY_TARGET = 'http://127.0.0.1:1'
const vite = await createServer({server:{host:'127.0.0.1',port:0,hmr:false},logLevel:'error'})
let browser
try {
  await vite.listen()
  const origin=`http://127.0.0.1:${vite.httpServer.address().port}`
  browser=await chromium.launch({channel:'chrome',headless:true})
  await mkdir('../output/playwright/20261119',{recursive:true})
  for(const role of ['admin','user']){
    const width=role==='admin'?1440:375
    const ctx=await browser.newContext({locale:'en-US',viewport:{width,height:900}})
    const user={id:5,role,email:'fixture@example.invalid',status:'active'}
    const empty={items:[],page:1,page_size:20,total:0,pages:1}
    const row={id:11,request_id:'fixture-ocr',model:'deepseek-tools-ocr',billing_mode:'per_request',image_count:0,
      input_tokens:0,output_tokens:0,actual_cost:0,total_cost:0.05,rate_multiplier:1,
      request_type:'sync',created_at:new Date().toISOString(),media_delivered_units:0,media_provider_units:5}
    const rows=[row,{...row,id:12,request_id:'fixture-legacy',model:'deepseek-tools-asr',media_delivered_units:null,media_provider_units:null}]
    await ctx.addInitScript(u=>{
      localStorage.setItem('auth_token','fixture'); localStorage.setItem('auth_user',JSON.stringify(u))
      localStorage.setItem(`${u.role}_guide_${u.id}_${u.role}_v4_interactive`,'true')
    },user)
    await ctx.route('**/*',route=>{
      const u=new URL(route.request().url()),p=u.pathname
      if(u.origin!==origin || /^\/v1(?:beta)?\//.test(p))return route.abort()
      if(!/^\/(?:api|setup)\//.test(p))return route.continue()
      let data={}
      if(p.endsWith('/auth/me'))data=user
      else if(p.endsWith('/usage'))data={...empty,items:rows,total:rows.length}
      else if(/\/(keys|groups|accounts|announcements)$/.test(p))data=empty
      else if(/available|active|items|models|notices|custom-menu|subscriptions/.test(p))data=[]
      else if(p.endsWith('snapshot-v2'))data={stats:{},trend:[],models:[],groups:[]}
      return route.fulfill({json:{code:0,data}})
    })
    const page=await ctx.newPage()
    const errors=[]
    page.on('pageerror',e=>errors.push(e.message))
    await page.goto(origin+(role==='admin'?'/admin/usage':'/usage'))
    const cell=page.getByText('Delivered: 0 pages',{exact:true}).first()
    await cell.waitFor({timeout:30000})
    await page.getByText('Delivered: Not recorded',{exact:true}).first().waitFor()
    assert.equal(await page.getByText('Upstream: 5 pages',{exact:true}).count() > 0,role==='admin')
    await cell.locator('..').screenshot({path:`../output/playwright/20261119/media-usage-${role}-${width}.png`})
    assert.deepEqual(errors,[])
    await ctx.close()
    console.log(`${role}: verified delivered zero, missing units and visibility of provider units`)
  }
} finally {await browser?.close();await vite.close()}
