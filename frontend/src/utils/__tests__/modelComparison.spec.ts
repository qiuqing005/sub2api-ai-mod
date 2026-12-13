import { describe, expect, it } from 'vitest'
import type { ModelPlazaGroup, PlazaModel } from '@/api/modelPlaza'
import type { UserPricingInterval, UserSupportedModelPricing } from '@/api/channels'
import { buildComparison, comparisonCSV } from '../modelComparison'

const standard: UserSupportedModelPricing = {
  billing_mode: 'token', input_price: 2e-6, output_price: 8e-6, cache_read_price: null, cache_write_price: null,
  image_input_price: null, image_output_price: null, per_request_price: null, intervals: []
}
const offer = (comparison_rate: number | undefined, pricing = standard): PlazaModel => ({
  name: 'same', platform: 'test', pricing, official_pricing: null, comparison_rate
})
const group = (id: number, ...models: PlazaModel[]) => ({id, name:`Group ${id}`, models} as ModelPlazaGroup)
const tier = (max_tokens: number | null, input_multiplier: number) => ({
  min_tokens: 0, max_tokens, input_price:null, input_multiplier, output_price:null, cache_read_price:null, cache_write_price:null, per_request_price:null
}) satisfies UserPricingInterval

describe('admin group comparisons', () => {
  it('preserves a genuine free quote, missing data, and separate input and output prices', () => {
    const groups = [group(1,offer(0)),group(2,offer(2)),group(3,offer(undefined))]
    expect(buildComparison(groups,'input_price').map(r=>[r.price,r.delta])).toEqual([[0,0],[4,4],[null,null]])
    expect(buildComparison(groups,'output_price')[1].price).toBe(16)
    expect(buildComparison(groups,'cache_read_price').every(r=>r.price===null && r.delta===null)).toBe(true)
  })
  it('does not rank dissimilar intervals, marginal tiers, or distinct platforms', () => {
    const p = {...standard, intervals:[tier(100000, 3)]}
    const groups = [group(1,offer(1,p)),group(2,offer(2,p)),group(3,{...offer(1,p),long_context_basis:'marginal'}),
      group(4,{...offer(1,p),platform:'other'}),group(5,offer(1,{...p,intervals:[tier(200000,3)]}))]
    const rows = buildComparison(groups,'input_price')
    expect(rows.find(r=>r.groupId===2)).toMatchObject({price:12,delta:6})
    expect(rows.filter(r=>r.groupId>2).every(r=>r.delta===null)).toBe(true)
  })
  it('keeps image and request defaults and tier overrides distinct and makes exports spreadsheet-safe', () => {
    const p: UserSupportedModelPricing = {...standard,billing_mode:'image',per_request_price:2,
      intervals:[{...tier(null,1),tier_label:'4K',per_request_price:5}]}
    const groups = [group(1,offer(.5,p)),group(2,offer(2,p)),group(3,offer(1,{...p,billing_mode:'per_request'}))]
    const rows = buildComparison(groups,'per_request_price')
    expect(rows.filter(r=>r.groupId===2 && r.tier==='4K')[0]).toMatchObject({price:10,delta:7.5})
    expect(rows.filter(r=>r.groupId===3).every(r=>r.delta===null)).toBe(true)
    expect(comparisonCSV([{...rows[0],group:'=fixture'}],'2026-11-19')).toContain(`"'=fixture"`)
  })
})
