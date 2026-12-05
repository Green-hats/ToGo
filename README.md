# ToGo

用 Go 写的待办清单：**MyGo 桌面端 + Go 云服务**，支持联网同步、云端记忆、语音输入，以及 AI 自动解析并填入任务字段。

```
ToGo/
├── app/       MyGo 桌面应用（Go 后端 + TypeScript 前端，WKWebView 显示）
├── server/    ToGo 云服务（单文件二进制 + SQLite）
├── parser/    AI 解析器（桌面端和云端共用同一份代码）
└── shared/    两端共享的数据模型与同步协议
```

---

## 做了什么

| 能力 | 说明 |
| --- | --- |
| **一句话建任务** | 输入或说出「明天下午三点跟张总开会 #工作 紧急」，AI 拆成标题 / 截止时间 / 优先级 / 标签 / 清单，**先给你确认再入库**。 |
| **语音输入** | 按 ⌘⇧D 或点麦克风说话，页面录音 → 转成 16 kHz PCM → 上传 → DeepSeek ASR 出文字 → 自动进入解析。 |
| **联网同步** | 多设备增量同步；离线照常读写，联网后自动补传。删除是墓碑，会同步到每台设备。 |
| **云端记忆** | AI 从你的话里提炼偏好 / 约定 / 事实（「会议提前十分钟提醒」），存下来跟着任务一起同步，下次解析自动带上。 |
| **离线可用** | 不登录也能用，AI 走本机规则解析；登录后才同步、才用云端模型。 |
| **系统提醒** | 到点弹系统通知，点通知回到任务列表。 |
| **三种视图** | 清单（按今天/明天/以后/过期分组）、看板（拖动改状态）、记忆。 |

---

## 快速开始

### 1. 跑起来（开发模式）

```bash
cd app
bun install          # 第一次
bun run dev          # 启动应用，改前端即时热更新
```

> 需要 Go 1.27+、Bun。MyGo 不用 cgo，也没有 C 工具链依赖。

### 2. 部署云服务

```bash
cd server
go build -o togo-server ./cmd/togo-server
```

```bash
# 最小可用：AI 用内置规则解析，语音不启用
TOGO_SECRET="换成一段随机字符串" \
TOGO_DB="/var/lib/togo/togo.db" \
./togo-server -addr :8080
```

接上 DeepSeek（推荐，一个 key 同时给 AI 和语音用）：

```bash
export TOGO_SECRET="$(openssl rand -hex 32)"
export TOGO_AI_API_KEY="sk-..."        # DeepSeek 的 key
export TOGO_ASR_API_KEY="$TOGO_AI_API_KEY"

./togo-server -addr :8080 -db /var/lib/togo/togo.db
```

启动日志会告诉你这个部署能做什么：

```
level=INFO msg="analyzer" model=deepseek-flash endpoint=https://api.deepseek.com
level=INFO msg="transcriber" endpoint=https://api.deepseek.com protocol=deepseek
level=INFO msg=listening addr=:8080 db=/var/lib/togo/togo.db
```

**全部环境变量：**

| 变量 | 默认 | 说明 |
| --- | --- | --- |
| `TOGO_ADDR` | `:8080` | 监听地址 |
| `TOGO_DB` | `togo.db` | SQLite 文件路径 |
| `TOGO_SECRET` | 随机生成 | 签发会话 token 的密钥。**不设的话每次重启都要重新登录** |
| `TOGO_OPEN_SIGNUP` | `false` | 是否允许陌生人注册 |
| `TOGO_SIGNUP_TOKEN` | 空 | 注册口令（关闭公开注册时用） |
| `TOGO_AI_BASE_URL` | `https://api.deepseek.com` | 任意 OpenAI 兼容端点 |
| `TOGO_AI_API_KEY` | 空 | key；为空则用内置规则解析 |
| `TOGO_AI_MODEL` | `deepseek-flash` | 模型名 |
| `TOGO_ASR_BASE_URL` | `https://api.deepseek.com` | 语音识别端点 |
| `TOGO_ASR_API_KEY` | 空 | key；为空则语音按钮不可用 |
| `TOGO_ASR_PROTOCOL` | `deepseek` | `deepseek` 或 `openai`（后者的模型名用 `TOGO_ASR_MODEL`） |
| `TOGO_AI_PER_DAY` | `200` | 每个账号每天 AI 解析次数上限 |
| `TOGO_ASR_PER_DAY` | `200` | 每个账号每天语音识别次数上限 |

> **首个账号总能注册**，即使关闭了公开注册 —— 这样新部署可以自己建第一个账号，之后靠 `TOGO_SIGNUP_TOKEN` 控制。

### 3. 连上服务器

桌面端**没有写死服务器地址，也不读环境变量**。登录、同步、`/api/v1/ai/analyze` 和语音转写都用同一份设置：本机数据库里的 `app.settings`（和同步间隔、默认清单放在一起）。地址为空是默认值，这时只在这台电脑上工作，上面那些请求都不会发出去。

应用里点右上角 **设置**：

1. 填服务器地址，例如 `https://togo.example.com` 或 `127.0.0.1:8080` → **测试连接**（请求该地址的 `/healthz`，显示版本、AI 和语音是否可用）
2. **保存**。没写 `http://` / `https://` 时按 https 保存，末尾的 `/` 会去掉，主机名会转成小写
3. 再填邮箱密码 → **注册** 或 **登录**
4. 登录成功后第一次同步会把这台电脑上还没上传的修改传上去

**换一台服务器**（保存后的地址和当前不是同一条）会马上丢掉会话 token、账号、同步游标和上次同步时间。旧 token 不会被拿去访问新地址。本地任务保留：还没上传的修改保持脏标记，**登录新服务器之后**才上传，和「先离线用、再连上第一台服务器」是同一条路径；已经同步成功的行不会自动再推一遍，除非之后又改过。两台都有数据的服务器来回切时，这台电脑上会按 id 并着留两边曾经拉下来的任务 —— 本地库是用户自己的副本，换地址不会清空它。

---

## 同步是怎么工作的

难点不在传输，在冲突。这套引擎的取舍：

- **`UpdatedAt` 就是版本号。** 推送时上传本设备改过的行，云端只保留更新的版本，旧的直接拒绝；下次拉取把赢家带回来，输的那台设备自动采用。
- **删除是墓碑。** 删掉的任务留在数据里（`deletedAt`），跟着增量一起同步，否则另一台设备会把已删除的任务重新推上来。
- **游标用服务器时钟。** 不用设备时钟 —— 一台快了 1 小时的机器会跳过这一小时内别人写的东西。
- **拉取用 `>=` 而不是 `>`。** 同一毫秒的并发写会重复拉一次，代价是一个冗余请求，换来的是永不丢更新。
- **离线优先。** 每次本地写先落库并标脏，同步在后台跟进；失败就等下个周期，不阻塞 UI。

冲突策略是**最后写入者胜**（按时间）。对单人的待办清单，这比字段级合并简单得多，也不会出现「一半字段是我的、一半是你的」这种状态。

---

## AI 解析

`parser/` 里是**桌面端和云端共用的同一份解析器**，所以断网时行为一致。

**在线**：System prompt 把通用模型约束成任务解析器，输出固定结构的 JSON（`drafts` + `memories` + `reply`）。几个关键设计：

- **记忆进 system prompt 而不是 user message** —— 让模型把它们当长期约定，而不是当成要解析的句子。
- **相对时间在 prompt 里锚定**「当前时间 + 时区」，模型只负责换算，不负责猜今天几号。
- **要求复用已有的标签和清单**，避免每次造同义词。
- **不给用户看不见的字段编值**：`dueAt` / `remindAt` / `tags` 没提就省略。
- **草稿必须确认**：模型返回的东西不直接落库，先渲染成可编辑卡片。

**离线**（或云端挂掉）：本机规则解析，能认「明天下午三点」「下周五」「3月5日」「今晚八点」「#标签」「@清单」「紧急」，并往标题里只去掉确定理解的部分 —— 宁可标题长一点，也不要悄悄写错日期。

> 云端 AI 调用失败时会**自动降级到本机规则**，并提示「云端 AI 暂时不可用，这是本机规则的解析结果」，不会让你白说一遍。

---

## 语音

```
麦克风 → MediaRecorder → Web Audio 解码 → 重采样 16kHz → int16 PCM
       → base64 分块经 Source 流式传给 Go → 拼 WAV → POST /api/v1/asr/transcribe
       → DeepSeek ASR 返回文字 → 自动填进输入框并触发解析
```

为什么绕这一圈：webview 交回来的是系统编码的 AAC/WebM/Opus，Go 侧不解码就没有纯 Go 方案。所以**用页面把音频解码并重采样**（Web Audio 是系统自带的），只把裸 PCM 交给 Go —— 一个格式、所有语音 API 都收、不用带任何原生依赖。

DeepSeek ASR 的限制也一并处理了：单声道、16 kHz、最长 120 秒、最大 8 MiB，超了在客户端就拦下来。

**麦克风权限**：首次点击会弹系统授权。如果没弹或误点了拒绝，去 **系统设置 › 隐私与安全性 › 麦克风** 里打开 ToGo。

> `mygo.config.ts` 里必须保留 `macos.infoPlist.NSMicrophoneUsageDescription`。macOS 会**直接杀掉**没有用途说明却申请麦克风的进程 —— 少这一行，语音按钮按下去应用就没了。

**换成开源方案**：`TOGO_ASR_PROTOCOL=openai` + `TOGO_ASR_MODEL=whisper-1` + 把 `TOGO_ASR_BASE_URL` 指向自建的 faster-whisper / whisper.cpp server 即可，不用改代码。

---

## 打包

```bash
cd app
bun run build       # macOS 出 build/darwin-arm64/ToGo.app 和 .dmg
```

要分发到别人的 Mac 上，在 `mygo.config.ts` 里配 `macos.signingIdentity`（Developer ID）和 `macos.notarize`。

---

## 开发

```bash
# 全部测试
go test ./app/... ./server/... ./parser/... ./shared/...

# 前端类型检查
cd app && bun run typecheck

# 只跑服务端
cd server && go run ./cmd/togo-server -addr :8080 -db /tmp/dev.db

# 应用用单独的数据目录，不碰已安装版本的数据
TOGO_DATA_DIR=/tmp/togo-dev ./app
```

`TOGO_DATA_DIR` 会覆盖用户数据目录（数据库、窗口状态都在里面）。

### 端到端调试

```bash
cd app
bun run build:web                       # 先构建前端，e2e 构建会把它嵌进去
go build -tags e2e -o /tmp/togo-e2e .   # 带 MyGo 自动化插件
MYGO_AUTOMATION=/tmp/togo.sock TOGO_DATA_DIR=/tmp/togo-dev /tmp/togo-e2e
```

然后往 `/tmp/togo.sock` 发换行分隔的 JSON 请求，就能读到页面、模拟输入、截图：

```json
{"id": 1, "method": "eval", "params": {"script": "document.querySelectorAll('.task').length"}}
{"id": 2, "method": "capture"}
```

也可以用 MyGo 自带的命令行客户端 `mygo-automation`。这是在没有浏览器、没有屏幕录制的环境里验证界面的办法。

### 代码地图

| 文件 | 作用 |
| --- | --- |
| `shared/model.go` | `Task` / `Memory` / 同步协议 / 状态与优先级解析 |
| `server/store/store.go` | SQLite schema、带版本比较的 upsert、增量查询 |
| `server/internal/server/` | HTTP 路由、鉴权中间件、同步与 AI/ASR 端点 |
| `server/internal/auth/` | PBKDF2 密码哈希、token 签发（库里只存摘要） |
| `server/internal/asr/` | DeepSeek / OpenAI 兼容的语音识别客户端 |
| `parser/` | System prompt、模型输出解析、离线规则解析器、记忆选择 |
| `app/store.go` | 前端能调的任务 / 草稿 / 记忆服务 |
| `app/services.go` | 账号、同步、语音服务 |
| `app/internal/local/` | 本地 SQLite（带脏标记） |
| `app/internal/sync/` | 同步引擎：推 → 拉 → 清脏 |
| `app/internal/wav/` | WAV 封装 + PCM 转换 |
| `app/src/main.ts` | 前端渲染与交互 |
| `app/src/recorder.ts` | 录音、解码、重采样 |
| `app/e2e.go` | `e2e` 构建标签下的自动化入口 |

### 数据模型

一张任务：

```
id          客户端生成的随机 ID（离线也能建，重传不会变两条）
title       标题（唯一必填）
notes       备注
status      open / doing / done / archived
priority    0 无 / 1 低 / 2 中 / 3 高
dueAt       截止时间（零值表示没有）
remindAt    提醒时间
tags[]      标签
list        清单
source      manual / ai / voice / sync
createdAt / updatedAt / deletedAt
```

时间统一存整数毫秒（UTC），JSON 走 RFC 3339 —— 跨设备比较不会有精度漂移。

---

## 已知边界

- **同步是最后写入者胜**，不是字段级合并：两台设备同时改同一条任务，后提交的整体覆盖。
- **更换服务器不会清空本地任务**。会话和游标会失效，但两边的历史可能同时留在这台电脑上；还没上传的修改会在登录新服务器后上传。
- **语音单段上限 120 秒**（DeepSeek ASR 的限制），说长了要分几次。
- **AI 解析每天有次数上限**，默认每账号 200 次，防止一个 key 被刷爆。
- **`deepseek-flash` 默认开启思考模式**，解析任务用不上；如果响应偏慢可以在 prompt 里关掉思考。

---

## 参考

- [MyGo 文档](https://mygo.run/docs) · [Go API](https://pkg.go.dev/github.com/egoist/mygo)
- [DeepSeek 语音识别](https://api-docs.deepseek.com/zh-cn/guides/asr/) · [JSON Output](https://api-docs.deepseek.com/zh-cn/guides/json_mode/) · [模型与价格](https://api-docs.deepseek.com/zh-cn/quick_start/pricing/)
