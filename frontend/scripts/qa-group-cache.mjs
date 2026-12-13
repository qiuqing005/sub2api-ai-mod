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
  const origin=`http://127.0.0.1:${vite.httpServer.address().port}`
  browser=await chromium.launch({channel:'chrome',headless:true})
  await mkdir('../output/playwright/20261119',{recursive:true})
  for(const width of [1440,375]){
    const zh=width===375
    const ctx=await browser.newContext({locale:zh?'zh-CN':'en-US',viewport:{width,height:900},reducedMotion:'reduce'})
    const user={id:3,role:'admin',email:'fixture@example.invalid',status:'active'}
    const key={id:7,user_id:3,group_id:9,name:'Test key',status:'active'}, secret='local-test-only-secret'
    await ctx.addInitScript(({user,zh})=>{
      localStorage.setItem('auth_token','fake-panel-session')
      localStorage.setItem('auth_user',JSON.stringify(user))
      localStorage.setItem('admin_guide_3_admin_v4_interactive','true')
      localStorage.setItem('sub2api_locale',zh?'zh':'en')
    },{user,zh})
    let started=false, posts=0, detailReads=0, billReads=0
    const events=[],unexpected=[]
    await ctx.route('**/*',async r=>{
      const req=r.request(),url=new URL(req.url()),p=url.pathname
      if(url.origin!==origin){unexpected.push(url.origin);return r.abort()}
      if(/^\/v1(?:beta)?\//.test(p)){
        assert.equal(p,'/v1/responses');assert(started);assert.equal(req.method(),'POST')
        assert.equal(req.headers().authorization,'Bearer '+secret);assert(!req.headers().cookie)
        posts++;events.push(req.postDataJSON())
        const frame=e=>`data: ${JSON.stringify(e)}\n\n`
        return r.fulfill({contentType:'text/event-stream',headers:{'X-Client-Request-ID':`cache-${posts}`},
          body:frame({type:'response.output_text.delta',delta:'CACHE_OK'})+frame({type:'response.completed',response:{
            status:'completed',model:'fixture-model',usage:{input_tokens:1000,output_tokens:2,input_tokens_details:{cached_tokens:posts===1?0:800,cache_write_tokens:0}}}})})
      }
      if(!/^\/(?:api|setup)\//.test(p))return r.continue()
      let data={}
      if(p.endsWith('/auth/me'))data=user
      else if(p.endsWith('/admin/groups/all'))data=[{id:9,name:'Cache QA',platform:'openai'}]
      else if(p.endsWith('/model-allowlist-candidates'))data={models:['fixture-model']}
      else if(p.endsWith('/keys') && url.searchParams.get('view')==='choices'){
        assert.equal(url.searchParams.get('group_id'),'9');data={items:[key],pages:1,total:1}
      }else if(p.endsWith('/keys/7')){assert(started);detailReads++;data={...key,key:secret,quota:0,expires_at:null}}
      else if(p.endsWith('/admin/usage')){
        assert.equal(req.method(),'GET');billReads++
        const id=url.searchParams.get('request_id')
        assert.match(id,/^client:cache-[123]$/)
        assert.equal(url.searchParams.get('api_key_id'),'7');assert.equal(url.searchParams.get('user_id'),'3')
        data={items:[{id:1,request_id:id,user_id:3,api_key_id:7,group_id:9,account_id:11,
          model:'fixture-model',input_tokens:200,output_tokens:2,cache_read_tokens:800,cache_creation_tokens:0,
          first_token_ms:43,duration_ms:100,total_cost:.015,actual_cost:.012,rate_multiplier:.8}],pages:1,total:1}
      }else if(/notices|active|subscriptions|available|announcements/.test(p))data=[]
      return r.fulfill({json:{code:0,data}})
    })
    const page=await ctx.newPage()
    await page.goto(origin+'/admin/group-cache-tests',{waitUntil:'domcontentloaded'})
    await page.getByTestId('cache-group').selectOption('9')
    await page.waitForFunction(()=>document.querySelector('[data-testid=cache-key]')?.value==='7')
    await page.getByTestId('cache-model').fill('fixture-model')
    assert.deepEqual([posts,detailReads,billReads],[0,0,0])
    started=true
    await page.getByTestId('cache-start').click()
    await page.waitForFunction(()=>document.querySelector('[data-testid=cache-stop]')===null)
    await page.getByRole('button',{name:zh?'首轮':'Baseline',exact:true}).click()
    const detail=page.getByTestId('cache-detail')
    await detail.getByText('client:cache-1',{exact:true}).waitFor()
    assert.match(await detail.innerText(),/43 ms/)
    assert.match(await detail.innerText(),/\$0\.012000/)
    assert.deepEqual([posts,detailReads,billReads],[3,1,3])
    assert(events.every(x=>x.model==='fixture-model'))
    const stored=await page.evaluate(()=>localStorage.getItem('sub2api-group-cache-tests:v1:3'))
    assert(stored);assert(!stored.includes(secret));assert(!stored.includes('Reference 1:'))
    await detail.screenshot({path:`../output/playwright/20261119/cache-detail-${width}.png`})
    assert.equal(await page.evaluate(()=>document.documentElement.scrollWidth),width)
    await page.reload({waitUntil:'domcontentloaded'})
    await page.getByTestId('cache-group').waitFor()
    assert.deepEqual([posts,detailReads,billReads],[3,1,3])
    assert.deepEqual(unexpected,[])
    await ctx.close()
    console.log(`${width}px: three explicitly started intercepted streams, three matching bills, no key in history or automatic replay.`)
  }
}finally {await browser?.close();await vite.close()}
