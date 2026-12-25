# 个人知识库数量限制

在「系统管理 → 注册与访问」调整「限制每人创建的知识库数量」和「每人知识库上限」。首次部署需更新后端和前端。使用现有系统设置存储，无需数据迁移。后续修改随系统设置生效，无需重启。

| 配置键 | 默认值 | 规则 |
| --- | --- | --- |
| `tenant.kb_quota_enabled` | `true` | 关闭后停止拦截。重新开启时，关闭期间创建的库也计入总数 |
| `tenant.max_kbs_per_user` | `5` | 最小值为 1。调低上限保留全部已有库，仅限制后续新增 |

所有未删除工作空间中的正式库按创建账号合计。新建、复制配置以及克隆到新库均占用名额。删除库后释放名额。内部临时库、他人共享给本人的库及克隆到已有目标不占用新名额。

个人账号中仅 `users.is_system_admin` 豁免。工作空间 Owner、Admin 和 Contributor 均受限。原有角色检查继续生效。API Key 沿用官方工作空间级授权，创建的库没有个人创建者，不计入个人额度。启用本功能不会授予任何新的建库权限。

## 合并上游时的检查

- 保留 `internal/container/container.go` 中的 `NewKnowledgeBaseRepositoryWithQuota`。普通创建、配置复制和克隆应通过注入的 `KnowledgeBaseRepository.CreateKnowledgeBase` 写入。新入口需保留可信的创建者。仅内部服务可标记临时库。
- [配额逻辑](../../internal/application/repository/knowledgebase_quota.go)在同一事务内锁定用户行、跨空间统计、调用官方写入方法。使用 PostgreSQL 默认的 READ COMMITTED 隔离级别。直接建库和复制超限返回 HTTP 409、业务码 2500 及 used 和 limit。异步克隆超限在进度中标记失败并停止重试。
- 保留系统设置注册、正整数校验、后台分组和语言文件中的两项文案。合并后检查新增的上游设置键及错误码是否重名。
- 在仓库根目录用已有开发环境运行以下测试。默认使用临时 SQLite。PostgreSQL 测试沿用项目的 `progressTestDB`，只在专用测试库 `weknora_task_progress_test` 设置 `WEKNORA_TEST_POSTGRES_DSN`，每个用例使用独立 schema。并发测试从 4 个库开始，两个空间共提交 16 个请求，预期仅 1 个成功。

```sh
go test -count=1 -run '^TestKBQuota' ./internal/application/service ./internal/handler
(cd frontend && node --import tsx --test src/views/system/*.test.ts src/i18n/localeKeyAudit.test.ts)
```
