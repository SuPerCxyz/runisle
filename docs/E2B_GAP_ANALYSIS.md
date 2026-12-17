# E2B Runtime 复用、产品差异与验收范围

版本：v3；核查：2026-12-10（Asia/Shanghai）。本包是开发规格，以下本项目状态均为“要求实现，待代码与测试验证”。不代表 E2B 集成或全部产品功能已经完成。

## 1. 从参考架构改为可落地的 Provider 复用

官方 [e2b-dev/runtime](https://github.com/e2b-dev/runtime/blob/main/README.md) 包含 API、per-node orchestrator、Guest envd、client-proxy 和 template-manager。[E1] 当前默认方案采用 E2BProvider 调用独立 Runtime 服务，同时完整交付 NativeFirecrackerProvider 供可选部署。统一接口、所有权与部署边界见 [RUNTIME_PROVIDERS.md](RUNTIME_PROVIDERS.md)。

两种 Provider 不能同时控制同一 VM/盘/TAP/cgroup。E2BProvider 使用它的 API/envd/代理；Native Provider 使用自研 Host/Guest Agent/Vsock。原文“所有 Guest 调用都走自研 Vsock”不再适用于 E2BProvider。

## 2. 已证实能力与本项目设计分栏

| 方向 | 官方已核实事实 | MicroVM Studio v3 要求 | 完成证据 |
| --- | --- | --- | --- |
| Runtime 管理 | E1/E2 有 API、节点 VMM 管理与数据通道 | 默认集成 E2B；Native 作为完整独立实现 | 同一产品流程可选择有能力的运行时，资源不双重控制 |
| Guest 操作 | envd 提供进程/文件/PTY 等数据接口 | 统一权限、取消、日志；绑定业务 Session/Task/Workspace | 用户命令真实执行、退出码与中止结果可核验 |
| 模板选择 | SDK create 使用指定模板或默认模板 | 分析项目/任务，匹配多属性能力，再固定 template_revision_id 与 Provider build | 相同输入可解释重现；不称 E2B 默认已替我们分析仓库 |
| 模板版本 | 支持模板名称/tag/build 引用；tag 可变 | 目录支持多语言与各版本；执行锁定不可变 build/digest | 运行期间 tag 改指向不改变已锁定计划 |
| 快照/恢复 | E2B 包装内存、磁盘等保存与恢复流程 | 统一 hibernate 语义、数据耐久与恢复错误 | E2B paused 显示 HIBERNATED；不与 Native resident pause 混淆 |
| 到期控制 | timeout、paused retention 等有各自计时语义 | 平台另管 hard_expires_at、累计时长、活动租约与幂等回收 | resume 不绕过硬期限；retention 不被当绝对 TTL |
| 服务入口 | sandbox port URL/代理及访问控制 | 项目权限、短时授权、外部浏览器可达性、撤销与过期 | 目标可访问，未授权/过期访问被拒绝 |
| E2B Volume | private beta，独立于 Sandbox，但限制明确 | 能力探测与可选适配；默认本地执行 + 业务 checkpoint | 无 Volume 也能持久项目；不虚构 volume clone/snapshot/readonly |
| 项目与会话 | 本项目独立领域模型 | Project/Repository/Workspace、跨会话识别与增量同步 | 一次导入，继续会话不反复全量上传；未提交改动可恢复 |
| 多环境与 E2E | Runtime 提供执行基础设施，不等于测试产品 | Project 1:N profiles；TestPlan/target/matrix/component plans | Linux 三引擎真实通过，Safari/真机按可用 Provider 证据 |
| MCP/多 Agent/知识 | 本项目独立契约 | 完整 tools/resources/prompts、独立写副本、review/merge、版本化索引 | 实际 MCP client 完成项目恢复、环境解析、测试与产物读取 |

表中本项目设计不得写成 E2B 已承诺的产品功能。E2B 内部 team/project 也不直接等价于我们的代码 Project。

## 3. 模板能力目录与执行计划

用户所说的 tag 是镜像的多个属性，可包含多种语言、各版本、OS/arch/libc、系统工具和浏览器。它与注册表 image tag、E2B template tag 分开建模。推荐目录流程：项目/任务证据 → EnvironmentRequirements → profile revision → 候选能力硬过滤 → ResolvedEnvironmentPlan → Provider 创建 → 实机 readiness/工具版本核验。

每个 Project 保存多个 profile_id；每个版本不可变，允许开发、构建、单测与 E2E 使用不同 profile_revision_id。TestPlan.environments 用 component_key、role、environment_request 组织应用、runner 与 dependency DAG。role 为 workspace|app_under_test|test_runner|dependency，task_kind 为独立业务意图，不与语言混用。

environment_request 的 mode 为 auto|profile|locked_plan，session_open 的 environment_context 单独包含 scope/task_kind/role/target_id。原 template_id 仅兼容输入并与 environment_request 互斥。解析结果 resolved|needs_selection|needs_revalidation|incompatible|blocked；底层能力为 supported|unsupported|unverified，二者不混用。

E2B 的模板名称/tag 是引用：无显式 tag 使用 default，多个标签可指同 build；要精确锁产物使用具体 build ID。[E3] 选定计划必须保留 plan_id、profile_revision_id、template_revision_id、runtime_instance_id、Provider build/digest、匹配证据与拒绝原因。构建脚本不由特权产品控制面执行。

## 4. 持久化不能只依赖 Sandbox 留着不删

Workspace Checkpoint 保存代码与工作副本；VM Snapshot 保存运行态。Project revision 固定所有 source 的聚合 manifest。统一字段见 [DOMAIN_CONTRACTS.md](DOMAIN_CONTRACTS.md)：dirty_state、save_state、durability、durability_scope 与 current/checkpoint generation 分开，旧 checkpoint durable 不表示最新改动已保存。

默认在 Sandbox 本地工作盘运行 Git、构建、安装与测试，结束/周期保存增量代码和产物到业务内容存储，再原子发布 checkpoint。计算删除后从它恢复；不要求用户重新上传全量项目。E2B VM snapshot 可加速继续执行，但不是项目唯一副本。

截至核查日 E2B Volumes 为 private beta。官方列出锁可能挂起、元数据小操作开销、用户间 permission bits 不强制、mount 只在创建时确定、以及缺少 snapshot/server-side copy/readonly mount 等限制。[E4][E5] 因而不能以共享远程卷上的文件锁/chmod 实现多 Agent 隔离，也不能说 fork VM 自动 fork 外部 Volume。详细保护条件与本地执行路径见 RUNTIME_PROVIDERS。

自部署还需核验 belt Volume 内容服务及其认证/路由/存储；官方架构说明它是独立内容 API。[E2] 未验证部署对应 capability=unverified，缺服务=blocked；必须继续完成不依赖 Volume 的业务 checkpoint 路径。

## 5. 浏览器与跨平台测试是新增完整交付项

完整设计见 [E2E_TESTING.md](E2E_TESTING.md)。必须实现：

- TestTarget 稳定身份、测试计划不可变 revision、矩阵预览、每 cell/component 的 resolved plan、并发预算与阻塞解释。
- 每 cell/attempt 独立 Workspace、进程、测试状态和产物；全部重试历史保留，必测 cell 不可静默跳过。
- 同一固定测试套件在 Linux Chromium、Playwright Firefox、WebKit 上完整真实运行。
- 真实 Chrome/Edge 必须相应品牌/channel；WebKit/Linux 不冒充 Safari/macOS，device emulation 不冒充真机。[P1][P2]
- Generic WebDriver/Selenium 外部浏览器 adapter 的真实代码与配置，已有受权 macOS Safari endpoint 时实测；无配置明确 blocked，不以模拟替换必测目标。[A1][S1]
- 新会话恢复 Project 的默认 profile、TestPlan 与 target；URL 不能作为跨租户唯一项目身份。

Playwright 的包、镜像和浏览器必须按对应版本固定；镜像含浏览器/系统依赖，但项目 package 仍需安装。[P3] 外部 browser execution provider 与 e2b_runtime/native_firecracker 的 runtime provider_kind 分开。

## 6. 交付与阻塞判定

两个 Runtime Provider、产品服务、页面、MCP、部署脚本与基线测试均属于完整交付范围。“默认 E2B”不能成为 Native 原功能只写空接口的理由，“有外部浏览器接口”也不能成为 Linux 三引擎只测一个的理由。

缺 KVM、真实 macOS/设备、外部凭证等时，继续完成所有可完成的代码、schema、部署资产、合同测试与阻塞诊断，并记录未执行的实机步骤。真实结果才可填 Implemented/Verified；文档、Mock 和演示数据不能替代。

官方 Embed 是单机部署包，内部管理端口与公开业务 API 分开；固定 release/commit 和组件 pin 后验证。[E6][E7] 多节点/高可用、跨机持久化和严格硬期限离线保证需单独证据，不能由“启动 Compose 成功”推导。

实现报告逐项填写：代码位置、API/MCP/UI入口、版本、配置、测试命令、真实结果、artifact、阻塞、限制、下一步复现方法。当前规格不得预填为已完成。

## 官方来源

- [E1] [E2B Runtime README](https://github.com/e2b-dev/runtime/blob/main/README.md)
- [E2] [E2B Runtime Architecture](https://github.com/e2b-dev/runtime/blob/main/docs/ARCHITECTURE.md)
- [E3] [E2B template tags/versioning](https://docs.e2b.dev/template/tags)
- [E4] [E2B Volumes overview](https://docs.e2b.dev/volumes)
- [E5] [Volumes beta limitations](https://docs.e2b.dev/faq/volumes-beta-limitations)
- [E6] [E2B Embed](https://github.com/e2b-dev/runtime/blob/main/embed/README.md)
- [E7] [Embed Reference](https://github.com/e2b-dev/runtime/blob/main/embed/docs/REFERENCE.md)
- [E8] [E2B persistence/retention](https://docs.e2b.dev/sandbox/persistence)
- [P1] [Playwright browsers](https://playwright.dev/docs/browsers)
- [P2] [Playwright emulation](https://playwright.dev/docs/emulation)
- [P3] [Playwright Docker](https://playwright.dev/docs/docker)
- [A1] [Apple Safari WebDriver](https://developer.apple.com/documentation/webkit/testing-with-webdriver-in-safari)
- [S1] [Selenium Remote WebDriver](https://www.selenium.dev/documentation/webdriver/drivers/remote_webdriver/)

其他产品的参考与设计边界见 [COMPETITOR_REVIEW.md](COMPETITOR_REVIEW.md)。
