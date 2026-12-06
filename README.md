# ToGo

用 Go 写的待办清单：**MyGo 桌面端 + Go 云服务**。打开就是登录，登录之后是一张任务清单：写一句或说一句，确认后加入，完成、编辑、删除。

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
| **语音输入** | 按 ⌘⇧D（macOS）或 Ctrl+Shift+D，或点麦克风。页面录音 → 16 kHz PCM → 上传 → 识别出的文字进入解析。服务器没开语音时，按钮和快捷键都不会开始录音。 |
| **联网同步** | 登录后多设备按服务器修订号增量同步。删除是墓碑，会同步到每台设备。右上角只有一行状态。 |
| **云端记忆** | AI 仍会把偏好写进库里并参与之后的解析，应用里不提供记忆的列表、编辑或提示。 |
| **必须登录** | 打开即登录页（服务器地址、邮箱、密码，服务器允许时可以注册）。会话留在本机，下次直接进清单。 |
| **提醒** | 到点弹系统通知（没有系统接口时由页面通知），点通知回到任务列表。登录后可在账号菜单连接 Telegram，云端再发一条。 |
| **一张清单** | 按已过期 / 今天 / 明天 / 以后分组。没有看板，没有筛选开关。 |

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
cp togo.example.yaml /etc/togo/togo.yaml   # 再改路径和密钥
```

配置集中在一个 YAML 文件里。`-config` 指定路径；不指定时，先找工作目录下的 `togo.yaml`，没有再找 `config.yaml`。两个都不存在时，仍按原来的 flag 和环境变量启动。样例是 `server/togo.example.yaml`，AI 和语音都走 DeepSeek，因为一个 key 两边够用。

```yaml
listen: ":8080"
db: "/var/lib/togo/togo.db"
secret: "${TOGO_SECRET:-}"

ai:
  provider: deepseek                 # deepseek、openai 或 none
  base_url: https://api.deepseek.com
  api_key: "${TOGO_AI_API_KEY:-}"    # 或者 api_key_env: DEEPSEEK_API_KEY
  model: deepseek-flash

asr:
  provider: deepseek
  base_url: https://api.deepseek.com
  api_key: "${TOGO_AI_API_KEY:-}"    # 与 ai 同 provider 且留空时，会沿用 ai 的 key
```

`ai` 和 `asr` 各自选 provider，不必相同。上游有两种，`none` 用来关掉这一路：

| provider | 任务解析 | 语音 |
| --- | --- | --- |
| `deepseek` | `POST /chat/completions`，默认模型 `deepseek-flash` | `POST /v1/tools/asr`，不需要 model |
| `openai` | 同样是 `/chat/completions`，默认模型 `gpt-4o-mini` | `POST /audio/transcriptions`，默认模型 `whisper-1` |
| `none` | 用内置规则解析 | 语音按钮不可用 |

`openai` 指的是协议，不是只能连 api.openai.com。把 `base_url` 指到任何兼容端点即可，包括自建的 faster-whisper。要再接别的供应商，在进程里的 provider 注册表上加一个 builder，不用改这两段配置的形状。

```bash
export TOGO_SECRET="$(openssl rand -hex 32)"
export TOGO_AI_API_KEY="sk-..."          # DeepSeek 的 key，文件里用 ${TOGO_AI_API_KEY:-} 引用
./togo-server -config /etc/togo/togo.yaml
```

启动日志会告诉你这个部署能做什么：

```
level=INFO msg=config file=/etc/togo/togo.yaml
level=INFO msg=analyzer provider=deepseek model=deepseek-flash endpoint=https://api.deepseek.com
level=INFO msg=transcriber provider=deepseek endpoint=https://api.deepseek.com model=""
level=INFO msg=listening addr=:8080 db=/var/lib/togo/togo.db
```

取值优先级，从高到低：

1. 这次命令行里**真正写了**的 flag（没写的 flag 不参与）
2. 已设置且非空白的 `TOGO_*` 环境变量
3. 配置文件。`${VAR}` 在变量没设置时启动失败；`${VAR:-默认}` 允许为空。`api_key_env` 只在 `api_key` 为空时才读
4. 内置默认（监听 `:8080`，数据库 `togo.db`，provider `deepseek`，每天 200 次）

启动时会检查 provider、地址和选项。有多处错误会一次列出来，而不是停在第一个。

不配 key 也能跑：AI 退回内置规则，语音不启用。

```bash
TOGO_SECRET="$(openssl rand -hex 32)" ./togo-server -addr :8080 -db /var/lib/togo/togo.db
```

**环境变量（覆盖配置文件里的同名项）：**

| 变量 | 默认 | 说明 |
| --- | --- | --- |
| `TOGO_CONFIG` | 空 | 配置文件路径。指定了但文件不存在会启动失败 |
| `TOGO_ADDR` | `:8080` | 监听地址 |
| `TOGO_DB` | `togo.db` | SQLite 文件路径 |
| `TOGO_SECRET` | 随机生成 | 签发会话 token 的密钥。**不设的话每次重启都要重新登录** |
| `TOGO_OPEN_SIGNUP` | `false` | 是否允许陌生人注册 |
| `TOGO_SIGNUP_TOKEN` | 空 | 注册口令（关闭公开注册时用） |
| `TOGO_AI_PROVIDER` | `deepseek` | `deepseek`、`openai` 或 `none` |
| `TOGO_AI_BASE_URL` | 随 provider | DeepSeek 为 `https://api.deepseek.com`，OpenAI 为 `https://api.openai.com/v1` |
| `TOGO_AI_API_KEY` | 空 | key；为空则用内置规则解析 |
| `TOGO_AI_MODEL` | 随 provider | DeepSeek 为 `deepseek-flash` |
| `TOGO_ASR_PROVIDER` | `deepseek` | 语音的 provider。没设时仍认下面的 `TOGO_ASR_PROTOCOL` |
| `TOGO_ASR_BASE_URL` | 随 provider | 同 AI。provider 是 `openai` 且这里没设时，不再默认指到 DeepSeek |
| `TOGO_ASR_API_KEY` | 空 | key；为空则看能不能沿用 AI 的 key，不能则语音按钮不可用 |
| `TOGO_ASR_MODEL` | 空 / `whisper-1` | 只对 `openai` 有意义 |
| `TOGO_ASR_PROTOCOL` | `deepseek` | 旧名字，等同 `TOGO_ASR_PROVIDER`。两个都设时以 provider 为准 |
| `TOGO_AI_PER_DAY` | `200` | 每个账号每天 AI 解析次数上限。`0` 也是这个默认 |
| `TOGO_ASR_PER_DAY` | `200` | 每个账号每天语音识别次数上限 |
| `TOGO_TELEGRAM_TOKEN` | 空 | Telegram 机器人 token。为空则不连接机器人 |

对应的 flag 仍然都在（`-addr`、`-db`、`-secret`、`-open-signup`、`-signup-token`、`-ai-provider`、`-ai-base-url`、`-ai-key`、`-ai-model`、`-ai-per-day`、`-asr-provider`、`-asr-protocol`、`-asr-base-url`、`-asr-key`、`-asr-model`、`-asr-per-day`、`-telegram-token`），并且优先于环境变量。

### Telegram 提醒

机器人做两件事：到点发一条中文提醒，以及把你发给它的话记成任务。配置接在 YAML 的 `telegram` 段上（和 `ai` / `asr` 一样支持 `${VAR}` 和 `token_env`）。

1. 在 Telegram 打开 [@BotFather](https://t.me/BotFather)，发送 `/newbot`，按提示起名。
2. BotFather 回给你一串 token。不要写进仓库，放到环境变量或配置里：

```yaml
telegram:
  token: "${TOGO_TELEGRAM_TOKEN:-}"
  # token_env: TOGO_TELEGRAM_BOT_TOKEN
  poll_timeout: 25s
```

```bash
export TOGO_TELEGRAM_TOKEN="123456:abc..."
```

3. 重启 `togo-server`。启动日志里 `telegram mode=long-poll` 表示机器人在跑。
4. 桌面端登录后，点右下角账号，在菜单里点 **连接 Telegram**。浏览器会打开 `https://t.me/<机器人>?start=<一次性口令>`，在对话里点开始。口令 15 分钟内有效，用过即废。没连上的对话一律不回复。
5. 之后可以直接给机器人发「明天下午3点交作业，提前半小时提醒我」，或者发一条语音。它用和桌面端同一套解析（云端模型，失败或超额时用规则，记忆只参与解析、不另存），把任务写进你的账号。下次同步会拉下来。

更新用 Bot API 的 `getUpdates` 长轮询，而不是 webhook。自建的单进程服务通常没有公网 HTTPS 地址；长轮询只需要能访问 `api.telegram.org`。偏移量记在数据库里，重启不会把同一条消息再处理一遍。

提醒按 `remindAt` 触发，时间存 UTC，按客户端报上来的时区推算「每天 / 每周」的下一次。每条发生只发一次，完成或删除的任务不再发。消息是中文，带标题和截止时间，下面有 **完成** 和 **稍后提醒**（推迟 30 分钟；每天/每周的钟点不变）。刚创建的任务还有 **撤销** 和 **改时间**。

也可以说「今天有什么」「有什么任务」「交作业那个做完了」，或用 `/today`、`/list`、`/done`、`/delete`。

桌面通知走本机数据，离线也响。有 MyGo 的系统通知就用它，否则由页面发 Web Notification。和 Telegram 各发一次，互不取消。

> **首个账号总能注册**，即使关闭了公开注册 —— 这样新部署可以自己建第一个账号，之后靠 `TOGO_SIGNUP_TOKEN` 控制。

### 3. 连上服务器

桌面端**没有写死服务器地址，也不读环境变量**。登录、同步、解析和语音转写都用本机数据库里的 `app.settings`。同步间隔、默认清单和提醒提前量用内置默认，界面上不提供开关。

打开应用就是登录页：

1. 填服务器地址（空着就是空的，不会预填一个看起来已经配好的网址）。没写 `http://` / `https://` 时按 https 保存，末尾的 `/` 会去掉，主机名会转成小写
2. 填邮箱和密码 → **登录**。服务器允许注册时可以点 **注册**（第一个账号总能注册；关闭公开注册之后，服务器会说明不开放）
3. 登录成功后第一次同步会把这台电脑上还没上传的修改传上去。右下角是账号，菜单里可以退出

已经登录过的设备会直接进入清单。

**换一台服务器**（保存后的地址和当前不是同一条）会马上丢掉会话 token、账号、同步游标和上次同步时间。旧 token 不会被拿去访问新地址。本地任务保留：还没上传的修改保持脏标记，**登录新服务器之后**才上传，和「先离线用、再连上第一台服务器」是同一条路径；已经同步成功的行不会自动再推一遍，除非之后又改过。两台都有数据的服务器来回切时，这台电脑上会按 id 并着留两边曾经拉下来的任务 —— 本地库是用户自己的副本，换地址不会清空它。

---

## 同步是怎么工作的

难点不在传输，在冲突。每行有一个**服务器分配的单调修订号** `rev`。设备时钟不参与比较。

- **推送带上基准修订。** 客户端改的是它上次拉到的 `baseRev`。基准等于服务器当前修订时，整行写入并分配新修订。基准更旧时，按字段合并：完成状态和标题这类互不重叠的修改都留下；同一字段两边都改过则保留服务器的，客户端改用拉回来的结果。基准对不上且没有字段列表的整行覆盖会被拒绝，避免一台时钟拨快的设备盖掉更新的内容。
- **Telegram 也是写入方。** 机器人创建、完成、删除、改期时只推进它动过的字段的修订，所以手机上改的标题不会被「点完成」整行盖掉。
- **删除是墓碑。** `deletedAt` 留在库里跟着修订走。更旧的推送不能把墓碑复活。
- **拉取游标是修订号。** `rev` 大于游标的行才会下来，包括墓碑。不再用服务器时间做游标，时钟回拨或同一毫秒的写入都不会被跳过。
- **离线优先。** 每次本地写先落库并记下改过的字段，同步在后台跟进；失败就等下个周期，不阻塞界面。旧库在打开时补上 `rev` 列，已有的行按原来的更新顺序编号。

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

**换成别的服务**：配置里把 `asr.provider` 设为 `openai`，`asr.model` 设为 `whisper-1`，`asr.base_url` 指向自建的 faster-whisper / whisper.cpp。不写配置文件时，原来的 `TOGO_ASR_PROTOCOL=openai` 仍然有效。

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
| `server/internal/config/` | YAML 配置、`${VAR}` 展开、环境变量和 flag 的覆盖顺序 |
| `server/internal/remind/` | 到点发送、每天/每周的下一次、稍后提醒 |
| `server/internal/telegram/` | Bot API 长轮询、绑定口令、把消息记成任务 |
| `server/internal/intake/` | 机器人用的解析：模型、配额、失败时的规则 |
| `server/internal/provider/` | AI / ASR 的 provider 注册表（内置 DeepSeek 与 OpenAI 兼容端点） |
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
| `app/src/theme.ts` | 从一个种子色生成 MD3 整套配色 |
| `app/src/style.css` | 全部读 `--mtrl-sys-*`，没有一处写死的颜色 |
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
remindAt    提醒时间（UTC）
remindRepeat  空 / daily / weekly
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

## 界面

配色、形状、状态层和字号一律走 Material Design 3 的官方 token，由 [md3.io](https://md3.io/) 的 `material` 包提供：

```ts
import "material/styles/base";       // M3 的 45 个颜色角色、形状、状态层、reset
import "material/styles/typography"; // 字号阶梯
import "./style.css";                // 应用自己的规则，放最后
```

- **控件是 md3.io 的 web components，不是手写的**：`<m-text-field>`、`<m-button>`、`<m-checkbox>`、`<m-icon-button>`、`<m-snackbar>`。涟漪、状态层、动效都是库的默认行为。
- **颜色**：`app/src/theme.ts` 用 `material/theme/2025` 从种子色 `#14685A` 生成明暗两套角色，`applyScheme` 把它们写成 `--mtrl-sys-color-*`。换主题只改一个种子色。
- **样式表里没有一个写死的十六进制颜色**，全部 `var(--mtrl-sys-color-*)`。所以深色模式、高对比度、换主题都是免费拿到的。

**接入方式按官方指南来**（`/develop/stylesheets` 与 `/develop/web-components`）：

```ts
// 一个页面只选一个 base。元素页面用 base-elements：它在有序的 mtrl.* cascade
// layer 里，所以应用自己的无 layer 样式能压过它，跟它不打架。
import "material/styles/base-elements";
import "material/styles/typography";      // 字号阶梯，排在 base 之后

// 每个组件引自己的样式表 + 自己的注册函数。少了这一行，组件会渲染成一串
// 没有样式的 HTML —— define* 也会警告并告诉你缺哪个 import。
import "material/elements/css/button";
import { defineButton } from "material/elements";
defineButton();
```

几个容易踩的点：

- **不要用 `material/styles`**。那是给 factory（JS 里手动建 DOM）用的，而且**不在 layer 里**，选择器和顺序说了算，应用样式会被它盖住。
- **组件在 shadow root 里**，页面 CSS 进不去，也不暴露 `::part`。样式的入口是自定义属性（`--mtrl-*`）。
- **宿主是你布局的盒子**。`m-top-app-bar` 的内部是绝对定位的，宿主高度得自己给（这里给 64，和 Go 里窗口的 `TitleBarHeight` 对齐）；文字输入框会占满你给它的宽度。
- **图标是标记不是名字**。元素的 `icon` 属性会被当成 HTML 读，所以模板写 `data-icon-name`，渲染后由 `fillIcons()` 换成 SVG。

## 参考

- [MyGo 文档](https://mygo.run/docs) · [Go API](https://pkg.go.dev/github.com/egoist/mygo)
- [DeepSeek 语音识别](https://api-docs.deepseek.com/zh-cn/guides/asr/) · [JSON Output](https://api-docs.deepseek.com/zh-cn/guides/json_mode/) · [模型与价格](https://api-docs.deepseek.com/zh-cn/quick_start/pricing/)
