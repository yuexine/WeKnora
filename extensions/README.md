# WeKnora 定制版维护指南

本分支 `custom/v0.9.3` 从 [custom/v0.9.1 的 cc957f1bc](https://github.com/yuexine/WeKnora/commit/cc957f1bc971db6f59bdf72bb05a93057b8c934f) 创建，已合并 [腾讯主分支 97f5362a8](https://github.com/Tencent/WeKnora/commit/97f5362a8b4ab3fa6dbe0856c5fd9cce91311b05)。该提交包含 [v0.9.3](https://github.com/Tencent/WeKnora/tree/v0.9.3) 及标签之后的文档解析并发控制。历史基线见[上一轮合并记录](upstream-2026-12-22.md)。

定制功能按模块维护，`main` 留给上游同步。仓库只保存源码、依赖声明和合成测试。部署使用的模型地址、证书、凭据、模板、用户数据、技能包和镜像均由运行环境单独管理。

新增组件的配置、网关协议、升级检查和演练命令见[定制部署说明](../deploy/custom/README.md)。新建默认值使用「系统设置」，解析代理、调度、检索、品牌和运维工具可单独启用。

## 代码位置

| 模块 | 入口 | 主要行为 |
| --- | --- | --- |
| Wiki | [任务时间预算](../internal/types/wiki_timeout.go) | Wiki 单次摄取默认 6 小时，默认认领期 6.5 小时，身份锁和删除标记至少保留 7 小时。已入队任务和独立的最终处理时限不变 |
| 图片及文档发布 | [任务恢复](../internal/application/service/knowledge_publication.go) | 恢复时核对同一持久化操作的在途投递，避免因租约到期重复入队 |
| 对话表格 | [表格修复](../frontend/src/utils/repairChatTables.ts) | 仅修正可确定列数的 Markdown 分隔行，覆盖流式输出、历史对话和导出。保留原始消息、代码块和有歧义的数据行 |
| 模型与文档 | [输入组件](../frontend/src/components/Input-field.vue) 和 [知识库编辑器](../frontend/src/views/knowledge/KnowledgeBaseEditorModal.vue) | 优先选用工作空间和助手配置，允许用户重新选择。按编译参数为新建文档库启用图像、OCR 和语音识别 |
| 模型调度 | [router](router/) | 区分交互与后台请求，自动选择三个推理通道，控制并发并对明确的限流响应退避 |
| Office | [前端](../frontend/src/office/) 和 [沙箱模块](office/wkoffice.py) | 直接下载当前回答的 Word 文件，明确要求生成文件时切到智能推理，沙箱可生成 DOCX、XLSX、PPTX、PDF |
| 登录页 | [BusinessLogin.vue](../frontend/src/views/auth/BusinessLogin.vue) | 极简商务风，沿用官方登录与邀请注册表单，浅色页头使用系统 Logo |
| 品牌设置 | [branding](branding/) | 管理员设置系统名称、图标和不同主题的标志。独立服务验证权限和图片格式 |
| 空间继承 | [workspaces](workspaces/README.md) | 审核模板后一次性初始化，创建本空间的助手、工具和沙箱引用，可选分发多种独立技能副本，按授权初始化搜索服务 |

## 登录页维护

[路由](../frontend/src/router/index.ts)中的 `loginPage` 同时用于 `/login` 与 `/register`。新版通过 [Login.vue](../frontend/src/views/auth/Login.vue) 的插槽提供背景、语言选择器、标题与输入框图标。继续在原组件维护校验、身份认证、注册策略、OIDC、邀请和会话跳转。要恢复原界面，将 `loginPage` 的动态导入改回 `../views/auth/Login.vue` 后重新构建前端即可。

管理员可在「品牌设置」更换「系统 Logo」。默认登录页使用浅色背景，登录前始终取浅色标志，工作空间仍按用户选择显示对应标志。

[LoginLake.vue](../frontend/src/views/auth/LoginLake.vue) 在[湖景底图](../frontend/src/assets/img/login-water.webp)上用 [Canvas](../frontend/src/views/auth/loginLakeMotion.ts) 绘制纸舟、倒影和水纹。宽屏时湖景位于表单左侧，窄屏时只占用表单下方的剩余空间。页面转入后台或湖景不可见时暂停绘制。系统开启「减少动态效果」或浏览器不支持动画时，显示[静态插图](../frontend/src/assets/img/login-lake.webp)。两张图片随前端打包。

合并上游时请保留上述插槽，并核对 [浏览器回归测试](../frontend/src/views/auth/BusinessLogin.browser.test.mjs)。按现有前端浏览器测试约定，运行 `npm test` 前可将 `BROWSERSKILL_TEST_CHROMIUM` 设为本机 Chrome 可执行文件路径，`BROWSERSKILL_TEST_PLAYWRIGHT` 设为 Playwright 模块入口的绝对路径，启用可选浏览器测试。

## 本地验证

在仓库根目录操作。前端使用 Node.js 24 和 npm，Go 后端沿用上游依赖和 Linux 编译环境，扩展调度器只需要 Go 1.23 或更新版本。

```sh
(cd frontend && npm ci && npm run build)
(cd frontend && node --import tsx --test src/config/settingsAccess.test.ts src/config/settingsRoute.test.ts src/views/settings/settingsNavigation.test.ts src/views/knowledge/KnowledgeBaseEditorModal.test.mjs src/utils/modelDefaults.test.ts src/utils/chatMarkdownRenderer.test.ts src/utils/repairChatTables.test.ts src/components/Input-field.*.test.ts src/components/Input-field.{agentMode,focus,agent-switch}.test.mjs src/office/route.test.js)
(cd extensions/router && go test -count=1 ./...)
go test -count=1 -run 'TestWikiSixHourEnvelope|TestRecoverPendingWikiTasks|TestScheduleFollowUp|TestWikiFinalizeEnqueueHasIndependentBudget' ./internal/application/service ./internal/container

python3 -m venv extensions/.venv
extensions/.venv/bin/python -m pip install -r extensions/office/requirements.txt -r extensions/branding/requirements.txt
extensions/.venv/bin/python extensions/branding/test_branding.py
extensions/.venv/bin/python extensions/office/test_office.py
extensions/workspaces/test.sh
```

Office 测试使用临时目录。如果默认字体不存在，设定 `WKOFFICE_FONT` 为可用中文 TTF 或 TTC 路径才能一并测试 PDF。空间测试使用已经缓存在本机的 `postgres:18-alpine`，创建不联网、不映射端口的临时数据库，退出时清理。

浏览器回归需先设置 BROWSERSKILL_TEST_CHROMIUM 和 BROWSERSKILL_TEST_PLAYWRIGHT，分别指向 Chromium 可执行文件和 Playwright 模块入口。在 frontend 目录运行 `node --test --test-concurrency=1 src/office/export.browser.test.mjs src/views/chat/components/BrowserTaskPreview.browser.test.mjs`。

## 接入现有部署

1. **编译前端。** 需要新文档库默认使用图像理解、SmartOCR、PaddleOCR 和语音模型时，在 Vite 构建时设置 `VITE_DEFAULT_DOCUMENT_OCR=true` 和 `VITE_DEFAULT_DOCUMENT_ASR=true`。先确认服务端已有对应默认模型及解析引擎。Word 按钮和请求切换已经随前端编译，迁移时移除旧的网页注入脚本，避免绑定两次。
2. **接入调度器。** 从 `extensions/router` 分别编译 `./interactive`、`./dispatch`、`./router` 和 `./vision-queue`，例如 `go build -o /tmp/weknora-router ./router`。每个进程在自己的网络命名空间监听 8787，提供 `/health`，不要直接暴露给公网。交互和后台入口共用 router。Qwen 请求经 vision-queue 排队，其他通道经 TLS 发往兼容网关。legacy-policy 保留供旧入口使用。WeKnora 中配置入口的 `/v1` 地址和 `wk-auto` 模型别名。各服务的配置见下表。
3. **配置 Office 沙箱。** 在构建镜像时安装 [Python 依赖](office/requirements.txt)，将 `wkoffice.py` 放到 Python 导入路径，提供中文字体和可写的 `/workspace/output`。沙箱按会话隔离并关闭网络。配置具备文件处理权限的智能推理助手，授权其使用 shell_exec 和输出目录。调用示例为 `from wkoffice import deliver`，然后执行 `deliver('示例', ['docx', 'xlsx', 'pptx', 'pdf'], columns=['品种', '数目'], rows=[['画纸', 2]], sum_columns=['数目'])`。
4. **配置品牌服务。** [install.sql](branding/install.sql) 需要 psql 变量 `brand_password`。从私有凭据源传入，不要写入仓库或命令历史。数据库角色是 `wk_brand_api`，数据库名为 `weknora`。在独立 Python 环境提供 `PGHOST` 和 `WK_BRAND_DB`，保证服务能访问 WeKnora 后端的 `app:8080`。在 `extensions/branding` 运行 `uvicorn app:api --host 0.0.0.0 --port 8765 --no-access-log`，只在容器内部网络监听。挂载可写的 `/data/files/branding`，把同源的 `/api/v1/branding`、其 `/assets/` 子路径和 `/api/v1/system/admin/branding` 转发到该服务，保留认证头。
5. **启用空间模板。** 按[空间继承部署说明](workspaces/README.md)先在测试库演练。已运行定制触发器的旧环境应先核对数据库对象名和模板版本，避免安装两套触发器。

| 环境变量 | 用途 |
| --- | --- |
| `WK_MODEL_QWEN`、`WK_MODEL_GLM`、`WK_MODEL_DEEPSEEK` | 在各进程中一致设置实际模型 ID，默认是用于合成测试的 qwen、glm、deepseek |
| `WK_ROUTER_URL` | 调度入口到共享队列的服务源地址，默认 `http://router:8787` |
| `WK_VISION_QUEUE_URL` | 到视觉队列的服务源地址，默认 `http://vision-queue:8787` |
| `WK_GATEWAY_URL`、`WK_GATEWAY_CA` | 共享队列和视觉队列的 HTTPS 网关源地址及信任证书文件。网关地址为必填，证书路径默认为 `/gateway-ca.crt` |

源地址只填协议、域名和可选端口，不含 `/v1`。调度器向受信任的上游转发请求携带的 Bearer 凭据，网关需兼容现有的 `sk-` 前缀认证方式。单元测试只使用回环模拟服务。

## 升级和回退

- 官方 `docparse.max_concurrency` 默认为 4，按解析引擎及服务端点限制并发。已有外部解析队列时，应按实际容量核对各层上限。等待应用层名额会消耗父任务时间，单次解析调用的计时从取得名额后开始。
- 官方数据分析助手使用 `query_table`。旧配置中的 `data_analysis` 在注册工具时映射到新工具，原 `database_query` 已移除。升级前请核对自定义助手的工具列表和提示词。
- 保留 `origin` 指向个人 fork，`upstream` 指向腾讯官方仓库。拉取上游标签后在新分支准备升级，保留当前可回退的版本。
- 检查表格渲染、文档表单、Wiki 任务超时、数据库列和工具接口的上游变化。按模块移植仍有必要的提交，复测再合并。避免直接向上游同步分支强推。
- 公开分支不会自动部署。升级前另行备份数据库和当前镜像版本。在隔离环境验证后再安排切换。回退应用时还应核对数据库触发器、外部进程和前端资源的兼容性。
