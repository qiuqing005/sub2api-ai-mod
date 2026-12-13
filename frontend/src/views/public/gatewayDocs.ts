type Section = { title: string; text: string }
export type GatewayArticle = { id: string; title: string; lead: string; sections: Section[]; endpoint?: string; example?: string }

export function gatewayArticles(zh: boolean, origin: string): GatewayArticle[] {
  const localized = (cn: string, en: string) => zh ? cn : en
  const request = (path: string, headers: string[], body: object) => [
    `curl --request POST '${origin}${path}'`,
    ...headers.map(h => `  --header "${h}"`),
    `  --header 'Content-Type: application/json'`,
    `  --data '${JSON.stringify(body, null, 2)}'`
  ].join(' \\\n')
  const credentials = (header: string): Section => ({
    title: localized('认证与模型', 'Credentials and model'),
    text: localized(`将本站 Key 放入环境变量 API_KEY，通过 ${header} 发送。在示例中将 YOUR_MODEL_ID 替换为该 Key 分组支持的模型 ID。`,
      `Set API_KEY in your environment to a key issued by this site. Send it in ${header}. Replace YOUR_MODEL_ID with a model ID available to that key's group.`)
  })
  return [
    {
      id: 'responses', title: 'Responses', endpoint: '/v1/responses',
      lead: localized('发送输入，读取响应中的输出项。', 'Send an input and read the output items in the response.'),
      sections: [credentials('Authorization: Bearer'), { title: localized('读取文本', 'Read the text'), text: localized('在 output 中找到 message 项，再读取 content 中的 output_text。流式请求设置 stream: true，逐个消费 SSE 事件并检查最终状态。', 'Find a message in output, then read output_text from its content. For streaming, set stream to true, consume SSE events and check the terminal status.') }],
      example: request('/v1/responses', ['Authorization: Bearer $API_KEY'], { model: 'YOUR_MODEL_ID', input: 'Hello' })
    },
    {
      id: 'messages', title: 'Messages', endpoint: '/v1/messages',
      lead: localized('以消息列表传入对话，为这次回复指定输出上限。', 'Send a list of messages and set an output budget for the reply.'),
      sections: [credentials('x-api-key'), { title: localized('读取内容块', 'Read content blocks'), text: localized('依次读取 content 数组。text 块是回复文本；工具块不是文本。stop_reason 为 max_tokens 时表示达到了输出上限。', 'Read the content array in order. Text blocks contain the answer; tool blocks are not text. A max_tokens stop reason means the output budget was reached.') }],
      example: request('/v1/messages', ['x-api-key: $API_KEY', 'anthropic-version: 2023-06-01'], { model: 'YOUR_MODEL_ID', max_tokens: 256, messages: [{ role: 'user', content: 'Hello' }] })
    },
    {
      id: 'gemini', title: 'Gemini', endpoint: '/v1beta/models/{model}:generateContent',
      lead: localized('模型 ID 位于路径中，输入文本位于 contents[].parts[]。', 'The model ID belongs in the path; input text goes in contents[].parts[].'),
      sections: [credentials('x-goog-api-key'), { title: localized('读取候选回复', 'Read candidates'), text: localized('从 candidates[].content.parts[] 读取文本。没有文本时检查 finishReason 和 promptFeedback，不要把所有空结果当作网络错误。', 'Read text from candidates[].content.parts[]. When no text is present, inspect finishReason and promptFeedback before treating the response as a network error.') }],
      example: request('/v1beta/models/YOUR_MODEL_ID:generateContent', ['x-goog-api-key: $API_KEY'], { contents: [{ role: 'user', parts: [{ text: 'Hello' }] }] })
    },
    {
      id: 'errors', title: localized('常见错误', 'Common errors'),
      lead: localized('先记下请求时间、模型、HTTP 状态码和可用的请求 ID。不要在工单中附密钥。', 'Record the time, model, HTTP status and request ID if available. Never include a key in a support request.'),
      sections: [
        { title: '400 / 413', text: localized('核对请求体是否符合当前协议。413 表示请求体过大：先缩短上下文或减少附件，再重试。', 'Check the payload against the selected protocol. For a 413, shorten the context or reduce attachments before retrying.') },
        { title: '401 / 403', text: localized('检查认证头、Key 是否有效及分组授权。若响应提到余额或配额，先核对对应账单。', 'Check the authentication header, key status and group permissions. If the body mentions a balance or quota, check that ledger.') },
        { title: '429', text: localized('检查并发与速率限制。如果有 Retry-After，等待该时长再重试。', 'Check concurrency and rate limits. When Retry-After is supplied, wait before retrying.') },
        { title: '502 / 503', text: localized('保留错误信息和请求 ID。若已收到部分流式内容，不要无条件重放整次请求，以免产生重复输出或费用。', 'Keep the error and request ID. If part of a stream was delivered, do not blindly repeat it; output or charges could be duplicated.') }
      ]
    }
  ]
}
