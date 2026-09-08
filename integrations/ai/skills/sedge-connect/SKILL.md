---
name: sedge-connect
description: 连接或切换 SEdgeBlog 实例，检查账号权限、配置和可用功能。
metadata:
  agent-api-version: "1"
---

使用用户选定的 profile。通过 MCP 的 sedge_get_context 与 sedge_list_capabilities，或 CLI 的 context 与 capabilities，读取实例身份、账号和实际授权。后续只调用目录中出现的操作，并按其 inputSchema 构造输入。
首次配置由本人从后台复制实例 ID、创建限定权限的令牌并存入权限为 600 的凭据文件。不要要求本人把令牌粘贴进聊天；不读取凭据内容或加入工具参数。
配置文件明确指定 url、instanceId、credentialFile。CLI 使用 sedge ai --config <file> --profile <name> context --json；MCP 使用 sedge mcp --stdio --config <file> --profile <name>。文件位置来自用户或客户端配置，不猜测另一套实例。
身份不符、认证失败或发生重定向时停止该连接；向本人说明需要核对的实例或授权。普通连接失败不切换为恢复身份。
完成一次身份与能力查询后，说明当前账号能够完成的用户任务。任务需要的能力缺失时具体指出，并让本人在后台调整授权；不通过旧管理 API 绕过。
