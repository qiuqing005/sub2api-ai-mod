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
  browser = await chromium.launch({channel:'chrome',headless:true})
  const page = await browser.newPage({locale:'en-US',viewport:{width:1440,height:900}})
  const user={id:1,role:'admin',email:'local@example.invalid',status:'active'}
  let group={id:36,name:'DeepSeek media fixture',platform:'deepseek',status:'active',subscription_type:'standard',rate_multiplier:2,is_exclusive:false,sort_order:0,
    audio_stt_price_per_hour:null,audio_tts_price_per_million_chars:4,ocr_price_per_1k_pages:2,account_count:1,model_pricing:[],supported_model_scopes:[]}
  let lastSave
  const errors=[]
  page.on('pageerror',e=>errors.push(e.message))
  await page.addInitScript(u=>{
    localStorage.setItem('auth_token','fixture')
    localStorage.setItem('auth_user',JSON.stringify(u))
    localStorage.setItem('admin_guide_1_admin_v4_interactive','true')
  },user)
  await page.route('**/*',r=>{
    const req=r.request(), u=new URL(req.url()), p=u.pathname
    if(u.origin!==origin || /^\/v1(?:beta)?\//.test(p))return r.abort()
    if(!/^\/(?:api|setup)\//.test(p))return r.continue()
    let data={}
    if(p.endsWith('/auth/me'))data=user
    else if(p==='/api/v1/admin/groups')data={items:[group],total:1,page:1,pages:1,page_size:20}
    else if(p==='/api/v1/admin/groups/36' && req.method()==='PUT'){
      lastSave=req.postDataJSON()
      group={...group,...lastSave,audio_tts_price_per_million_chars:lastSave.audio_tts_price_per_million_chars===-1?null:lastSave.audio_tts_price_per_million_chars}
      data=group
    }else if(p.includes('available') || p.includes('/groups/') || p.includes('subscriptions'))data=[]
    return r.fulfill({json:{code:0,data}})
  })
  async function openEdit() {
    await page.goto(origin+'/admin/groups')
    await page.getByRole('button',{name:'Edit',exact:true}).first().click({timeout:10000})
    await page.getByTestId('deepseek-price-ocr').waitFor()
  }
  await openEdit()
  await page.getByTestId('deepseek-price-asr').fill('0')
  await page.getByTestId('deepseek-price-tts').fill('')
  await page.getByTestId('deepseek-price-ocr').fill('1.25')
  await Promise.all([page.waitForResponse(r=>r.request().method()==='PUT' && r.url().endsWith('/groups/36'),{timeout:10000}),page.locator('button[form="edit-group-form"][type="submit"]').click()])
  assert.equal(lastSave.audio_stt_price_per_hour,0)
  assert.equal(lastSave.audio_tts_price_per_million_chars,-1)
  assert.equal(lastSave.ocr_price_per_1k_pages,1.25)
  await openEdit()
  for(const [field,want] of [['asr','0'],['tts',''],['ocr','1.25']])assert.equal(await page.getByTestId('deepseek-price-'+field).inputValue(),want)
  await mkdir('../output/playwright/20261118',{recursive:true})
  for(const width of [1440,375]){
    await page.setViewportSize({width,height:850})
    const form=page.getByTestId('deepseek-price-ocr').locator('xpath=ancestor::fieldset[1]')
    await form.screenshot({animations:'disabled',path:`../output/playwright/20261118/deepseek-prices-${width}.png`})
    const box=await form.boundingBox()
    assert.ok(box.x>=0 && box.x+box.width<=width)
  }
  assert.deepEqual(errors,[])
  console.log('Group settings: edited free/disabled/explicit, saved, reopened; 1440px and 375px passed.')
} finally {await browser?.close();await vite.close()}
