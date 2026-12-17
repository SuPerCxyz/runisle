# 环境配置与测试控制台验收

## 管理台

在隔离 PostgreSQL 与真实 Go API 上运行 `bash scripts/test-console.sh -g 'filter registered images|save a test target'`，两项通过，退出码 0。

- 在镜像目录按两个标签组合过滤，创建环境配置并绑定项目的 `develop / workspace`。REST 核对保存的 profile ID。刷新并重新登录后恢复绑定，独立环境历史页面可访问。[镜像目录截图](assets/management-console/environment-catalog-desktop.png) · [项目环境截图](assets/management-console/project-environments-desktop.png)
- 在无 Git 项目固定测试资产，创建目标和双浏览器矩阵。组合预算从 1 调整为 2 后才允许提交。预览及运行保存完整的两项必测，运行时未配置时 REST 返回 `blocked`，管理台保留两项缺口。390 px 深色主题无横向溢出，其他租户登录后无法读取原项目运行。[运行截图](assets/management-console/test-run-mobile-dark.png)

## 失败复跑

`bash scripts/test-control-plane.sh` 退出码为 0。真实 PostgreSQL 和 MCP 两版本、两传输回归通过。带协议替身的 `TestPostgresNativeMatrixProduct` 核对原运行与派生预览、过期版本、跨租户访问、幂等和不可变输入。原计划两项必测，衍生运行只覆盖失败的一项。该项复跑通过后仍为 `incomplete`，原运行及其版本继续可读。

本报告的管理台场景使用未配置 Runtime 的控制面验证阻塞。创建中取消和复跑执行由 PostgreSQL 与 Guest 协议替身复核。真实三浏览器的 Firecracker 证据见 [Native Playwright 产品 TestRun](native-test-run.md)。远程浏览器、多 Guest 拓扑和自动重试不在本报告的通过范围内。

## 登记固定运行制品

2026-12-12，在空 PostgreSQL、真实 Go API 和 Chromium 中运行以下命令，两项浏览器用例通过，生产构建通过。用例在管理台分别登记 OCI、Native Firecracker 和 E2B build，从 REST 读取相同修订，逐项比较摘要、版本和运行实例 ID。新登记的三项都显示「未验证」。其中 Native 条目还校验了发行版、版本和运行库。 [手机详情截图](assets/management-console/image-artifact-mobile.png)

```bash
bash scripts/test-console.sh --grep 'register and inspect pinned artifacts|filter registered images and recover a saved environment binding'
```

表单拒绝用 `latest` 作为摘要。管理员禁用目录项后，REST 返回 `disabled`。其他租户对该修订读取返回 404，同租户的只读成员能打开目录，直接提交登记请求返回 403。固定摘要在 390 px 宽度下可完整读出。测试所用制品标识为用例数据，运行时探测的实机结果见 [Native](native-runtime.md) 和 [E2B](e2b-runtime.md)。
