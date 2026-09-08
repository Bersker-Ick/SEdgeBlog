---
name: sedge-media
description: 在 SEdgeBlog 上传、插入、查询、转存和修复图片或其他素材，支持分块续传。
metadata:
  agent-api-version: "1"
---

先读取授权范围、存储策略和操作目录。已有素材用 sedge_search_assets 与 sedge_get_asset 获取当前状态；需要调整或转存时先检查 sedge_get_asset_references。
本机文件使用 sedge ai --config <file> upload <local-file> --operation-id <uuid> --storage-policy <id> --json 传送字节。operationId 固定保留。只把文件名和内容交给上传 API；不要把本机路径传成服务端路径。单独调用 sedge_begin_upload 只创建会话，不会上传本机字节。
CLI 上传中断时保留返回的会话 ID，用 --session <id> 和原 operationId 恢复同一文件。已收到的分块核对摘要并跳过，不能为不明结果重新创建整套上传。
多文件按原选择顺序登记结果，允许部分成功。素材尚在处理、扫描或上传时用 sedge_get_upload 和 sedge_get_asset_job 查询原会话和素材任务；获得可交付版本后才插入正文。失败文件保持明确待恢复项，不丢失先前草稿。
存储默认值改变不更改已有会话绑定。转存用 sedge_plan_asset_transfer，按计划预览和本人批准执行；不要自动批量替换旧文章 URL。
素材处理失败先读取原因和回执；授权内可用 sedge_retry_asset_job 重试同一任务。外部写入 unknown 先核对，不重复外发。
完成后核对素材版本、可读地址及实际文章引用；只收到上传会话或 job ID 时不能称文章插图已完成。
