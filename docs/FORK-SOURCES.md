# 移植与参考项目清单

本分支在 `v0.2.30-q5` 上依次合并 [Wei-Shaw/sub2api](https://github.com/Wei-Shaw/sub2api) `v0.2.31`、`v0.2.32`、`v0.2.33`，沿用官方 TPS 和 OpenAI 七天额度估算。[查看本分支功能](FORK-FEATURES.md)

| 来源项目 | 移植与适配 | 参考与改写 |
| --- | --- | --- |
| [kiss-kedaya/sub2api](https://github.com/kiss-kedaya/sub2api) | Claude 思考与缓存、工具增量流、Gemini 协议转换、DeepSeek 媒体工具、后台导出 | 实时请求面板、连接时间线、失败分类、分组统计与比价、共享余额与提醒、工单、表单草稿、接入文档 |
| [ranxi2001/sub2api](https://github.com/ranxi2001/sub2api) | 请求流量统计、分组缓存测试（经 Kiss 适配） | 账号性能排行、慢请求分析、密钥路由与输入上限 |
| [KlN-4096/sub2api](https://github.com/KlN-4096/sub2api) | Codex `klno` 指纹收敛与会话处理、CPR 账号与额度、API Key 原样中继、额度缓存、Cookie 隔离 | Codex zstd 压缩、首段缓冲、重试诊断、冷却状态与额度快照 |
| [router-for-me/CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI) | 无 | Antigravity 模型与额度；参考 v8.1.31 的 Claude 缓存前缀、空回复、Schema、WS 回放、会话策略、绑定管理、503 诊断和参数规则 |
| [router-for-me/CLIProxyAPI 管理面板](https://github.com/router-for-me/Cli-Proxy-API-Management-Center) | 无 | Antigravity 共享额度分组与展示 |

本仓库许可见 [LICENSE](../LICENSE)。流量统计和分组缓存测试的相关文件保留 `ranxi2001/sub2api @ 9620d315` 的署名及 `LGPL-3.0-or-later` 声明。
