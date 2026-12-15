# Get Out 123 · 前后端接口契约 v1

> 本文件是**唯一**的前后端边界。前端只调这里列出的端点，后端只实现这里列出的端点。
> 任何新增端点必须先改本文件。

## 通用约定

- 所有接口前缀 `/api/`，JSON in / JSON out，UTF-8。
- 成功：HTTP 200 + 业务体。失败：HTTP 4xx/5xx + `{"error":{"code":"...","message":"...","hint":"..."}}`。
- 时间一律 RFC3339 带 `+08:00`；时长一律**秒**（整型）；体积一律**字节**（int64）。
- 前端零外部依赖，不引 CDN，图标使用内联 SVG。

## 1. 状态

### `GET /api/status`
总览页轮询（前端每 1 秒调一次，后端必须轻量、不得触发网络请求）。
```json
{
  "serverTime": "2026-12-12T11:30:00+08:00",
  "clock": {
    "synced": true,
    "offsetMs": 31,
    "lastSyncAgo": 12,
    "sources": [{"host": "ntp.aliyun.com", "ok": true, "rttMs": 18}]
  },
  "window": {
    "inWindow": false,
    "start": "02:00",
    "end": "09:00",
    "remainSec": 0,
    "nextStartInSec": 52000,
    "phase": "idle"
  },
  "account": {"loggedIn": true, "nickname": "131****5359", "used": 173845957878, "total": 2199023255552},
  "disk": {"path": "D:\\123取回", "free": 1900000000000, "total": 2000000000000},
  "queue": {"waiting": 328, "downloading": 3, "done": 0, "failed": 0,
            "totalBytes": 42000000000, "doneBytes": 0, "speedBps": 13000000},
  "autoPick": {"enabled": true, "parent": "0", "repeat": true, "state": "done",
               "last": "2026-12-13T02:03:41+08:00",
               "result": {"total": 28, "freeCount": 3, "blockedCount": 24, "unknownCount": 1,
                          "tasksCreated": 3, "skippedExisting": 0, "bytes": 22600000000,
                          "startedAt": "2026-12-13T02:00:05+08:00",
                          "finishedAt": "2026-12-13T02:03:41+08:00", "error": ""}}
}
```

**`autoPick` 是「夜间自动取回」的状态**，随 status 一起回来 —— 界面轮询 status 就能看到执行进度与上次结果，不用额外请求。
- `state`：`idle` / `running` / `done`
- `result` 只在跑完过一次后才有；`error` 非空表示这次执行失败
- `parent` 是要自动预检的目录 parentId（`"0"` = 云盘根目录）
- `repeat=true` 表示每天执行一次；`false` 表示只执行一次

`phase` 取值：`idle` | `scanning` | `waiting_window` | `downloading` | `paused` | `stopping`

**`window` 三个字段的语义必须按此实现（易错处，单测要锁住）**：

| 字段 | 窗口内（02:00–08:59:59） | 窗口外 |
|---|---|---|
| `inWindow` | `true` | `false` |
| `remainSec` | 距 09:00 的秒数 | `0` |
| `nextStartInSec` | **`0`**（已在窗口内，不要再报「距下一个 02:00」） | 距下一次 02:00 的秒数 |

历史上这里错成「窗口内也返回距明天 02:00」，前端就会显示「距下次闲时 17 小时」而实际正在免费时段——**这是用户最容易看错的显示**。

## 2. 登录

### `POST /api/login/qr/start`
```json
{ "uniID": "...", "qrPng": "data:image/png;base64,...", "expireSec": 300 }
```

### `GET /api/login/qr/poll?uniID=xxx`
```json
{ "status": 0, "loggedIn": false }
```
`status`：0 等待扫码 / 1 已扫码待确认 / 2 已取消 / 3 已登录 / 4 已失效

### `POST /api/login/token`
手工粘贴 token 兜底：`{"token": "eyJ..."}` → `{"ok": true, "nickname": "..."}`

### `POST /api/logout`
`{"ok": true}`

## 3. 云盘文件

### `GET /api/files?parentId=0&page=1&limit=100`
```json
{ "parentId": "0",
  "items": [{"fileId": 123, "name": "毕业典礼.mp4", "size": 2254857830,
             "type": 0, "etag": "md5", "s3keyFlag": "231-0"}],
  "total": 28, "next": "-1" }
```
`type`：0 文件 / 1 文件夹。`next` 为 `"-1"` 表示无下一页。

### `GET /api/traffic`
查流量余额（内部用 `POST /b/api/file/download/traffic/check` 的 `fids:[0]` 探针）。
```json
{ "available": true, "balance": 0, "isIdleFreeTime": false,
  "buyUrl": "https://www.123pan.com/",
  "checkedAt": "2026-12-13T14:10:00+08:00" }
```

- `available:false` 表示查不到（未登录 / 接口异常）→ **前端不要显示余额卡，也不要把 balance 当 0 展示**。
- 余额**缓存 60 秒**；`?refresh=1` 强制刷新。
- `isIdleFreeTime` 是"当前是否在闲时窗口"，前端文案要据此区分。
- `buyUrl` 指向 **123 官方**购买入口。只在"余额不足"这类中性场景给用户一个去处：
  **本工具不提供流量、不代购、不跳中间页、不从中获利**，只负责取回用户自己的文件。
- 余额单位是**字节**（`balance:0` 表示 0 字节），显示时要换算。

### `POST /api/files/precheck`
批量预检「这些文件现在能不能免费下」。请求体与 `estimate` 相同（`files` 必带 + `parentId`）：
```json
{ "files": [{"fileId": 23769484, "name": "路由器固件", "size": 131977292, "type": 1}],
  "parentId": "0" }
```
→
```json
{ "available": true, "isIdleFreeTime": false, "balance": 0,
  "items": [
    {"fileId": 23769484, "name": "路由器固件", "size": 131977292,
     "isBlocked": true, "needPay": 131977292, "free": false,
     "etag": "d41d8cd98f00b204e9800998ecf8427e", "s3KeyFlag": "1000-0", "parentId": 0}
  ],
  "summary": {"total": 1, "freeCount": 0, "blockedCount": 1, "unknownCount": 0,
              "needPayTotal": 131977292} }
```

- **一项一次请求**：123 的 `traffic/check` 批量不可靠（传多个 fid 时 `clientFileSize` 只等于其中一个），
  所以后端逐个查，每项之间至少隔 **200ms**。
- **文件夹可以直接预检**：传 `type:1` 的目录条目时，123 会返回该目录的总大小，**不需要先展开**。
- **`items[]` 必须带回 `etag` / `s3KeyFlag` / `parentId`**：前端「全选可免费」时，列表分页之外的条目
  手上没有这三个值。少了它们建出来的任务 `etag` 为空，断点续传的 meta 校验（fileId+size+etag）会失效。
  后端在 `precheckAll` 模式下从列目录结果直接带出；`files` 模式下若 hint 里缺，会按 `parentId`
  列**一次**目录补齐（缺字段给空串/0，不会把整条丢掉）。
- 单项失败（超时/限流）**不中断整批**：该项 `isBlocked` 为 `null` 并带 `error`，`summary.unknownCount` 计入。
- `free = isIdleFreeTime && !isBlocked`。**非闲时时 `free` 一律 false**。
- **一次最多 200 项**，超过返回 `409 TOO_MANY_TO_CHECK`（200 项 ≈ 40 秒，再多用户等不了）。

**整个目录预检（分页）**：把 `files` 换成
```json
{ "parentId": "0", "precheckAll": true, "limit": 200, "offset": 0 }
```
后端按 `parentId` 列出该目录全部条目（文件+文件夹），只预检 `[offset, offset+limit)` 这一段，
响应多一个 `page`：
```json
{ "page": {"offset": 0, "limit": 200, "hasMore": true, "scanned": 456} }
```
- **`summary.total` 是该目录的总条目数（456），不是本页长度（200）**；
  `summary` 里的 `freeCount / blockedCount / unknownCount / needPayTotal` **只统计本页**，
  前端要自己跨页累加。
- `page.scanned` 也是目录总条目数，等于 `summary.total`；`limit` 上限仍是 200。

> ⚠️ **`isBlocked` 的语义（最容易误用）**：**非闲时**（`isIdleFreeTime:false`）时 123 的
> `isBlocked` **恒为 true**——它只回答"现在能不能免费下"。所以 `isBlocked:true` 只有在
> `isIdleFreeTime:true` 时才意味着"这个文件不符合免费条件（非本人首传）"。
> 非闲时看到一整片 `isBlocked:true`（`blockedCount` 很大）**不是 bug**，界面必须说成
> 「现在不在闲时」而不是「这些文件都不能下」。

### `POST /api/files/estimate`
```json
{ "files": [{"fileId": 123, "name": "毕业典礼.mp4", "size": 2254857830,
             "type": 0, "etag": "md5", "s3keyFlag": "231-0"}],
  "parentId": "0", "includeFolders": true }
```
→
```json
{ "fileCount": 0, "totalBytes": 0,
  "byCategory": {"video": 0, "image": 0, "doc": 0, "archive": 0, "other": 0},
  "scanning": true }
```

> **`files` 必带**：123 没有「按 fileId 查详情」的接口，后端无法只凭 id 反查名字与大小。
> 前端把列表页拿到的条目**原样带上**即可；`parentId` 为可选兜底（只给 fileIds 时按该目录查）。
> 文件夹条目（`type: 1`）后端会递归统计其下所有文件。
>
> **本接口是异步的**：目录多时递归统计要几十秒（123 的 `file/list` 限速 3 req/s），
> 同步做必然超时。因此请求**立即返回** `scanning:true`，真实结果从
> `GET /api/files/scan-progress` 的 `result` 取。
> 已经在扫描时**不返回 409**，同样返回 `200 + scanning:true`（复用同一次扫描）。
> 返回体里的 `fileCount/totalBytes/byCategory` 在 `scanning:true` 时一律为 0，仅作占位。

### `GET /api/files/scan-progress`
扫描期间轮询：
```json
{ "done": 1234, "total": 4200, "bytes": 42600000000, "finished": true,
  "result": { "fileCount": 4200, "totalBytes": 42600000000,
              "byCategory": {"video":0,"image":0,"doc":0,"archive":0,"other":0} },
  "error": "" }
```

- `finished:false`：`result` 为 `null`（还没扫完），`error` 为空串。
- `finished:true` 且扫描成功：`result` 有值，`error` 为空串。
- `finished:true` 且扫描失败：`result` 为 `null`，`error` 是**能直接显示给人看的话**
  （例如「123 接口返回 429（限流），扫描中断，请稍后重试」）。前端必须展示这个 `error`。

## 4. 任务

### `POST /api/tasks`
```json
{ "files": [{"fileId": 123, "name": "毕业典礼.mp4", "size": 2254857830,
             "type": 0, "etag": "md5", "s3keyFlag": "231-0"}],
  "parentId": "0", "destPath": "D:\\123取回", "preserveStructure": true }
```
→ `{ "created": 328, "skipped": 0, "needBytes": 42000000000, "freeBytes": 1900000000000 }`

> **体积扫描结果复用**：后端会缓存最近一次体积扫描的**文件级列表**（只留在后端内存，
> 不会通过 `/api/files/scan-progress` 吐给前端）。当 `files` 的选择集指纹一致
> （选中的 fileId 集合 + `includeFolders` 都相同）且缓存**不超过 10 分钟**时，
> `POST /api/tasks` 直接用缓存建任务并秒回，不再走一遍同样量级的递归。
> 指纹不一致、缓存过期或没有扫描记录时，仍走同步递归。
> 体积扫描进行中创建任务返回 `409`（`error.code=BUSY`，message 为中文）。

> `files` 必带（理由同上）。空目录/不可识别条目计入 `skipped`，不中断整批。

### `GET /api/tasks?status=all`
```json
{ "items": [{ "id": "t_001", "fileId": 123, "name": "毕业典礼.mp4",
  "size": 2254857830, "doneBytes": 1073741824, "status": "downloading",
  "attempts": 1, "error": "", "path": "D:\\123取回\\毕业典礼.mp4",
  "updatedAt": "2026-12-12T11:30:00+08:00" }],
  "summary": {"waiting": 328, "downloading": 3, "done": 0, "failed": 0} }
```
`status`：`waiting` | `waiting_window` | `downloading` | `verifying` | `done` | `failed` | `skipped`

### `POST /api/tasks/{id}/pause` · `/resume` · `/retry` · `/skip`
→ `{"ok": true}`

`/retry` 可选 body：`{"allowPaid": true}`

- `allowPaid:true` 表示**用户对这个任务的显式授权**：允许扣 123 自用下载流量，
  即使不在闲时也下；同时清空重试次数与冷却、状态回 `waiting`。
- 不带参数时保持原行为（清次数与冷却，**不改 `allowPaid`**）。
- **没有任何自动设置路径**：只有用户传 `true` 才会置位，任务行会带 `allowPaid:true` 以便界面标注。

### `POST /api/tasks/clear-all`
清空**所有**任务（不只是已完成的）。
```json
{"removed": 456, "aborted": 3, "partsDeleted": 456, "partsFailed": 0}
```

语义（严格按这个来）：
1. **先停**：让在途下载立刻中断，并等待 worker 真的退出（最多等 15 秒）；
2. **删断点**：只删**未完成**任务自己的 `<文件>.gout123.part` 与 `.gout123.part.meta`；
3. **保留成果**：已 `done` 的任务，其最终文件**一律不删**，只移除任务记录；
4. **清列表**：所有任务从 store 移除。

- `aborted`：被中断的在途任务数。
- `partsDeleted`：删掉的 `.part` 文件数。
- `partsFailed`：删除失败的次数（权限/占用）。单项失败不中断整批，会记日志。

> ⚠️ **绝不能删已完成的最终文件**。用户点的是「清空任务列表」，不是「删我的文件」。
> 删断点时只按 `任务路径 + 后缀` 精确定位，**不按目录扫描**——同目录里别人的 `.part` 一个都不碰。

### `POST /api/tasks/clear-done`
→ `{"removed": 12}`

## 5. 设置

### `GET /api/settings`
> `loggedIn` 的含义是「**token 已知有效**」，不是「本地存着一个 token」。
> 有 token 但已知过期时 `loggedIn:false` 且 `tokenState:"expired"`。
> `tokenState` 取值：`valid`（有效）/ `expired`（曾登录但已失效，需重新扫码）/ `none`（从未登录或已退出）。
```json
{ "destPath": "D:\\123取回", "concurrency": 2, "preserveStructure": true,
  "tokenMasked": "eyJhbGci...****", "loggedIn": true,
  "autoStart": true, "verifyMd5": false }
```

### `PUT /api/settings`
允许字段：`destPath`、`concurrency`(1-4)、`preserveStructure`、`autoStart`、`verifyMd5`
→ `{"ok": true}`

### `POST /api/settings/clock/sync`
→ `{"ok": true, "offsetMs": 31, "sources": [...], "serverTime": "..."}`

### `GET /api/fs/list?path=D%3A%5C`
内置目录浏览器（`path` 为空时返回**用户视角**的第一层）：
```json
{ "path": "", "parent": "",
  "roots": [
    {"name": "我的文件 · 存储空间1", "path": "/vol1/1000", "kind": "home"},
    {"name": "我的文件 · 存储空间4", "path": "/vol4/1000", "kind": "home"},
    {"name": "应用文件夹", "path": "/vol1/@appshare", "kind": "app"},
    {"name": "/vol2/备份", "path": "/vol2/备份", "kind": "granted"},
    {"name": "C:", "path": "C:\\", "kind": "drive"}
  ],
  "homeCandidates": ["/vol1/1000", "/vol4/1000"],
  "downloads": ["/vol1/1000/Downloads"],
  "dirs": [{"name": "照片", "path": "/vol1/1000/照片"}] }
```

`roots[].kind` 四种取值，前端按此做分支：

| kind | 含义 | 注意 |
|---|---|---|
| `home` | 我的文件（`/vol<N>/<uid>`） | **大概率不可写**（应用是独立用户，飞牛为 Windows ACL） |
| `app` | 应用文件夹（`@appshare`） | — |
| `granted` | 用户已授权给本应用的目录（来自 `TRIM_DATA_ACCESSIBLE_PATHS`） | **可写，应优先展示/mark** |
| `drive` | Windows 盘符 | 仅桌面版 |

- `homeCandidates`：给「主目录」快捷按钮用；`downloads`：给「下载」快捷按钮用。**前端不得自行拼路径**。
- 卷号由挂载顺序自动分配，**不得硬编码 `/vol1`**；卷名统一写「存储空间N」。
- 过滤 `@` / `.` 开头目录、`cdrom0`、非数字后缀的 `vol0x`。
- 只列目录，不列文件；跳过无权限目录，不报错。

### `POST /api/fs/check`
`{"path": "D:\\123取回"}` →
```json
{ "ok": true, "exists": true, "writable": true,
  "freeBytes": 1900000000000, "totalBytes": 2000000000000,
  "message": "" }
```
`ok=false` 时 `message` 必须是人话（例如「该目录不可写，请换一个位置」）。

### `POST /api/fs/mkdir`
`{"path": "D:\\123取回"}` → `{"ok": true}`

### `GET /api/fs/authorized`
**用户已授权给本应用的目录**（飞牛开放 API `trim.file.getUserAccessibleFolders` + `trim.file.checkUserACL` + `trim.file.convertPath`）。
这是飞牛上「真正能选、且选了就能写」的目录来源。

```json
{
  "available": true,
  "authorized": [
    { "path": "/vol2/1000/项目A", "semanticPath": "存储空间2/我的文件/项目A",
      "readable": true, "writable": true, "deletable": false, "kind": "granted" }
  ],
  "shared": ["/vol1/@appshare/getout123/data"]
}
```

- `available`：开放 API 是否可用（仅 fpk 环境为 true）。**桌面版恒为 `false`，前端据此回退到 `/api/fs/list`**，不得返回 5xx。
- `semanticPath` 是给用户看的语义化路径，**界面必须显示它，不要显示 `/vol2/1000`**。
- `authorized` 只保留 `readable:true` 的条目；`writable` 决定能否直接落盘。
- `shared` 来自 `TRIM_DATA_SHARE_PATHS`，永远可写。

## 6. 其它

### `GET /api/version`
`{"version": "1.0.0", "platform": "windows", "build": "dev"}`

### `POST /api/app/quit`
桌面版专用，退出进程：`{"ok": true}`（fpk 版返回 403，由应用中心管理）

## 错误码

| code | 含义 | 前端提示 |
|---|---|---|
| `NO_LOGIN` | 未登录 | 引导去扫码 |
| `TRAFFIC_5113` | 自用下载流量不足（非闲时） | 告知「现在不在闲时，任务已挂起等 02:00」 |
| `NOT_ELIGIBLE` | 文件不在免费范围（**窗口内**收到 5113） | 「该文件不在免费范围：123 只对「本人首次上传」的文件免费，转存或他人先传过的文件即使闲时也扣自用流量」。**任务已终止重试**，需用户手动重试或换文件 |
| `RISK_CONTROL` | 触发 123 风控 | 给出「在浏览器登录一次或改密码」的指引 |
| `NOT_IN_WINDOW` | 当前非闲时 | 同上 |
| `DISK_FULL` | 空间不足 | 显示缺多少 |
| `BAD_PATH` | 路径不可用 | 显示 hint |
| `INSUFFICIENT_TRAFFIC` | 已授权扣流量但余额不足 | 「下载流量不足：这个文件需要 X，你当前余额 Y。请前往 123 云盘官网「商品中心」购买流量后再试」 |
| `PAID_DOWNLOAD_FAILED` | 已授权扣流量且余额够，但 123 仍拒绝 | 「123 未接受扣流量下载（余额充足但接口仍返回 5113）」。**当前 123 没有公开的付费参数**，这种情况需要在官网网页端试一次或反馈日志 |
| `SIGN_CHANGED` | 接口签名/格式变更 | 「123 接口已变更，等更新」 |

> **`TRAFFIC_5113` 在窗口内和窗口外是两码事**：
> - **免费时段外**（02:00–09:00 之外）返回 → 表示"现在不在闲时"，任务挂起等下一个 02:00。
> - **免费时段内**返回 → 表示**该文件不符合免费条件**（非本人首传 / 转存 / 他人先传过），
>   后端会转成 `NOT_ELIGIBLE` 并**终止重试**（状态 `failed`），因为等到下个窗口结果完全一样。
