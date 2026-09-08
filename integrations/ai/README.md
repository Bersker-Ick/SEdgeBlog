# 通过 AI 管理 SEdgeBlog

在后台「AI 连接」为所用客户端创建一份授权，选择需要操作的内容、功能和有效期。复制页面显示的实例 ID，并将一次性交付的令牌保存到本机私有文件。

## 配置连接

复制 [profile.example.json](profile.example.json) 到本机配置目录。修改站点地址、实例 ID 和凭据文件位置；相对凭据路径以配置文件所在目录为基准。配置和凭据均设为仅本人可读写，例如：

```sh
chmod 600 ./profile.json ./agent-token
sedge ai --config ./profile.json context --json
sedge ai --config ./profile.json capabilities --json
```

地址使用站点 HTTPS origin，例如 `https://blog.example.com`，不带路径。隔离本机测试允许 `http://127.0.0.1:端口`。后续发现实例 ID 改变时，应先向站点所有者核对，再更新配置。

在支持 STDIO MCP 的客户端中添加服务器：

```json
{
  "mcpServers": {
    "sedge": {
      "command": "/path/to/sedge",
      "args": ["mcp", "--stdio", "--config", "/path/to/profile.json", "--profile", "default"]
    }
  }
}
```

远程 Streamable HTTP MCP 地址为 `https://站点/mcp`。客户端支持的认证方式、账号和权限以站点授权页面为准。令牌通过客户端的凭据设置提供，不写进提示词或 skills。

## 执行任务

将 [skills](skills/) 中所需技能文件夹复制到客户端支持的技能目录。十个技能分别处理连接、写作、发布、素材、审核、配置、统计、诊断、备份恢复和系统/主题更新。它们根据当前账号返回的能力工作；需要更多权限时回到后台调整授权。

也可以使用 CLI。先查询 `capabilities`，找到操作的 `name` 和 `inputSchema`。把输入保存在 JSON 文件中：

```sh
sedge ai --config ./profile.json call <operation-name> --input ./input.json --json
sedge ai --config ./profile.json operation get <operation-id> --json
```

读取长正文时，`content.get` 的 `includeBody` 返回正文页和 `bodyPage`；按 `nextOffset` 续页并始终带上首个响应的 `revision`。默认每页 8192、最多 16384 个 Unicode 字符，`nextOffset` 为空表示读完；编辑前完整拼接原文。修订比较分别查看 `beforeBodyPage`、`afterBodyPage`。

`--input -` 从标准输入读取。写入输入的 `operationId` 必须保留；超时后先用原 ID 查询回执，避免重新发起同一项工作。输入不匹配 schema 时查询能力目录后修正，不省略修订字段来覆盖别人的修改。

上传本机文件：

```sh
sedge ai --config ./profile.json upload ./picture.png --operation-id <uuid> --storage-policy <policy-id> --json
```

上传中断时，使用错误中返回的会话 ID 加上 `--session <id>`，保留原操作 ID、文件和存储策略。上传返回处理中状态时继续查询原素材任务；获得可交付版本后再插入文章。多个文件按原顺序完成并记录对应关系。

发布、公开回复和敏感配置先准备具体计划。本人在后台查看并批准后，AI 使用原计划继续执行。普通草稿保存按已授予的权限直接完成。任务结束时可在后台查看操作记录，或撤销不再使用的授权。

同一站点的 HTTP 与 MCP 请求共用持久额度：每个授权每分钟 1200 次、每个账号每分钟 2400 次。收到 HTTP 429 时按 `Retry-After` 等待，不换授权绕过。

系统与主题更新使用 [`sedge-update`](skills/sedge-update/SKILL.md)。先在后台为该连接明确授权来源、版本类别、渠道及流量预算，再检查、下载和准备计划；安装、来源变更与修复仍需本人批准。操作中保留原回执，核心停止响应时由适配 CLI 使用私有进度句柄续查。服务器接管与恢复步骤见[更新指南](../../docs/online-update-guide.md)。

## 维护分发包

在仓库根运行 `npm run check:ai`，检查 manifest 中的精确技能集合、操作依赖和文件摘要。修改技能或其 references 后，先核对共享操作目录，再执行：

```sh
python3 integrations/ai/tools/check-bundle.py --write-digests
python3 integrations/ai/tools/test-check-bundle.py
python3 integrations/ai/tools/package-bundle.py --output .local/exports/sedge-ai.zip
```

输出文件必须不存在；打包不会覆盖旧包。ZIP 使用明确清单收集文件，不包含本机配置或令牌。更新博客不会自动更新客户端技能目录，客户端按需替换技能；实际授权始终以站点返回的能力为准。
