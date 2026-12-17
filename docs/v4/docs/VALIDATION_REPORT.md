# 资料包校验结果

这次验证对象是提示词、配置Schema、MCP目标合同与示例；**不是RunIsle产品源码、KVM实机、MCP服务、集群或存储的运行验收**。

| 指标 | 结果 |
| --- | --- |
| 校验条目 | 351 |
| 通过 | 351 |
| 失败 | 0 |
| MCP目标工具 | 152 |
| 配置Schema | 2份，Draft 2020-12 |
| 实际产品运行测试 | 未执行；本次交付是提示词与开发合同 |

已检查：全部工具input/output Schema合法性与内部引用；配置正例；任意镜像来源、镜像继承、runtime/arch覆盖、缺失digest、秘密明文、错误版本、持久秘密路径、宽权限、跳过注入等反例；退役端口/镜像登记工具不在有效目录；Markdown围栏/链接和完整工具目录对应。

Schema无法证明模板真实存在、Admin归属、ACL正确、digest对应字节、路径无symlink逃逸、任意脚本不会复制秘密或VM确实启动。必须由实际业务代码、数据库约束和后续集成/实机验收完成。

详细结果：[package-validation.json](../contracts/package-validation.json)。重跑：在资料包根目录执行 `python3 scripts/validate_package.py`，依赖见 `scripts/requirements.txt`。
