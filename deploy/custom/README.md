# 定制组件与升级说明

使用本分支构建前后端，独立扩展按需启用。以下路径相对于仓库根目录。

## 应用默认值

在「系统设置」配置，数据库覆盖环境变量。未配置时保留原有行为，不批量改写已有知识库、配额、空间和助手。

| 系统设置 | 环境变量 | 行为 |
| --- | --- | --- |
| `tenant.document_mineru` | `WEKNORA_DOCUMENT_MINERU` | 新文档库补齐 PDF、PNG、JPG、JPEG 的 MinerU 规则。显式引擎优先，空数组表示不填。保留 SmartOCR 和 ASR 开关 |
| `tenant.chat_pdf_mineru` | `WEKNORA_CHAT_PDF_MINERU` | 新空间预填聊天 PDF。新助手继承空间的 PDF 选择，Office 保持原选择 |
| `tenant.wiki_synthesis_model` | `WEKNORA_WIKI_SYNTHESIS_MODEL` | 内置对话模型的唯一名称。新建即开启或从关闭切到开启时补齐空值。找不到、重名或未激活时沿用摘要模型 |

编辑器保留已有的 Wiki 批量、并行和同库在途数量。先配置模型和解析服务，核对官方 SSRF 白名单的最小范围，再开启相应选项。

## 装配

用 [custom.env.example](custom.env.example) 对照私有配置。官方 Compose 会读取根目录 .env。使用以下命令检查装配，可追加 `--profile inference`、`--profile retrieval`、`--profile bge`、`--profile reader` 或 `-f deploy/custom/branding.yml`。

```sh
docker compose -f docker-compose.yml -f deploy/custom/compose.yml --profile parsers config --quiet
```

扩展不发布宿主端口。预建 `WK_PRIVATE_DIR` 下的材料，置于仓库和构建上下文外。容器使用 65532:65532，分别授予所需权限。只需准备选中组件的文件。

| 组件 | 私有文件与设置 |
| --- | --- |
| parsers | `mineru/{gateway,ca.crt,database}` 分别是网关密钥、CA 和只读转发角色的完整 PostgreSQL DSN。`paddle/{key,ca.crt}` 供 OCR 使用。`spool/{mineru,paddle}` 为可写临时目录。自建解析地址分别为 `http://wk-mineru:8876`、`http://wk-pdf:8881` |
| inference | `ca.crt` 和空文件 `demand`。按[路由说明](../../extensions/README.md)统一模型名。`WKQ_MAX_CONCURRENCY` 范围 1 至 4。文本通道、队列和响应超时见 compose.yml |
| retrieval | `retrieval/{gateway,connector,ca.crt}`、`tokenizer.json.gz` 和与 router 共用的可写 `demand`。connector 为独立的 64 位小写十六进制密钥。核对压缩文件的 SHA-256、查询提示词、分词器与上游一致，配置模型别名、维数和上下文预算。入口 `http://retrieval:8794/v1`。同一密钥余量紧张时优先查询和重排 |
| bge | `bge.env` 指定 LOCAL_MODEL_KEY。`models/` 放置 embed 与 rank 的 .json 分词器和 .onnx 权重。适用兼容的 512 维 BGE 和重排模型，端口 8091 |
| reader | `http://github-reader:8091/mcp` 读取公开文本。可独立运行 github_route.py，使用预建的专用 WK_ROUTE_FILE，其目录须可写。只使用 DNS 返回并通过 TLS 和内容检查的公共地址。不要指向宿主机的 hosts 文件 |
| branding | 按[品牌服务说明](../../extensions/README.md)核对角色授权。`branding.env` 配置 PGHOST、PGDATABASE、WK_BRAND_DB。`branding/` 为独立可写目录。升级时复用原资源。使用本分支前端 Nginx include，应用启动跳过品牌目录属主修改 |

网关地址要求 HTTPS，不带路径。检索使用 `/v1/embeddings`、`/v1/rerank`、`/v1/audio/transcriptions` 和 `/v1/gateway/quota`。OCR 小请求使用 `/v1/ocr/layout-parsing`。大文件及 MinerU 需支持 `/v1/tasks` 创建、上传、状态、取消和 `/v1/files/.../content` 结果下载。MinerU 使用进程内队列，单实例运行，切换前先排空任务。

## 升级检查

- [policy.sql](../../extensions/document-parser/policy.sql) 仅用于首次启用共享 MinerU 的 PostgreSQL 环境。先创建无额外授权的登录角色，使用表所有者执行 `psql -X -v relay=wk_mineru_relay -v endpoint=http://wk-mineru:8876 -v tier=standard -v method=auto -f extensions/document-parser/policy.sql`。转发器只读有效摘要。若应用写入角色与安装角色不同，先核对触发器权限。
- 新空间自动建立凭据。更新 `wk_mineru.policy` 的 tier 或 method 仅传递给 follow 空间。手动选档进入 pinned，更换地址或密钥进入 private。脚本不批量回填已有空间。旧策略可用 WK_MINERU_SCHEMA、WK_MINERU_TOKEN_PREFIX 和原有服务别名接续。
- 复用 MAX_FILE_SIZE_MB、WEKNORA_DOCREADER_CALL_TIMEOUT、WEKNORA_MINERU_TIMEOUT、WEKNORA_PADDLEOCR_VL_TIMEOUT、WEKNORA_MINERU_MAX_IMAGE_BYTES、WEKNORA_CHAT_ATTACHMENT_WAIT_TIMEOUT_SEC 和 `docparse.max_concurrency`。代理的引擎超时支持整秒、分、小时组合，范围 1 分钟至 24 小时。另行核对结果上限、请求体、内存、磁盘、上层期限与模型容量。
- 参阅[空间模板](../../extensions/workspaces/README.md)。旧版单技能模板升级需备份，核对 bundle_handles、模板摘要和技能快照。切勿覆盖安装。切换前检查旧的建库、聊天和 Wiki 触发器及前端替换规则，每项只启用一套初始化逻辑。
- [离线镜像配方](Dockerfile.office) 使用预装 Office 依赖的 Python 基础镜像，传入 `--build-arg OFFICE_BASE=...`。分析层还需 `--build-context wheels=...` 指向与锁文件、架构和 Python 版本匹配的离线 wheel 目录，并提供 wqy-zenhei.ttc。用 `--network=none` 构建，按空间选择[演示文稿规则](presentation.md)。

## 可选维护任务

定时器默认未安装。先审阅服务账号、仓库目录和环境文件。巡检使用 COMPOSE_PROJECT_NAME、WK_EXPECTED_SERVICES 和可选的 WK_CHECK_SKILLS。数据库使用标准 libpq 环境。空闲检查需要 WK_STATE、WK_SANDBOX_ENGINE、WK_SANDBOX_NAMESPACE 和 redis-cli 认证配置、REDIS_DB。默认只观察。明确设置 `WK_IDLE_APPLY=true` 后，仅对专用 rootless 引擎中连续两次空闲、通过数据库检查并取得 Redis 锁的会话发 TERM，保留容器和文件。

备份需要预建的 WK_BACKUP_DIR、WK_FILES、WK_DEPLOY_FILES、WK_PASSPHRASE_FILE 和 PGDATABASE。部署目录应含实际配置、镜像摘要、扩展、服务定义和证书，使用普通文件。口令文件权限 0600，独立保管。需要 Linux、GnuPG、PostgreSQL 客户端和 Python 3.11 以上。用 WK_REDIS_EXPORT、WK_GRAPH_EXPORT 提供一致性导出，或用 WK_BACKUP_REDIS=true、WK_GRAPH_HOST 和 WK_GRAPH_AUTH_FILE 开启自动快照。Redis 需 redis-cli 和 redis-check-rdb，图快照使用可信 HTTPS 和只读的 user:password 文件，适合小型图。各组件独立采集，需另行演练恢复和保留策略。

## 隔离验证

```sh
(cd extensions/router && go test ./...)
(cd extensions/document-parser && go test ./...)
(cd extensions/document-parser && MAX_FILE_SIZE_MB=600 RELAY_TEST_LARGE=yes go test -count=1 -run TestStreamLarge ./mineru)
(cd extensions/retrieval && python3 -B -m unittest discover)
(cd extensions/document-parser && python3 -B -m unittest discover)
(cd deploy/custom && python3 -B -m unittest discover)
sh extensions/workspaces/test.sh
```

检索测试需安装其 requirements.txt。空间验证需要本地缓存的 postgres:18-alpine。
