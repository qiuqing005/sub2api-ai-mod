import { buildAuditSearchIndex, locateAuditMatch } from './auditSearch'
import type { AuditSearchMessage } from './auditSearch'

let messages: AuditSearchMessage[] = []
let index = buildAuditSearchIndex([], '')
self.onmessage = (event: MessageEvent) => {
  const data = event.data
  if (data.messages) messages = data.messages
  if (typeof data.query === 'string') index = buildAuditSearchIndex(messages, data.query)
  self.postMessage({
    id: data.id, total: index.total,
    match: locateAuditMatch(messages, index, data.ordinal ?? 0),
  })
}
