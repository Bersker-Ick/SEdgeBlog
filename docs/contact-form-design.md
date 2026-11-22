# 联系表单设计草案

状态：草案，未实现。本轮只记录数据模型与边界，不建表、不加接口、不进入发布包。写下来的目的是避免将来实现时改动既有契约字段——评论区已经按同一思路预留了 `provider` / `subject`。

## 要解决的问题

访客想联系博主时只有两条路：在文章下留言（公开、需要选一篇文章），或者翻页脚找邮箱（暴露地址、容易被爬）。原站用第三方表单服务，提交内容存在外部账号里。

需要的是：站内一页表单，提交即私信，内容只进博主的工作台、只通过已配置的 SMTP 发一封通知，不进发布包、不进搜索、不进 RSS。

## 为什么作为内容类型

表单页本身是一篇要发布的内容：有标题、有正文说明、有地址、有修订历史、能预览、能撤回。这些语义 `contents` 已经全部具备，另起一套页面模型只会重复权限、修订与发布流程。

所以：`kind = 'form'`，与 `post` / `page` / `link` / `moment` / `album` 并列。页面在构建期照常生成静态 HTML，字段定义随内容一起冻结在发布包里。

字段定义放在 `features.form`，而不是代码里：

```jsonc
{
  "kind": "form",
  "features": {
    "form": {
      "submitLabel": "发送",
      "successMessage": "已收到，我会尽快回复。",
      "fields": [
        { "key": "name", "label": "称呼", "type": "text", "required": true, "maxLength": 80 },
        { "key": "email", "label": "邮箱", "type": "email", "required": true, "maxLength": 254 },
        { "key": "topic", "label": "主题", "type": "select", "options": ["合作", "纠错", "其他"], "required": false },
        { "key": "message", "label": "内容", "type": "textarea", "required": true, "maxLength": 5000 }
      ]
    }
  }
}
```

`ContentFeaturesSchema` 需要新增这一项（受控枚举：`text` / `email` / `textarea` / `select` / `checkbox`）。字段数量、`key` 字符集、选项数量都要有上限，否则一张表单就能撑爆发布包。

## 提交记录

```sql
CREATE TABLE form_submissions(
  id TEXT PRIMARY KEY,
  form_id TEXT NOT NULL REFERENCES contents(id),
  form_revision INTEGER NOT NULL,      -- 提交时表单的修订号
  actor TEXT NOT NULL,                  -- 访客令牌哈希，不存 IP
  payload TEXT NOT NULL,                -- JSON：{key: value}
  state TEXT NOT NULL,                  -- new / read / archived
  created_at TEXT NOT NULL,
  handled_at TEXT
);
CREATE INDEX form_submissions_queue ON form_submissions(form_id,state,created_at);
```

两个刻意的选择：

- **`form_revision` 必存。** 修订是不可变的，所以这张表加这个数字就能还原「提交时表单长什么样」。博主后来改了字段、删了选项，旧提交仍然解释得通。只存 payload 不存修订号，改一次表单就会让历史提交变成一堆没有标签的键值。
- **不存 IP。** 与评论一致：`actor` 是访客令牌的哈希。反滥用靠限流与蜜罐，不靠留 IP。真需要排查时，`actor` 已经能关联同一访客的全部提交。

提交记录**永远不进 `ContentBundle`**。发布包里只有表单页与字段定义，`form_submissions` 不参与快照、不参与搜索索引、不参与任何导出给前端的接口。

## 接口

```
GET  /api/public/forms/:id            → { schema, enabled }      // 字段定义，供前端渲染校验
POST /api/public/forms/:id/submissions → 201 { receiptId }
```

提交走与评论相同的幂等约定：`operationId` 必填，首次 201、同载荷重试 200、异载荷 409。这样断网重试不会产生两条提交，也不会丢。

服务端按 `form_revision` 取出字段定义，逐项校验：未知 key 丢弃、必填缺失拒绝、超长拒绝、`email` 用与评论相同的地址校验、`select` 的值必须在该修订的选项里。**不信任前端校验**，前端那份只为即时提示。

## 反滥用

四层，都不需要第三方服务：

1. 蜜罐字段（与评论相同，隐藏输入必须为空）。
2. 每访客限流，复用 `rate_limits` 表：例如 3 次/小时、10 次/天。
3. 载荷上限：单次提交 JSON ≤ 32 KiB，字段数 ≤ 20，单字段 ≤ 5000 字。
4. 可选的人工确认：默认关闭；打开后新访客首次提交需在页面上再点一次（不引入验证码图片服务）。

不做：图形验证码、第三方风控。真被刷时先看限流是否够，再考虑加。

## 通知与工作台

- 提交成功后写一条 `form_notifications`（镜像 `reply_notifications` 的结构：`submission_id`、`state`、`attempts`、`error`），由调度器的一个 class 发送。HTTP 响应不等 SMTP——邮箱服务器超时不该让访客看到失败。
- 发送失败按 1/5/15 分钟退避，最多 3 次，与搜索推送同一套节奏；失败只记状态与错误码，不记邮件正文。
- 后台新增「表单提交」页：按表单筛选、标记已读/归档、删除、导出 CSV。权限沿用现有角色，不新增。
- 表单页本身仍受 `commentEnabled` 一类的站点开关约束；站点整体关闭互动时，接口返回 403 而不是静默失败。

## 保留期

默认保留 180 天，站长可改。过期清理挂在既有维护循环里（与 `Analytics.Maintain` 同频即可），删除前不通知。备份会包含提交记录，恢复后按同一策略继续计算保留期——恢复不该让已过期数据复活。

## 上线顺序

每一步都能单独上线、单独回滚：

1. 契约与表（`kind='form'`、`features.form`、`form_submissions`）＋后台编辑器里的字段编辑。
2. 公开接口（GET schema / POST submission）＋主题里的表单组件。
3. 通知队列与工作台列表。
4. 保留期清理与导出。

第 1 步之后表单页就能发布，只是还没法提交；这让内容可以先写、先审，不必等接口。

## 开放问题

- **附件**：暂不支持。要支持得先有上传配额与病毒扫描路径，那是另一件事。
- **多表单**：一个页面一张表。多张表会让「提交属于哪张表」在后台变得含糊。
- **回复**：只通知博主，不给访客回信。要做访客回信就得有地址验证，否则会变成转发器。
- **与评论的关系**：不复用 `comments` 表。评论是公开的、有审核状态机、进快照；提交是私密的、只进工作台。合表会让「哪些内容能公开」取决于一个布尔列，迟早出错。
