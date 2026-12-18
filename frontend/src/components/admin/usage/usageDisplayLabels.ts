import { useI18n } from 'vue-i18n'

const names: Record<string, [string, string]> = {
  settings: ['显示参数', 'Display settings'], usage: ['用量列表', 'Usage'], error: ['错误列表', 'Errors'],
  summary: ['顶部概览', 'Overview'], report: ['诊断报告', 'Report'], reportSettings: ['报告显示参数', 'Report settings'],
  daily: ['日常查看', 'Daily'], performance: ['性能排查', 'Performance'], billingCheck: ['计费核对', 'Billing'],
  search: ['搜索参数', 'Search fields'], none: ['没有匹配的参数', 'No matching fields'],
  order: ['显示顺序', 'Order'], choose: ['选择参数', 'Fields'], reset: ['恢复默认', 'Reset'],
  cancel: ['取消', 'Cancel'], apply: ['应用', 'Apply'], required: ['至少选一项', 'Select at least one field'],
  up: ['上移', 'Move up'], down: ['下移', 'Move down'], close: ['关闭', 'Close'], back: ['返回', 'Back'], sort: ['排序', 'Sort'],
  prev: ['上一条', 'Previous'], next: ['下一条', 'Next'], inspect: ['请求诊断', 'Inspect request'],
  local: ['已应用到当前页面，浏览器未允许存储', 'Applied for this page only. Storage unavailable.'],
  basic: ['请求与路由', 'Request and routing'], errors: ['错误信息', 'Error details'],
  latency: ['延迟', 'Latency'], perf: ['分段耗时与重试', 'Stages and retries'], bill: ['用量与结算', 'Usage and billing'],
  optimization: ['传输与优化', 'Transport and optimization'], stats: ['筛选结果', 'Filtered totals'],
  resources: ['资源快照', 'Resources'], focus: ['关键指标', 'Key metrics'], timing: ['耗时分解', 'Timing'],
  transport: ['传输与优化', 'Transport and optimization'], cache: ['缓存诊断', 'Cache diagnostics'],
  attempts: ['重试明细', 'Retry details'], payment: ['用量与结算', 'Usage and billing'], request: ['请求信息', 'Request details'],
  at: ['时间', 'Time'], user: ['用户', 'User'], username: ['用户名', 'Username'], keyName: ['API 密钥名称', 'API key name'],
  account: ['账号', 'Account'], model: ['模型', 'Model'], effort: ['思考强度', 'Reasoning effort'], endpoint: ['端点', 'Endpoint'],
  group: ['分组', 'Group'], type: ['请求类型', 'Request type'], billing: ['计费模式', 'Billing mode'],
  id: ['请求 ID', 'Request ID'], upstream: ['上游请求 ID', 'Upstream ID'], gateway: ['平台', 'Platform'],
  agent: ['客户端', 'Client'], ip: ['来源 IP', 'Client IP'], status: ['状态码', 'Status'], category: ['错误类别', 'Category'],
  reason: ['错误信息', 'Message'], routeGateway: ['路由网关', 'Route gateway'],
  first: ['首字', 'TTFT'], total: ['总耗时', 'Total'], speed: ['输出 TPS', 'Output TPS'], rate: ['缓存命中率', 'Cache hit rate'],
  tokens: ['总 Token', 'Total tokens'], inTokens: ['输入总量（含缓存）', 'Input incl. cache'], uncached: ['普通输入', 'Uncached input'],
  output: ['输出 Token', 'Output tokens'], cacheTokens: ['缓存读取', 'Cache read'], cacheWrite: ['缓存创建', 'Cache write'],
  cost: ['实际费用', 'Actual cost'], accountCost: ['账号成本', 'Account cost'], standardCost: ['标准费用', 'Standard cost'],
  retry: ['重试', 'Retries'], retryTime: ['重试耗时', 'Retry time'], drain: ['断连续跑', 'After disconnect'], settled: ['结算状态', 'Settlement'],
  requests: ['总请求数', 'Requests'], tokenSum: ['总 Token', 'Total tokens'], hit: ['缓存命中率', 'Cache hit rate'],
  spend: ['实际总费用', 'Actual cost'], avg: ['平均耗时', 'Avg duration'], p50: ['首字 P50', 'TTFT P50'],
  cpu: ['CPU 使用率', 'CPU'], memory: ['内存使用率', 'Memory'], ops: ['运维快照', 'Ops snapshot'], stale: ['已过期', 'Stale'],
  host: ['宿主机', 'Host'], container: ['容器', 'Container'], missing: ['未采集', 'Unavailable'],
  raw: ['原始包体', 'Original bytes'], wire: ['传输包体', 'Wire bytes'], saved: ['节省比例', 'Savings'],
  encoding: ['压缩方式', 'Encoding'], seg: ['分段转发', 'Segmented'], rust: ['Rust 入口扫描', 'Rust ingress scan'],
  upload: ['收包', 'Upload'], clientUpload: ['客户端上传', 'Client upload'], parse: ['网关解析', 'Parsing'],
  queue: ['等待调度', 'Queue'], compress: ['请求压缩', 'Compression'], connect: ['上游连接', 'Connect'], wait: ['上游等待', 'Wait'],
  major: ['主要延迟来源', 'Main delay'], net: ['DNS / TCP / TLS', 'DNS / TCP / TLS'], outputTime: ['输出耗时', 'Output time'],
  trend: ['多轮命中率', 'Hit rate trend'], delta: ['变化提示', 'Change'], route: ['切换原因', 'Switch reason'],
  detail: ['异常说明', 'Error details'], pageSort: ['本页排序', 'Sort this page'], asc: ['升序', 'Ascending'], desc: ['降序', 'Descending'],
  key: ['密钥', 'Key'], in: ['入', 'In'], out: ['出', 'Out'], read: ['读', 'Read'], write: ['写', 'Write'], standard: ['标准', 'Standard'],
}

export function useDisplayLabels() {
  const { locale } = useI18n()
  return (key: string) => names[key]?.[locale.value.startsWith('zh') ? 0 : 1] ?? key
}
