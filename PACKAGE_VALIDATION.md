# v3 资料包验证报告

检查日期：2026-12-10（Asia/Shanghai）。类型：**规格与合同校验**。本包不包含已实施平台的运行测试结果。

## 已执行

| 项目 | 结果 |
| --- | --- |
| MCP工具 | 132 个；保留原95个，新增37个 |
| 输入/输出JSON Schema | 264 个，Draft 2020-12 |
| 合成正例输入 | 38 条符合各自Schema |
| 合成负例输入 | 17 条被各自Schema拒绝 |
| 合成输出正负例 | 13 条符合预期；覆盖ready、矩阵结果、Safari观测、持久状态与suite登记 |
| 文档/字段引用/工具目录/fixture综合检查 | 1100 项，通过 |
| 必做需求追踪 | 36 条，均明确待产品实现，不标虚假已完成 |
| 旧Git验收向量 | 32 条，仅检查文件和编号 |
| 项目多环境/非Git/E2E验收向量 | 48 条，仅检查结构、编号及not_executed标记 |

运行依赖为 jsonschema 4.26.0。脚本验证Schema合法性和本地引用、MCP请求/输出样例、Markdown链接/代码围栏、旧工具名称保留、完整主提示词工具目录、需求追踪与合同报告hash。

## 可复现方式

安装 scripts/requirements.txt 后，在本目录执行：

```bash
python3 scripts/validate_spec.py
```

完整逐项结果在 contracts/package-validation.json；MCP专项结果在 contracts/mcp-schema-validation.json；合成调用与输出fixtures在examples/mcp-environment-e2e-flow.json。脚本不会运行项目代码、访问被测网站或创建VM。

## 未执行且不可推断通过

- 本平台产品实现、Go/React源码构建或数据库迁移。
- 真实MCP Server、E2B Runtime安装与API操作。
- Firecracker/KVM、Vsock、VM快照、实际Volume数据面。
- Chromium/Firefox/WebKit或远端Safari/Windows的真实浏览器测试。
- 多租户隔离、网络策略、TTL、故障恢复、代码同步等真实端到端路径。

合成Schema样例通过只证明本合同接受/拒绝对应数据结构；服务端ACL、fencing、实际浏览器能力、字节耐久、DAG执行及资源清理必须在产品实现后按ACCEPTANCE进行真实验证。80条语义向量不是80条已通过的软件测试。

## 交付一致性

发布前生成CHECKSUMS.sha256，包含除自身之外的包内文件。ZIP进行CRC与逐文件hash核对；单独主提示词与ZIP内MASTER_PROMPT.md保持字节一致。以后重新运行脚本会重写报告，应重新生成校验和再制作新版本ZIP。
