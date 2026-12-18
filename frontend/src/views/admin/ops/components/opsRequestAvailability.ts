export interface RequestAvailability {
  selection?: {
    pool: number
    eligible?: number
    filtered?: { reason: string; count: number }[]
    stage?: string
  }
  snapshot?: {
    observed_at: string
    configured: number
    model_supported: number
    rate_limited?: number
    model_rate_limited?: number
    overloaded?: number
    temp_unschedulable?: number
    unknown?: number
    earliest_recovery_at?: string
  }
}

export const cooldownKeys = ['rate_limited', 'model_rate_limited', 'overloaded', 'temp_unschedulable', 'unknown'] as const

const reasons: Record<string, [string, string]> = {
  rate_limited: ['账号限流', 'Account rate limit'],
  model_rate_limited: ['模型限流', 'Model rate limit'],
  overloaded: ['过载', 'Overload'],
  temp_unschedulable: ['临时停调', 'Temporary suspension'],
  unknown: ['恢复时间未知', 'Recovery time unknown'],
  excluded: ['本次已排除', 'Already excluded'],
  ineligible: ['不符合调度条件', 'Ineligible'],
  account_nil: ['缺少账号记录', 'Missing account record'],
  account_model_not_owned: ['未声明该模型', 'Model not claimed'],
  not_schedulable: ['不可调度', 'Unschedulable'],
  platform_mismatch: ['平台不匹配', 'Platform mismatch'],
  model_not_supported: ['不支持该模型', 'Unsupported model'],
  runtime_blocked: ['运行时阻止', 'Runtime block'],
  shadow_parent_unhealthy: ['母账号不可用', 'Parent account unavailable'],
  privacy_not_set: ['未设置隐私选项', 'Privacy setting missing'],
  proxy_stream_quarantined: ['代理流式隔离', 'Proxy stream quarantine'],
  channel_restricted: ['渠道限制', 'Channel restriction'],
  channel_upstream_restricted: ['上游模型受渠道限制', 'Channel upstream restriction'],
  transport_incompatible: ['传输协议不兼容', 'Incompatible transport'],
  capability_mismatch: ['端点能力不匹配', 'Endpoint capability mismatch'],
  compact_unsupported: ['不支持 Compact', 'Compact unsupported'],
  video_read_spark_unsupported: ['Spark 不支持视频读取', 'Video input unsupported by Spark'],
  video_read_bridge_disabled: ['视频读取桥接已关闭', 'Video input bridge disabled'],
  video_read_plugin_routed: ['视频读取由插件处理', 'Video input routed to plugin'],
  image_size_tier_unsupported: ['不支持该图片尺寸', 'Unsupported image size'],
  profit_threshold: ['未达到利润门槛', 'Below margin threshold'],
  profit_invalid_account_rate: ['账号费率无效', 'Invalid account rate'],
  quota_auto_pause: ['额度自动暂停', 'Quota pause'],
  quota_auto_pause_5h: ['5 小时额度暂停', '5-hour quota pause'],
  quota_auto_pause_7d: ['7 天额度暂停', '7-day quota pause'],
  quota_auto_pause_retry_after: ['额度重试等待', 'Quota retry wait'],
  quota_auto_pause_requests: ['请求额度暂停', 'Request quota pause'],
  quota_auto_pause_tokens: ['Token 额度暂停', 'Token quota pause'],
  quota_auto_reset_pending_5h: ['等待 5 小时额度重置', '5-hour reset pending'],
  quota_auto_reset_pending_7d: ['等待 7 天额度重置', '7-day reset pending'],
  quota_auto_reset_credit_check_5h: ['5 小时额度重置核验', '5-hour reset credit check'],
  quota_auto_reset_credit_check_7d: ['7 天额度重置核验', '7-day reset credit check'],
  selection_order_empty: ['没有候选进入排序', 'No ranked candidates'],
  selection_order_exhausted: ['已尝试全部排序候选', 'Ranked candidates exhausted'],
  grok_free_quota_soft_gate: ['Grok 免费额度限制', 'Grok free quota gate'],
  grok_team_model_rate_limit: ['Grok 团队模型限流', 'Grok team model rate limit'],
  grok_model_quota_block: ['Grok 模型额度限制', 'Grok model quota block']
}

export function reasonLabel(key: string, zh: boolean) {
  return Object.prototype.hasOwnProperty.call(reasons, key) ? reasons[key][zh ? 0 : 1] : ''
}
