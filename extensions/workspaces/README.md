# 工作空间模板

适用于 WeKnora v0.9.3 定制分支和 PostgreSQL。该扩展需要数据库对象创建权限，部署前请备份并在隔离库运行 `./test.sh`。脚本使用本机 Docker CLI 和 Python 3.11 以上版本。无需把 Docker 套接字交给聊天助手。

## 安装边界

- 从指定源空间读取 6 项默认模型、PDF 解析地址、可变数量的会话级断网沙箱、一个 SearXNG 回退配置、5 个内置助手以及名为“知识研究助手”和“Python 代码助手”的自定义助手。源空间须先完成配置。除技能安装助手外，模板助手都应选用同一自动调度模型。模型由管理员预先设为全局可用。
- 审核后只在首个活跃所有者出现时初始化一次。受邀成员沿用已有空间配置。可显式选择空白旧空间进行初始化。已有自定义配置、已有工具或已删除助手记录的空间跳过，避免覆盖用户选择。
- 不复制成员权限、知识库、会话、管理员登录信息、共享授权、沙箱运行状态或源空间的技能镜像。自定义助手、沙箱和搜索服务在目标空间重新分配标识。模板不复制 MCP 服务或源空间的服务绑定。需要工具时由目标空间单独配置。后续修改不自动同步。
- 注册过程中若模板依赖缺失，触发器会记录告警，注册继续进行。排查数据库告警和 `wk_defaults.spaces` 登记表后再决定是否为仍空白的空间补配。

## 操作步骤

在部署主机的 `extensions/workspaces` 下运行。请勿使用 `python -O`。脚本通过 `docker exec` 在 PostgreSQL 容器内调用 psql。数据库认证由本机运维环境提供。请在私有环境设置以下参数。

| 变量 | 作用 |
| --- | --- |
| `WK_SOURCE_SPACE` | 管理员模板空间的整数 ID |
| `WK_STATE` | 仓库外的专用绝对路径，由运行账号独占，权限 0700。包含私有模板、审核结果及安装状态 |
| `WK_DB_CONTAINER`、`PGUSER`、`PGDATABASE` | 数据库容器名、数据库用户和数据库名 |
| `WK_APP_CONTAINER` | 仅分发技能时需要的应用容器名 |
| `WK_SANDBOX_ENGINE` | 隔离的沙箱 Docker 引擎 Unix 地址，使用独立引擎 |
| `WK_SKILLS_JSON` | 技能名到核准 ZIP SHA-256 的 JSON 对象。支持多项，与旧变量互斥 |
| `WK_AGENT_NAMES` | 自定义助手名称列表，按英文逗号分隔，默认使用上述两项 |
| `WK_BAIDU_PROVIDER_ID` | 可选。仅在授权新空间使用同一百度搜索凭据时填写源空间的服务 ID |
| `WK_SKILL_SHA256` | 可选。经维护者核准的 guizang-ppt-skill ZIP 摘要。留空时关闭技能分发 |

1. 执行 `python3 -B install.py prepare`。在私有目录审阅 seed.json 中的地址、助手指令、权限、模型和沙箱配置。脚本会检查一些常见的敏感字段，仍需人工核对。不要提交此文件。将输出的摘要保存在当前 shell 变量 `DIGEST` 中。
2. 选择分发技能时，在生成模板前设置 `WK_SKILLS_JSON`，然后在本步骤执行 `python3 -B audit.py`。源空间应已安装审核过的技能，使用本地存储，每个沙箱使用独立基础镜像并有可用指纹，镜像内预装技能所需的离线依赖。脚本检查 ZIP 的路径、链接、体积、摘要及常见可疑调用，用独立引擎离线构建基础层。它不会从 GitHub 下载技能。分发之前请另行确认使用许可和脚本内容。
3. 执行 `python3 -B install.py check --digest "$DIGEST"`。如需处理指定的已有空白空间，给 check 和 apply 传入相同的 `--target` 参数，每个 ID 单独传一次。check 在事务内演练并回滚。
4. 核验结果后执行 `python3 -B install.py apply --digest "$DIGEST"`。此操作创建 `wk_defaults` schema 并向 tenant_members 添加触发器，只执行一次。变更模板前请先规划版本迁移。
5. 启用了技能分发时，通过运维平台定期运行 `python3 -B jobs.py`，例如上次结束 45 秒后再运行一次。保持相同的私有环境参数。脚本只处理状态为 pending、使用本地存储的空间。每个空间都分配独立资源、路径、快照与技能记录。缺少依赖或配置发生变化时会停止该项安装并记录错误。

只读检查可以使用 `SELECT skill_state,count(*) FROM wk_defaults.spaces GROUP BY skill_state`。如需暂停继承，先停用可选定时任务，再由数据库管理员在维护窗口执行 `ALTER TABLE tenant_members DISABLE TRIGGER wk_default_owner`。已生成的空间配置会保留。担心用户后续修改丢失时，请勿用旧快照批量覆盖空间。

`test.sh` 只运行合成数据库用例，不会分发真实技能或启动推理任务。测试使用本机缓存的 PostgreSQL 临时镜像，无端口映射，关闭后删除。

## 多技能和搜索

示例组合为 `gorden-ppt-skill` 和 `official-document-skill`。每个 ZIP 应只有一个顶层文件夹，内部包含 `SKILL.md`。在审核前去除自动更新和联网安装脚本，准备带中文字体、LibreOffice、pdftoppm 和 python-pptx 的基础镜像。可在选定空间加入[演示文稿交付建议](../../deploy/custom/presentation.md)。修改归档后重新核准摘要。分发脚本不会执行包内脚本或自动更新已装技能。

启用百度时，数据库核对来源、活动空间和系统管理员所有者，只复制加密的 API Key 字段。新空间使用单独的服务 ID 和助手引用，共享上游额度。来源无效时回退至 SearXNG。删除来源不会撤销已复制凭据，轮换时请单独处理存量服务。测试覆盖管理员资格失效回退及两份合成资源在四个沙箱中的绑定，文件和镜像操作使用模拟对象。
