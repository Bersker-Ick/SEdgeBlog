# Node → Go 兼容基线

这些工具仅创建合成数据，不读取现有实例数据库、私有资料或生产秘密。请从仓库根目录运行。

## 导出

```sh
node --import tsx tools/migration/export-baseline.ts
```

输出在 `tests/fixtures/migration/node-baseline/`，也可以通过最后一个参数指定临时输出目录。

- `schema.sql`、`sqlite-master.json`、`database.json`：调用真实 `openDb(':memory:')` 后的完整结构、索引、外键、迁移版本与 PRAGMA。文件数据库应使用 WAL；内存库报告的 `journal_mode=memory` 不是生产配置。
- `production-default-seeds.json`、`app-seeds.json`：清空提供商与 SEDGE 环境后，`openDb` 和 `createApp` 的默认记录，不含管理员或会话。种子时间固定为 `2026-01-01T00:00:00.000Z`；新安装应换成真实初始化时间。Node 现有默认中硬编码的 legacy OSS 配置仍按来源保留，Go 新安装是否使用该默认由集成明确决定，不能误当作已配置可用存储。
- `initial-seeds.json`：仅 `openDb` 后的默认记录，不含 `ensureExtensions` 的插件默认值。
- `seed-generation-rules.json`：列出必须在每个新实例重新生成的 analytics site ID、epoch、随机 secret 和 ops instance ID。种子使用明确合成占位以保证可重复；绝不能把这些占位当作生产秘密或实例身份。
- `routes.json`：真实 Hono 注册顺序，包括 ALL 中间件和重复处理器；`endpoints.json` 按 method/path 去重，附 AST 源码位置。动态路径源码位置以通配前缀匹配，属于来源候选，不冒充逐个 handler 的唯一位置。
- `contracts.json`：所有运行时导出的 Zod schema。`requires-runtime-validation` 显式标出 JSON Schema 无法表达的规范化与自定义验证；异常用 `not-representable` 记录，不能当作导出成功。
- `type-only-contracts.json`：没有运行时 Zod 对象的导出 interface/type，保留来源声明；这些不是生成的 JSON Schema。
- `synthetic-dataset.json`：独立合成账号、禁用密码、会话及文章，专用于测试。随机标识和会话每次生成，不能用于默认种子或真实登录。
- HTTP 与契约向量：保留 Node 的真实响应与校验结果。静态 HTTP 向量只有代表场景，不能代替完整业务验收。

schema、默认种子可重复字节生成；合成账号/会话与 HTTP 向量包含生成时刻和随机标识。`inventory.json` 记录当前文件摘要。

运行 `node --import tsx tools/migration/verify-baseline.ts` 可验证两次生成的 schema/默认种子字节相同、完整 SQL 可重建、种子外键和数据库完整性、没有默认账号及所有路由均有来源位置。

## 真实 HTTP 差分

```sh
node --import tsx tools/migration/http-differential.ts
```

启动独立子进程，通过真实 loopback HTTP 请求 Node，覆盖健康、匿名认证拒绝、密码登录、会话、内容新建与读取、修订更新与冲突、写作幂等回放与请求冲突、操作回执和历史修订。进程与临时 SQLite 在结束时清理。未设置候选地址时只验证 Node 驱动本身，不宣称 Go 对齐。

对 Go 测试先准备一个不存在的临时数据库路径：

```sh
node --import tsx tools/migration/http-differential.ts --prepare /tmp/sedge-candidate-test.sqlite
```

将待测 Go 核心指向该合成库并在本机监听，再运行：

```sh
SEDGE_TEST_BASE_URL=http://127.0.0.1:3100 \
SEDGE_TEST_REPORT=/tmp/sedge-http-differential.json \
node --import tsx tools/migration/http-differential.ts
```

只能将候选地址指向一次性测试实例：测试会真实登录并写文章。每次候选运行必须使用重新生成的数据库，不能对生产、朋友的实例或已有资料库执行。准备命令拒绝覆盖已有文件。

比较 JSON 响应、状态码与选定响应头；随机 UUID 通过有序别名保持引用关系，时间与 CSRF 以明确规则归一。写作重放另外要求同一服务内回执逐字段完全相同。原始令牌和密码不写入差分报告；准备命令输出的密码明确为公开合成测试凭据。

## Go 契约生成与差分

```sh
node --import tsx tools/migration/export-go-contracts.ts
cd apps/core-go
go test ./internal/contracts
```

生成全部 49 个运行时 schema 的有序规则图与 Node golden。`go-bindings.lock.json` 锁定已人工移植的 refine、superRefine、preprocess、transform 和 overwrite 来源摘要，源码变更会使生成失败，必须核对 Go 绑定后更新。不能把未知规则作为无操作处理。

`contracts.Parse` 返回标量、数组或 `cryptox.OrderedObject`；`ParseObject` 要求对象；来自 HTTP 的原始 JSON 应使用 `DecodeJSON`，保留属性顺序、数字和未配对 UTF-16 代理项。摘要和数据库正文使用 `cryptox.EncodeLegacyJSON`，不能对 OrderedObject 直接使用标准 JSON 序列化。`Plain` 供普通 HTTP 响应递归转换；直接传 Go map 的调用无法恢复原始 JSON 的 record 属性顺序。

锁定的 Zod 4.5.4 字符串 min/max 按 Unicode code point 计数；原项目手写 `boundedThemeOptions` 仍按 UTF-16 单元计数，两者分别保留。URL 主机使用 IDNA 检查，并覆盖 WHATWG 的短 IPv4、八进制／十六进制 IPv4、百分号主机和空用户信息行为。测试还涵盖错误详情、严格字段、自定义跨字段规则、菜单层数、主题资源限额、数值强转与写作规范化。
