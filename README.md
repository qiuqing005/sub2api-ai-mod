<div align="center">

<img src="assets/logo.svg" alt="Sub2API" width="84" />

# Sub2API AI Mod

多平台 AI 网关 · 混合分组 · 实时请求 · 额度与计费

**[下载 v0.2.32-q1](https://github.com/qiuqing005/sub2api-ai-mod/releases/tag/v0.2.32-q1)** · [完整功能清单](docs/FORK-FEATURES.md) · [移植与参考项目](docs/FORK-SOURCES.md)

</div>

基于 [Wei-Shaw/sub2api](https://github.com/Wei-Shaw/sub2api) `v0.2.32` 的社区二改版，使用 AI 辅助开发。

## v0.2.32-q1 更新

- **网关**：依次合并官方 `v0.2.31`、`v0.2.32`，适配 Claude 5.6、Gemini Interactions 和 Codex 工具请求。Chat 仅发送心跳时可重试，输出正文或工具参数后不再重放。
- **面板**：使用记录快速分页区分最低条数和精确总数，保留重试筛选、延迟排序。支持蓝绿重启确认，更新源仍为本仓库。
- **数据库**：新增分组 8K 图片单价。`253_group_image_price_8k.sql` 和原有 `253_account_owned_tls_profiles.sql` 按完整文件名独立执行，不要重命名或覆盖。

从 `v0.2.30-q5` 升级会自动新增可空字段 `groups.image_price_8k`。多实例共用 Redis 时建议设置 `GATEWAY_SCHEDULING_SKIP_STARTUP_SLOT_CLEANUP=true`，避免清理仍在服务的实例持有的并发槽位。

## 内存和 CPU 占用优化

本地 Linux 复测中，处理 8、32、64 MiB 的普通工具结果时，开启优化的 `v0.2.30-q5` 比官方 `v0.2.30` 的峰值内存降低 **57.6%～68.9%**，平均 CPU 占用降低 **61.3%～62.6%**。

表中为 **官方版 → q5 开启优化**，同一场景按相同频率发包。内存取 4 并发下的进程峰值 RSS，CPU 以单核满载为 100%。

| 请求场景 | 峰值内存（MiB） | 内存变化 | 平均 CPU 占用 | CPU 变化 |
| --- | ---: | ---: | ---: | ---: |
| 8 MiB 工具结果 | 381 → 161 | −57.6% | 201.2% → 75.3% | −62.6% |
| 32 MiB 工具结果 | 1,476 → 497 | −66.3% | 197.1% → 75.5% | −61.7% |
| 64 MiB 工具结果 | 2,647 → 823 | −68.9% | 195.6% → 75.7% | −61.3% |
| 64 MiB 普通文本 | 2,699 → 842 | −68.8% | 150.4% → 95.1% | −36.7% |
| 8 MiB 工具结果，需改写旧调用 ID | 384 → 319 | −16.9% | 150.9% → 87.2% | −42.2% |

工具结果无需改写时，q5 可直接复用原始 JSON。旧调用 ID 需要改写时，网关会回退到兼容路径，内存收益较小。

[本次测试数据（CSV）](docs/FORK-PERFORMANCE-20261219.csv) · [历史测试数据](docs/FORK-PERFORMANCE-HISTORY.md)

<details>
<summary>测试条件与优化设置</summary>

2026-12-19，本地 Linux AMD64（WSL 1），Go 1.27.5，`GOMAXPROCS=4`。官方版使用纯 Go 构建，仅补入测试代码；q5 使用 Go 和 Rust 混合构建。两版的请求体内存预算均为 3 GiB，使用相同的 [Responses 测试样本](backend/internal/handler/openai_memory_matrix_linux_test.go) 和模拟上游，不含公网、模型推理和生产数据库耗时。

表中大小为完整 JSON 请求体的大小。工具场景中，绝大部分内容是带转义字符的工具返回日志。

每批同时发送 4 个请求，每个版本、场景和轮次都用独立进程。每个场景交替测试 3 轮，合计 864 次计时请求，全部 216 批按时完成。峰值 RSS 包含预热及保持连接阶段；平均 CPU 用计时阶段的进程 CPU 时间除以实际经过时间，包含批次间等待。各指标分别取三轮中位数，变化率在表格取整前计算。

| 请求场景 | 批次间隔 | 每版每轮计时请求数 |
| --- | ---: | ---: |
| 8 MiB 工具结果 | 500 ms | 40 |
| 32 MiB 工具结果 | 2,000 ms | 24 |
| 64 MiB 工具结果 | 4,000 ms | 20 |
| 64 MiB 普通文本 | 2,500 ms | 20 |
| 8 MiB 工具结果，需改写旧调用 ID | 650 ms | 40 |

q5 在 **系统设置 → 扩展功能 → 内存优化** 中开启分段转发 JSON、分段压缩 Zstd、Codex 工具请求内存优化、流式请求原文压缩、超大请求加密暂存、智能资源调节和 Rust 请求加速。这些选项默认关闭。两版均向模拟上游发送未压缩 JSON，未测量出站 Zstd 压缩收益。

**智能资源调节** 根据 CPU、内存和磁盘压力调整已启用的压缩和暂存，不改变请求并发和账号调度。**Rust 请求加速** 用于大包 JSON 扫描和反转义，Linux AMD64 安装包内置 Rust 模块，ARM64 安装包与默认 Docker 构建使用 Go。

</details>

## 主要功能

| 模块 | 主要改动 |
| --- | --- |
| 面板更新 | 从本仓库检查版本、下载和回滚，按数字识别 `-q` 修订号。 |
| 混合分组 | 不同平台的账号可加入同一组。模型列表汇总组内可用模型，请求按账号支持的协议转发。 |
| 请求诊断 | 实时查看正在处理的请求，分开显示收包、重试和首字耗时。可按账号、模型定位慢请求。 |
| 内存和 CPU 优化 | 支持请求体预算、分段转发、Zstd 分段压缩、加密暂存、智能资源调节和 Rust 请求加速。 |
| 账号管理 | 单个和批量编辑共用折叠面板，支持批量同步模型、独立 TLS 模板和浏览器身份档案。 |
| 额度 | 估算 Anthropic、Antigravity、OpenCode Go 和 SuperGrok 的剩余额度。共享钱包只计一次。 |
| 计费 | 分组限时倍率到期自动恢复。流式请求遇到上游明确报错时，可按交付记录结算已输出的内容。 |
| 内容审计 | 在对话和原文之间切换，按消息类型筛选，搜索关键词并跳转。原文默认保留 7 天。 |

在 **系统设置 → 扩展功能** 管理请求压缩、账号身份和实时面板等开关。自适应调度和低余额提醒默认关闭。

## Linux 下载

| `uname -m` | 安装包 |
| --- | --- |
| `x86_64` | [Linux AMD64 · Intel / AMD](https://github.com/qiuqing005/sub2api-ai-mod/releases/download/v0.2.32-q1/sub2api_0.2.32-q1_linux_amd64.tar.gz) |
| `aarch64` | [Linux ARM64](https://github.com/qiuqing005/sub2api-ai-mod/releases/download/v0.2.32-q1/sub2api_0.2.32-q1_linux_arm64.tar.gz) |

安装包已内嵌管理界面，另需 **PostgreSQL 和 Redis**。在空目录解压对应架构的安装包并启动。以下以 AMD64 为例。

```bash
tar -xzf sub2api_0.2.32-q1_linux_amd64.tar.gz
SERVER_HOST=127.0.0.1 SERVER_PORT=8080 ./sub2api
```

打开 <http://127.0.0.1:8080> 完成初始化。远程安装可通过 SSH 转发本机端口。安装完成后，手动启动的进程会退出，再执行一次启动命令即可登录。

<details>
<summary>用 Docker 构建二改版</summary>

```bash
git clone --branch v0.2.32-q1 --depth 1 https://github.com/qiuqing005/sub2api-ai-mod.git
cd sub2api-ai-mod
docker build -t sub2api-ai-mod:0.2.32-q1 .
cd deploy
cp -n .env.example .env
```

1. 在 `.env` 中设置 `POSTGRES_PASSWORD`、`ADMIN_EMAIL` 和 `ADMIN_PASSWORD`。分别运行 `openssl rand -hex 32` 生成 `JWT_SECRET` 和 `TOTP_ENCRYPTION_KEY`，并妥善保存。
2. 在 `docker-compose.yml` 中把 `services.sub2api.image` 从 `weishaw/sub2api:latest` 改为 `sub2api-ai-mod:0.2.32-q1`。仅本机访问时，在 `.env` 中设置 `BIND_HOST=127.0.0.1`。
3. 运行 `docker compose up -d`。首次启动会自动初始化 PostgreSQL、Redis 和管理员账号。

</details>

## 更新与回滚

升级前请备份数据库和配置。**`v0.2.29-q3`、`v0.2.29-q4` 用户需先从[本仓库发布页](https://github.com/qiuqing005/sub2api-ai-mod/releases)手动升级一次**，保留配置和数据目录，替换程序与 `resources/` 后重启。回滚至这两个旧版本后，再次升级仍需手动操作。

从 `v0.2.29-q5` 起，管理员点击面板的版本号即可检查本仓库的更新。Linux 发布版可在线更新或回滚至最近三个有对应架构安装包的旧版本。程序目录须可写，替换后需重启。前台运行时请手动重启，面板重启仅适用于配置了自动拉起的服务。回滚只替换程序，不会恢复数据库。

Docker 部署请按目标标签重新构建镜像，并更新现有 Compose 配置。默认 Compose 镜像仍来自上游，容器内原地更新也不会改变镜像。

## 来源与许可

感谢 Wei-Shaw、kiss-kedaya、ranxi2001、KlN-4096 和 router-for-me。各项目的贡献见[移植与参考清单](docs/FORK-SOURCES.md)。

上游参考文档 · [中文](README_CN.md) · [English](README_EN.md) · [日本語](README_JA.md)

[LGPL-3.0-or-later](LICENSE) · Copyright (c) 2026 Wesley Liddick
