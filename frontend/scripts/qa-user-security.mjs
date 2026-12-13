import assert from 'node:assert/strict'
import { mkdir } from 'node:fs/promises'
import { createRequire } from 'node:module'
import { createServer } from 'vite'

const { chromium } = createRequire(import.meta.url)(process.env.QA_PLAYWRIGHT || 'playwright')
process.env.VITE_DEV_PROXY_TARGET = 'http://127.0.0.1:1'
const vite = await createServer({ server: {host:'127.0.0.1',port:0,hmr:false}, logLevel:'error' })
let browser
try {
  await vite.listen()
  const origin = `http://127.0.0.1:${vite.httpServer.address().port}`
  browser = await chromium.launch({channel:'chrome',headless:true})
  const user = {id:7,role:'user',email:'user@example.invalid',status:'active'}
  await mkdir('../output/playwright/20261119',{recursive:true})
  for (const width of [375,1440]) {
    const zh = width === 375
    const ctx = await browser.newContext({locale:zh?'zh-CN':'en-US',viewport:{width,height:900}, reducedMotion:'reduce'})
    await ctx.addInitScript(({user,zh})=>{
      localStorage.setItem('auth_token','fixture')
      localStorage.setItem('auth_user',JSON.stringify(user))
      localStorage.setItem('sub2api_locale',zh?'zh':'en')
      localStorage.setItem('user_guide_7_user_v4_interactive','true')
    },{user,zh})
    const reads=[],unexpected=[]
    let fail=false
    const cursor='2026-11-01T14:00:00Z~10'
    await ctx.route('**/*', route=>{
      const req=route.request(),url=new URL(req.url()),p=url.pathname
      if(url.origin!==origin || /^\/v1(?:beta)?\//.test(p)){unexpected.push(p);return route.abort()}
      if(!/^\/(?:api|setup)\//.test(p))return route.continue()
      let data={}
      if(p.endsWith('/auth/me'))data=user
      else if(p.endsWith('/user/security-history')){
        assert.equal(req.method(),'GET');assert.equal(url.searchParams.has('user_id'),false)
        const kind=url.searchParams.get('kind'), before=url.searchParams.get('before')
        reads.push([kind,before])
        if(fail)return route.fulfill({status:503,json:{code:503,message:'fixture'}})
        if(kind==='account')data={account_status:'active',items:[{type:'account_restriction',reason:'account_status_change',
          occurred_at:null,released_at:'2026-11-15T10:15:00Z'}]}
        else data={account_status:'active',next_cursor:before?undefined:cursor,items:[{type:before?'observed':'request_blocked',
          reason:before?'upstream_policy':'site_policy',occurred_at:'2026-11-01T14:00:00Z',released_at:null}]}
      } else if(p.includes('/admin/') || req.method()!=='GET')unexpected.push(req.method()+' '+p)
      else if(/tickets\/stats/.test(p))data={unread:0}
      else if(/announcements|subscriptions|list|available|notices/.test(p))data=[]
      return route.fulfill({json:{code:0,data}})
    })
    const page=await ctx.newPage(), errors=[]
    page.on('pageerror',err=>errors.push(err.message))
    await page.goto(origin+'/security',{waitUntil:'domcontentloaded'})
    const panel=page.locator('[aria-labelledby="security-heading"]')
    await panel.getByText(zh?'请求被拦截':'Request blocked',{exact:true}).waitFor()
    await panel.getByRole('button',{name:zh?'更早记录':'Older records'}).click()
    await panel.getByText(zh?'仅记录':'Recorded only',{exact:true}).waitFor()
    await panel.getByRole('button',{name:zh?'更新记录':'Newer records'}).click()
    await panel.getByText(zh?'请求被拦截':'Request blocked',{exact:true}).waitFor()
    await panel.getByRole('button',{name:zh?'账号限制记录':'Account restrictions'}).click()
    await panel.getByText(zh?'未记录开始时间':'Start time not recorded',{exact:true}).waitFor()
    assert.equal(await panel.locator('time').getAttribute('datetime'),'2026-11-15T10:15:00Z')
    assert.equal(await page.evaluate(()=>document.documentElement.scrollWidth),width)
    await panel.screenshot({path:`../output/playwright/20261119/security-history-${width}.png`})
    fail=true
    await panel.getByRole('button',{name:zh?'刷新':'Refresh',exact:true}).click()
    await panel.getByRole('alert').waitFor()
    assert.equal(await panel.getByTestId('account-security-status').innerText(),zh?'未知':'Unknown')
    assert.equal(await panel.locator('time').count(),0)
    fail=false
    await panel.getByRole('button',{name:zh?'重试':'Retry',exact:true}).click()
    await panel.locator('time').waitFor()
    assert.deepEqual(reads,[['requests',null],['requests',cursor],['requests',null],['account',null],['account',null],['account',null]])
    assert.deepEqual(unexpected,[]);assert.deepEqual(errors,[])
    await ctx.close()
    console.log(`${width}px: paging, release time with unknown start, failure/retry, scoped reads and responsive layout passed.`)
  }
} finally {await browser?.close();await vite.close()}
