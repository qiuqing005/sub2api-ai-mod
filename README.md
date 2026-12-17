<div align="center">

<img src="assets/logo.svg" alt="Sub2API" width="84" />

# Sub2API AI Mod

多平台 AI 网关 · 混合分组 · 实时请求 · 额度与计费

**[下载 v0.2.29-q6](https://github.com/qiuqing005/sub2api-ai-mod/releases/tag/v0.2.29-q6)** · [完整功能清单](docs/FORK-FEATURES.md) · [移植与参考项目](docs/FORK-SOURCES.md)

</div>

基于 [Wei-Shaw/sub2api](https://github.com/Wei-Shaw/sub2api) `v0.2.29` 的社区二改版，使用 AI 辅助开发。

## q6 请求处理优化

减少工具结果和多轮对话的重复解析与复制，分块生成 Zstd 请求。**系统设置 → 扩展功能 → 内存优化** 新增两个默认关闭的选项。

- **智能资源调节** 根据 CPU、内存和磁盘压力调整已启用的流式原文压缩与加密暂存，不改变请求并发或账号调度。
- **Rust 请求加速** 加速大包 JSON 扫描和反转义。Linux AMD64 安装包内置 Rust 模块，ARM64 安装包与默认 Docker 构建使用 Go。

本地 Linux 模拟上游测得，第一阶段在 4 并发连续处理 8、32、64 MiB 工具请求时，混合构建合计 CPU 时间比 q5 低 33.9%。第二阶段以第一阶段为基线，64 MiB、8 并发的峰值 RSS 从 2,099 降至 1,472 MiB，首字 P95 从 2,436 降至 2,026 ms。32 MiB、8 并发的峰值 RSS 上升了 2.2%。

[CPU 测试与构建说明](docs/FORK-CPU-20261217.md) · [工具和多轮历史内存测试](docs/FORK-HISTORY-MEMORY-20261217.md)

## 峰值内存对比

在本地 Linux（WSL 1）上用模拟上游测试 `/v1/responses`，记录进程峰值 RSS。降幅以官方 `v0.2.29` 为基准，按 `v0.2.29-q5` 开启优化后的未取整数据计算。

| 测试场景 | 官方版（MiB） | q5 默认（MiB） | q5 开启优化（MiB） | 较官方降幅 |
| --- | ---: | ---: | ---: | ---: |
| 8 MiB 工具结果 | 385 | 272 | 202 | **47.7%** |
| 32 MiB 工具结果 | 1,877 | 1,115 | 654 | **65.1%** |
| 64 MiB 工具结果 | 2,996 | 2,309 | 1,340 | **55.3%** |
| 64 MiB 普通文本 | 2,706 | 1,466 | 904 | **66.6%** |
| 混合工具请求（256 并发） | 2,604 | 2,208 | 1,241 | **52.3%** |

前四项均为 4 并发，每组 100 次 JSON 请求。最后一项同时发起 256 个不同大小的工具请求，取三轮峰值的中位数。

优化组在 **系统设置 → 扩展功能 → 内存优化** 中开启了分段转发 JSON、分段压缩 Zstd、Codex 工具请求内存优化、流式请求原文压缩和超大请求加密暂存。

部分请求仍需走兼容路径。例如，8 MiB 工具请求需要改写旧调用 ID 时，优化组的峰值比官方高 6.6%。

## 本版改了什么

| 模块 | 主要改动 |
| --- | --- |
| 面板更新 | 从本仓库检查版本、下载和回滚，按数字识别 `-q` 修订号。 |
| 混合分组 | 不同平台的账号可加入同一组。模型列表汇总组内可用模型，请求按账号支持的协议转发。 |
| 请求诊断 | 实时查看正在处理的请求，分开显示收包、重试和首字耗时。可按账号、模型定位慢请求。 |
| 内存优化 | 可调整请求体预算，为大文本和 Codex 工具结果开启分段转发、Zstd 分段压缩和加密磁盘暂存。 |
| 账号管理 | 单个和批量编辑共用折叠面板，支持批量同步模型、独立 TLS 模板和浏览器身份档案。 |
| 额度 | 估算 Anthropic、Antigravity、OpenCode Go 和 SuperGrok 的剩余额度。共享钱包只计一次。 |
| 计费 | 分组限时倍率到期自动恢复。流式请求遇到上游明确报错时，可按交付记录结算已输出的内容。 |
| 内容审计 | 在对话和原文之间切换，按消息类型筛选，搜索关键词并跳转。原文默认保留 7 天。 |

在 **系统设置 → 扩展功能** 管理请求压缩、账号身份和实时面板等开关。自适应调度和低余额提醒默认关闭。

## Linux 下载

| `uname -m` | 安装包 |
| --- | --- |
| `x86_64` | [Linux AMD64 · Intel / AMD](https://github.com/qiuqing005/sub2api-ai-mod/releases/download/v0.2.29-q6/sub2api_0.2.29-q6_linux_amd64.tar.gz) |
| `aarch64` | [Linux ARM64](https://github.com/qiuqing005/sub2api-ai-mod/releases/download/v0.2.29-q6/sub2api_0.2.29-q6_linux_arm64.tar.gz) |

安装包已内嵌管理界面，另需 **PostgreSQL 和 Redis**。在空目录解压对应架构的安装包并启动。以下以 AMD64 为例。

```bash
tar -xzf sub2api_0.2.29-q6_linux_amd64.tar.gz
SERVER_HOST=127.0.0.1 SERVER_PORT=8080 ./sub2api
```

打开 <http://127.0.0.1:8080> 完成初始化。远程安装可通过 SSH 转发本机端口。安装完成后，手动启动的进程会退出，再执行一次启动命令即可登录。

<details>
<summary>用 Docker 构建二改版</summary>

```bash
git clone --branch v0.2.29-q6 --depth 1 https://github.com/qiuqing005/sub2api-ai-mod.git
cd sub2api-ai-mod
docker build -t sub2api-ai-mod:0.2.29-q6 .
cd deploy
cp -n .env.example .env
```

1. 在 `.env` 中设置 `POSTGRES_PASSWORD`、`ADMIN_EMAIL` 和 `ADMIN_PASSWORD`。分别运行 `openssl rand -hex 32` 生成 `JWT_SECRET` 和 `TOTP_ENCRYPTION_KEY`，并妥善保存。
2. 在 `docker-compose.yml` 中把 `services.sub2api.image` 从 `weishaw/sub2api:latest` 改为 `sub2api-ai-mod:0.2.29-q6`。仅本机访问时，在 `.env` 中设置 `BIND_HOST=127.0.0.1`。
3. 运行 `docker compose up -d`。首次启动会自动初始化 PostgreSQL、Redis 和管理员账号。

</details>

## 更新与回滚

升级前请备份数据库和配置。**q3、q4 用户需先从[本仓库发布页](https://github.com/qiuqing005/sub2api-ai-mod/releases)手动升级一次**，保留配置和数据目录，替换程序与 `resources/` 后重启。回滚至这两个旧版本后，再次升级仍需手动操作。

从 `v0.2.29-q5` 起，管理员点击面板的版本号即可检查本仓库的更新。Linux 发布版可在线更新或回滚至最近三个有对应架构安装包的旧版本。程序目录须可写，替换后需重启。前台运行时请手动重启，面板重启仅适用于配置了自动拉起的服务。回滚只替换程序，不会恢复数据库。

Docker 部署请按目标标签重新构建镜像，并更新现有 Compose 配置。默认 Compose 镜像仍来自上游，容器内原地更新也不会改变镜像。

## 来源与许可

感谢 Wei-Shaw、kiss-kedaya、ranxi2001、KlN-4096 和 router-for-me。各项目的贡献见[移植与参考清单](docs/FORK-SOURCES.md)。

上游参考文档 · [中文](README_CN.md) · [English](README_EN.md) · [日本語](README_JA.md)

[LGPL-3.0-or-later](LICENSE) · Copyright (c) 2026 Wesley Liddick
