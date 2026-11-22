# 开发准备工具

这里是输入检查和显式 OSS 测试工具，不是博客后端。依赖与锁文件独立保存，不要求现在安装全部应用依赖。

```sh
cd tools/preflight
npm ci --ignore-scripts
npm run inventory
npm run validate-fixtures
```

`inventory` 读取 `资料/补充/export2doc_*`，要求恰有一个导出目录；解析结果放在被忽略的 `.local/preflight/`。默认复用已保存的公开元数据并保留原抓取时间，不将缓存称作本次实时读取。

`node inventory.mjs --public-metadata` 根据 `.local/preflight/discovered-public-paths.json` 中已发现的现站路径重新读取公开元数据。列表来自首页三页中实际文章链接，不通过扫描猜测私有 URL。此工具不会导入数据库或发布文章。

已针对导出器的未加引号标题 `C语言 条件运算符 ?:` 增加有限的内存兼容，记录警告并保留原始文件；其他解析错误显式报告。媒体计数是语法提取的引用清单，不等于所有资源已下载、可用或授权。

`validate-fixtures` 检查合成评论的测试标志、ID、父子关系、对象归属和用例结构。它仅校验 fixture 结构；核心评论 API 的事务与故障行为由仓库根 `npm test` 中的隔离回归覆盖。

## 旧媒体复核

清单里的引用地址会随时间失效。复核工具只读探测，不下载、不上传、不改站点。在仓库根目录执行（脚本只用 Node 内置模块，不需要先装本目录依赖）：

```sh
npm run media:recheck                       # 读 .local/preflight/import-inventory.json
npm run media:recheck -- --urls urls.txt    # 或用一份地址清单（每行一个，或 JSON 数组）
```

不发送 Referer，并发 6，先 Range 取前 64 KiB；Range 失败再发一次普通 GET——2026-09-05 那轮审计的经验是部分图床对 Range 返回异常状态，直接换普通请求更接近浏览器行为。超时 15 秒。

每条地址给一个建议：`keep`（可用）、`replace`（404/410/424，需找回原件或换地址）、`restore-or-replace`（403/451，先确认控制权与授权）、`update-url`（3xx，跟随永久跳转改地址）、`retry-later`（5xx/429/超时）。建议只是分拣，方案由人定。

输出一份 markdown 汇总到标准输出，明细写到 `.local/preflight/media-recheck-<日期>.json`（`0600`）。报告含原始地址，不能进仓库。

## OSS 测试

本地测试需要用户提供的 RTF，默认路径为 `资料/补充/图片对象存储配置.rtf`。可用 `SEDGEBLOG_OSS_CONFIG_RTF` 指定其他本地路径。读取使用 macOS `textutil`，应用正式部署不依赖这个工具。

仅在已获授权的目标上显式执行：

```sh
node oss-smoke.mjs --write-test
```

测试使用官方 `ali-oss` SDK，写入一个 77 字节测试 PNG 到配置前缀下 `_sedgeblog_probe/<随机UUID>.png`，禁止覆盖；核对 SDK 读回内容、匿名 CDN 原图和 `!webp` 图片。结束时先核对对象的本次测试标记，再删除该对象并验证源站 404。没有修改 Bucket 或 CDN 设置。

日志只输出白名单配置、状态码、摘要与安全错误码。不要打开 SDK debug 或打印原始错误对象。密钥仅存在于原始 RTF 和进程内存，工具不额外生成明文 `.env`。

源站删除通过不等于主动清除了所有 CDN 缓存；这只是无敏感内容的小测试图。本轮成功结果保存在 `.local/preflight/oss-smoke-<UUID>.json`。
