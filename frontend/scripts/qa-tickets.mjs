import assert from 'node:assert/strict'
import { mkdir } from 'node:fs/promises'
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
  const out = '../output/playwright/20261118'
  await mkdir(out,{recursive:true})
  for (const [role,width] of [['user',375],['admin',1440]]) {
    const ctx = await browser.newContext({viewport:{width,height:900},locale:'en-US'})
    const user = {id:7,role,email:'fixture@example.invalid',status:'active'}
    const base = role === 'admin' ? '/admin/tickets' : '/tickets'
    const calls=[], errors=[]
    const row={id:42,user_id:7,subject:'Delivery question',contact:'',category:'billing',priority:'normal',status:'open',
      unread_count:1,last_message_id:3,last_message_at:'2026-11-18T02:00:00Z',created_at:'2026-11-18T02:00:00Z'}
    await ctx.addInitScript(u=>{
      localStorage.setItem('auth_token','local-fixture')
      localStorage.setItem('auth_user',JSON.stringify(u))
      localStorage.setItem(`${u.role}_guide_${u.id}_${u.role}_v4_interactive`,'true')
    },user)
    await ctx.route('**/*', r=>{
      const u=new URL(r.request().url()), p=u.pathname
      if(u.origin!==origin || /^\/v1(?:beta)?\//.test(p))return r.abort()
      if(!/^\/(?:api|setup)\//.test(p))return r.continue()
      calls.push(p)
      let data={}
      if(p.endsWith('/auth/me'))data=user
      else if(p.endsWith('/tickets/stats'))data={total:1,open:1,in_progress:0,waiting_user:0,resolved:0,closed:0,unread:1,can_create:true}
      else if(p.endsWith('/tickets'))data={items:[row],total:1,page:1,page_size:20,pages:1}
      else if(p.endsWith('/tickets/42'))data={ticket:row,has_more:false,messages:[{id:3,author_role:'user',kind:'reply',content:'Request ref 42',created_at:row.created_at}]}
      else if(/keys|available|active|custom-menu|subscriptions/.test(p))data=[]
      else if(/announcements|users/.test(p))data={items:[],total:0}
      return r.fulfill({json:{code:0,data}})
    })
    try {
      const page=await ctx.newPage()
      page.on('pageerror', e=>errors.push(e.message))
      await page.goto(origin+base)
      await page.getByRole('button').filter({hasText:row.subject}).click()
      await page.getByText('Request ref 42',{exact:true}).waitFor()
      await page.waitForURL(u=>u.pathname===`${base}/42`)
      assert.equal(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),true)
      assert.ok(await page.locator('.tickets-page').evaluate(el=>getComputedStyle(el).getPropertyValue('--signal-surface').trim()))
      await page.screenshot({path:`${out}/tickets-${role}.png`,animations:'disabled'})
      await page.reload()
      await page.getByText('Request ref 42',{exact:true}).waitFor()
      assert.ok(calls.includes(`/api/v1${base}/42`))
      if(role==='user')assert.ok(!calls.some(p=>p.includes('/admin/tickets')))
      assert.deepEqual(errors,[])
      console.log(`${role} ${width}px: open, deep link reload, viewport, role passed`)
    } finally {await ctx.close()}
  }
} finally {await browser?.close();await vite.close()}
