# V4 不再提供 Guest 入站预览

升级前先保留离线备份及审计记录。下线旧预览域、独立 nginx 监听器、独立 Worker 代理、Compose 中的预览覆盖文件和任何旧代理转发规则。取消服务配置内的 RUNISLE_PREVIEW_ORIGIN、RUNISLE_PREVIEW_LISTEN 以及仅用于该代理的 RUNISLE_CONSOLE_ORIGIN。不要把旧映射或票据恢复为活动状态。

0061 迁移使存量票据、端口映射和入站网络策略失效，并保留审计。未能证明已回收的旧跨虚拟机测试绑定保持 unverified。请核对来源和终态后按原归属清理。验证旧 /preview、/ports 和 /api/v1/sandboxes/{id}/port-mappings 返回 HTTP 410，错误码 FEATURE_DISABLED。新的测试计划仅使用同一虚拟机。文件、命令、项目同步和批准的出站访问不依赖预览代理。

新部署按[单机说明](V4_TRIAL.md)操作。历史 V3 对照资料不适用于当前 V4 部署。不得通过旧凭据、旧环境或备用域重新开放入站。
