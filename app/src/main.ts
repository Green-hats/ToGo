// The app's page: it renders the list the Go side owns, and calls the Go
// services for everything that writes or talks to the network.

import { Channel, isCallError } from "mygo-runtime";
import {
  Cloud,
  Store,
  Voice,
  events,
  type AnalyzeResult,
  type AuthState,
  type Draft,
  type TelegramStatus,
  type MemoryCandidate,
  type MemoryInput,
  type MemoryView,
  type Settings,
  type TaskInput,
  type TaskView,
} from "./mygo";
import { Recorder, toBase64 } from "./recorder";

// ---- Small helpers ----

const $ = <T extends HTMLElement>(selector: string): T => {
  const element = document.querySelector<T>(selector);
  if (!element) throw new Error("missing element: " + selector);
  return element;
};

const escapeHTML = (text: string): string =>
  text.replace(
    /[&<>"']/g,
    (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c] ?? c,
  );

const STATUSES = ["open", "doing", "done", "archived"] as const;
type Status = (typeof STATUSES)[number];
const STATUS_LABEL: Record<string, string> = {
  open: "待办",
  doing: "进行中",
  done: "已完成",
  archived: "归档",
};
const PRIORITIES = [0, 1, 2, 3] as const;
const PRIORITY_LABEL: Record<number, string> = { 0: "无", 1: "低", 2: "中", 3: "高" };
const KIND_LABEL: Record<string, string> = {
  preference: "偏好",
  instruction: "约定",
  fact: "事实",
  summary: "摘要",
};

type Filter = "all" | "open" | "doing" | "done";
type ViewName = "list" | "board" | "memory";

// ---- State ----

interface State {
  tasks: TaskView[];
  memories: MemoryView[];
  settings: Settings;
  auth: AuthState;
  filter: Filter;
  search: string;
  view: ViewName;
  canVoice: boolean;
  syncState: string;
  syncMessage: string;
}

const state: State = {
  tasks: [],
  memories: [],
  settings: {
    server: "",
    syncSeconds: 60,
    defaultList: "",
    reminderMinutes: 0,
    locale: "zh-Hans",
  },
  auth: {
    signedIn: false,
    status: "idle",
    pending: 0,
    ai: false,
    asr: false,
  },
  filter: "all",
  search: "",
  view: "list",
  canVoice: false,
  syncState: "idle",
  syncMessage: "",
};

// ---- Rendering: tasks ----

function filteredTasks(): TaskView[] {
  const query = state.search.trim().toLowerCase();
  return state.tasks.filter((task) => {
    if (state.filter === "open" && task.status !== "open") return false;
    if (state.filter === "doing" && task.status !== "doing") return false;
    if (state.filter === "done" && task.status !== "done") return false;
    if (query) {
      const haystack = [task.title, task.notes ?? "", task.list ?? "", ...(task.tags ?? [])]
        .join(" ")
        .toLowerCase();
      if (!haystack.includes(query)) return false;
    }
    return true;
  });
}

function taskHTML(task: TaskView): string {
  const done = task.status === "done";
  const badges: string[] = [];
  if (task.dueLabel) {
    badges.push(
      `<span class="badge due-${escapeHTML(task.dueDay ?? "")}">${escapeHTML(task.dueLabel)}</span>`,
    );
  }
  if (task.priority > 0) {
    badges.push(
      `<span class="badge priority-${task.priority}">${escapeHTML(task.priorityLabel ?? "")}优先</span>`,
    );
  }
  if (task.list) badges.push(`<span class="badge">${escapeHTML(task.list)}</span>`);
  for (const tag of task.tags ?? []) badges.push(`<span class="badge">#${escapeHTML(tag)}</span>`);
  if (task.remindAt) {
    const repeat = task.remindRepeat === "daily" ? "每天 " : task.remindRepeat === "weekly" ? "每周 " : "";
    badges.push(`<span class="badge">提醒 ${repeat}${escapeHTML(shortTime(task.remindAt))}</span>`);
  }
  if (task.source === "ai" || task.source === "voice") {
    badges.push(`<span class="badge">${task.source === "voice" ? "语音" : "AI"}</span>`);
  }

  return `
    <div class="task" data-id="${escapeHTML(task.id)}" data-done="${done}" draggable="true">
      <input class="task__check" type="checkbox" ${done ? "checked" : ""} aria-label="完成" />
      <div class="task__body">
        <div class="task__title">${escapeHTML(task.title)}</div>
        ${task.notes ? `<div class="task__notes">${escapeHTML(task.notes)}</div>` : ""}
        ${badges.length ? `<div class="task__meta">${badges.join("")}</div>` : ""}
      </div>
      <div class="task__actions">
        <button data-action="edit" title="编辑">编辑</button>
        <button data-action="delete" title="删除" class="danger">删除</button>
      </div>
    </div>`;
}

function shortTime(iso: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return "";
  return date.toLocaleString("zh-CN", {
    month: "numeric",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
  });
}

function renderList() {
  const tasks = filteredTasks();
  const list = $("#list");
  const empty = $("#empty");
  if (tasks.length === 0) {
    list.innerHTML = "";
    empty.hidden = state.tasks.length > 0;
    if (state.tasks.length > 0) {
      empty.hidden = false;
      empty.textContent = "没有符合筛选的任务。";
    } else {
      empty.textContent = "还没有任务。上面写一句，或者按麦克风说出来。";
    }
    return;
  }
  empty.hidden = true;

  // Sections by due day, which is what makes a list scannable.
  const groups: Array<[string, TaskView[]]> = [
    ["已过期", []],
    ["今天", []],
    ["明天", []],
    ["以后", []],
    ["没有日期", []],
  ];
  const done: TaskView[] = [];
  for (const task of tasks) {
    if (task.status === "done") {
      done.push(task);
      continue;
    }
    switch (task.dueDay) {
      case "overdue":
        groups[0]![1].push(task);
        break;
      case "today":
        groups[1]![1].push(task);
        break;
      case "tomorrow":
        groups[2]![1].push(task);
        break;
      case "later":
        groups[3]![1].push(task);
        break;
      default:
        groups[4]![1].push(task);
    }
  }
  if (done.length > 0) groups.push(["已完成", done]);

  list.innerHTML = groups
    .filter(([, items]) => items.length > 0)
    .map(
      ([title, items]) =>
        `<div class="section-title">${escapeHTML(title)} · ${items.length}</div>` +
        items.map(taskHTML).join(""),
    )
    .join("");
}

function renderBoard() {
  // Only the columns that hold something, or that the user can drop into:
  // an empty fourth slot would leave a gap rather than make the others wider.
  const columns = STATUSES.filter(
    (status) =>
      status !== "archived" ||
      state.tasks.some((task) => task.status === "archived"),
  );
  const board = $("#board");
  board.style.gridTemplateColumns = `repeat(${columns.length}, minmax(0, 1fr))`;
  board.innerHTML = columns
    .map((status) => {
      const items = state.tasks.filter((task) => task.status === status);
      return `
        <section class="column" data-status="${status}">
          <div class="column__title"><span>${STATUS_LABEL[status]}</span><span>${items.length}</span></div>
          ${items.map(taskHTML).join("")}
        </section>`;
    })
    .join("");
}

function renderFilters() {
  const counts: Record<Filter, number> = {
    all: state.tasks.length,
    open: state.tasks.filter((t) => t.status === "open").length,
    doing: state.tasks.filter((t) => t.status === "doing").length,
    done: state.tasks.filter((t) => t.status === "done").length,
  };
  const labels: Record<Filter, string> = { all: "全部", open: "待办", doing: "进行中", done: "已完成" };
  $("#filters").innerHTML = (Object.keys(labels) as Filter[])
    .map(
      (key) =>
        `<button class="chip" data-filter="${key}" aria-pressed="${state.filter === key}">${labels[key]} ${counts[key]}</button>`,
    )
    .join("");
}

function renderMemory() {
  const list = $("#memory-list");
  if (state.memories.length === 0) {
    list.innerHTML = `<li class="muted small">还没有记忆。你说过的偏好会被 AI 记下来，也可以在上面手动添加。</li>`;
    return;
  }
  list.innerHTML = state.memories
    .map(
      (memory) => `
        <li class="memory__item" data-id="${escapeHTML(memory.id)}">
          <span class="memory__kind">${escapeHTML(KIND_LABEL[memory.kind] ?? memory.kind)}${memory.pinned ? " · 置顶" : ""}</span>
          <span class="memory__text">
            ${escapeHTML(memory.text)}
            ${
              memory.tags?.length
                ? `<span class="muted small"> · ${memory.tags.map((t) => "#" + escapeHTML(t)).join(" ")}</span>`
                : ""
            }
          </span>
          <span class="task__actions">
            <button data-memory-action="pin" title="${memory.pinned ? "取消置顶" : "置顶"}">${memory.pinned ? "取消置顶" : "置顶"}</button>
            <button data-memory-action="delete" class="danger" title="忘记">忘记</button>
          </span>
        </li>`,
    )
    .join("");
}

function renderAll() {
  renderFilters();
  if (state.view === "list") {
    renderList();
  } else if (state.view === "board") {
    renderBoard();
  } else {
    renderMemory();
  }
  renderSync();
}

function renderSync() {
  const dot = $("#sync-dot");
  const label = $("#sync-label");
  const status = state.syncMessage ? state.syncState : state.auth.status || state.syncState;
  dot.dataset.state = status;
  if (!state.auth.server) {
    label.textContent = "仅本地";
  } else if (!state.auth.signedIn) {
    label.textContent = "未登录";
  } else if (status === "syncing") {
    label.textContent = "同步中…";
  } else if (status === "offline") {
    label.textContent = "离线";
  } else if (status === "error") {
    label.textContent = "同步出错";
  } else if (state.auth.pending > 0) {
    label.textContent = `待上传 ${state.auth.pending}`;
  } else {
    label.textContent = state.auth.lastSync ? shortTime(state.auth.lastSync) + " 已同步" : "已连接";
  }
}

// ---- Toast ----

let toastTimer: number | undefined;
function toast(message: string) {
  const element = $("#toast");
  element.textContent = message;
  element.hidden = false;
  if (toastTimer !== undefined) window.clearTimeout(toastTimer);
  toastTimer = window.setTimeout(() => {
    element.hidden = true;
  }, 3200);
}

function fail(cause: unknown) {
  if (isCallError(cause)) {
    toast(cause.message);
  } else {
    toast(String(cause));
  }
  console.error(cause);
}

// ---- Loading ----

async function refreshTasks() {
  state.tasks = await Store.list();
  renderAll();
}

async function refreshMemories() {
  state.memories = await Store.memories();
  renderMemory();
}

async function refreshAuth() {
  try {
    state.auth = await Cloud.state();
  } catch (err) {
    // A server that does not answer is not a broken app: the list still works.
    console.warn("cloud state", err);
    state.auth = { ...state.auth, status: "error", message: String(err) };
  }
  if (state.auth.server) {
    state.syncState = state.auth.status || "idle";
  }
  try {
    state.canVoice = await Voice.available();
  } catch {
    state.canVoice = false;
  }
  $("#mic-button").toggleAttribute("disabled", !state.canVoice);
  renderSync();
}

// ---- Drafts ----

interface DraftCard {
  draft: Draft;
  elements: {
    title: HTMLTextAreaElement;
    notes: HTMLTextAreaElement;
    due: HTMLInputElement;
    remind: HTMLInputElement;
    repeat: HTMLSelectElement;
    priority: HTMLSelectElement;
    list: HTMLInputElement;
    tags: HTMLInputElement;
  };
}

let draftCards: DraftCard[] = [];
let draftMemories: MemoryCandidate[] = [];
let draftReply = "";

function toLocalInput(iso: string | undefined): string {
  if (!iso) return "";
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return "";
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`;
}

function renderDrafts() {
  const container = $("#drafts");
  if (draftCards.length === 0) {
    container.hidden = true;
    container.innerHTML = "";
    return;
  }
  container.hidden = false;
  const head = `
    <div class="drafts__head">
      <strong>确认一下</strong>
      <span class="muted small">AI 读到的任务，按需要改，然后添加。</span>
    </div>
    ${draftReply ? `<p class="small">${escapeHTML(draftReply)}</p>` : ""}
    ${
      draftMemories.length
        ? `<p class="small muted">同时会记住：${draftMemories
            .map((m) => escapeHTML(m.text))
            .join("；")}</p>`
        : ""
    }`;

  container.innerHTML = head + `<div class="drafts__items" id="draft-items"></div>
    <div class="row" style="margin-top:10px">
      <button type="button" class="primary" id="draft-accept">全部添加</button>
      <button type="button" class="ghost" id="draft-discard">不要了</button>
    </div>`;

  const items = $("#draft-items");
  draftCards = draftCards.map((card) => {
    const wrapper = document.createElement("div");
    wrapper.className = "task-editor";
    wrapper.innerHTML = `
      <div>
        <textarea class="title" rows="1" placeholder="任务标题"></textarea>
        <textarea class="notes" rows="1" placeholder="备注（可空）"></textarea>
        <div class="task-editor__row">
          <input class="due chip-input" type="datetime-local" title="截止时间" />
          <input class="remind chip-input" type="datetime-local" title="提醒时间" />
          <select class="repeat chip-input" title="重复提醒">
            <option value="">不重复</option>
            <option value="daily">每天</option>
            <option value="weekly">每周</option>
          </select>
          <select class="priority chip-input" title="优先级">
            ${PRIORITIES.map((p) => `<option value="${p}">${PRIORITY_LABEL[p]}优先</option>`).join("")}
          </select>
          <input class="list chip-input" placeholder="清单" />
          <input class="tags chip-input" placeholder="标签，用逗号分隔" />
        </div>
        ${
          card.draft.rationale
            ? `<div class="confidence">${escapeHTML(card.draft.rationale)}${
                card.draft.confidence !== undefined
                  ? ` · 把握 ${Math.round((card.draft.confidence ?? 0) * 100)}%`
                  : ""
              }</div>`
            : ""
        }
      </div>`;
    items.append(wrapper);
    const title = wrapper.querySelector<HTMLTextAreaElement>("textarea.title")!;
    const notes = wrapper.querySelector<HTMLTextAreaElement>("textarea.notes")!;
    const due = wrapper.querySelector<HTMLInputElement>("input.due")!;
    const remind = wrapper.querySelector<HTMLInputElement>("input.remind")!;
    const repeat = wrapper.querySelector<HTMLSelectElement>("select.repeat")!;
    const priority = wrapper.querySelector<HTMLSelectElement>("select.priority")!;
    const list = wrapper.querySelector<HTMLInputElement>("input.list")!;
    const tags = wrapper.querySelector<HTMLInputElement>("input.tags")!;
    title.value = card.draft.title;
    notes.value = card.draft.notes ?? "";
    due.value = toLocalInput(card.draft.dueAt);
    remind.value = toLocalInput(card.draft.remindAt);
    repeat.value = card.draft.remindRepeat ?? "";
    priority.value = String(card.draft.priority ?? 0);
    list.value = card.draft.list ?? "";
    tags.value = (card.draft.tags ?? []).join(", ");
    // Grow the title box with its text, so that a long task is readable.
    const grow = () => {
      title.style.height = "auto";
      title.style.height = title.scrollHeight + "px";
    };
    title.addEventListener("input", grow);
    queueMicrotask(grow);
    return { draft: card.draft, elements: { title, notes, due, remind, repeat, priority, list, tags } };
  });
}

function clearDrafts() {
  draftCards = [];
  draftMemories = [];
  draftReply = "";
  renderDrafts();
}

async function acceptDrafts() {
  const drafts: Draft[] = draftCards
    .map(({ draft, elements }) => ({
      ...draft,
      title: elements.title.value.trim(),
      notes: elements.notes.value.trim(),
      priority: Number(elements.priority.value),
      dueAt: elements.due.value ? new Date(elements.due.value).toISOString() : undefined,
      remindAt: elements.remind.value ? new Date(elements.remind.value).toISOString() : undefined,
      remindRepeat: elements.repeat.value || undefined,
      list: elements.list.value.trim(),
      tags: elements.tags.value
        .split(/[,，\s]+/)
        .map((t) => t.replace(/^#/, "").trim())
        .filter(Boolean),
    }))
    .filter((draft) => draft.title !== "");

  if (drafts.length === 0) {
    toast("至少写一个标题吧");
    return;
  }
  try {
    await Store.createDrafts(drafts, draftMemories);
    clearDrafts();
    await refreshTasks();
    await refreshMemories();
    toast(`加了 ${drafts.length} 个任务`);
  } catch (err) {
    fail(err);
  }
}

// ---- Composer ----

async function submitComposer() {
  const input = $("#composer-input") as HTMLInputElement;
  const text = input.value.trim();
  if (text === "") return;
  const submit = $("#composer-submit") as HTMLButtonElement;
  submit.disabled = true;
  submit.textContent = "解析中…";
  try {
    const result: AnalyzeResult = await Store.parse(text);
    input.value = "";
    applyAnalysis(result);
  } catch (err) {
    fail(err);
  } finally {
    submit.disabled = false;
    submit.textContent = "添加";
  }
}

function applyAnalysis(result: AnalyzeResult) {
  draftCards = (result.drafts ?? []).map((draft) => ({
    draft,
    elements: {} as DraftCard["elements"],
  }));
  // The elements are filled in by renderDrafts, which builds the cards.
  draftCards = draftCards.filter((card) => card.draft.title.trim() !== "");
  draftMemories = result.memories ?? [];
  draftReply = result.reply ?? "";
  if (draftCards.length === 0) {
    toast(draftReply || "没听出要做什么，再说一次？");
    return;
  }
  renderDrafts();
  const first = document.querySelector<HTMLTextAreaElement>("#draft-items textarea.title");
  first?.focus();
  first?.select();
}

// ---- Voice ----

const recorder = new Recorder({
  onState: (stateNow) => {
    const button = $("#mic-button");
    button.dataset.recording = String(stateNow === "recording");
    if (stateNow === "requesting") toast("请允许使用麦克风…");
  },
  onError: (message) => toast(message),
  onDone: (samples, seconds) => void transcribe(samples, seconds),
});

async function transcribe(samples: Int16Array, seconds: number) {
  const hint = $("#composer-hint");
  hint.textContent = `正在识别 ${seconds.toFixed(1)} 秒的录音…`;
  try {
    // The Go side reads the samples as a stream, which keeps a long recording
    // out of a single JSON message.
    const source = new Channel<string>();
    const done = Voice.transcribe("zh", source as never);
    const payload = toBase64(samples);
    // Send in chunks so that a two-minute recording does not become one
    // enormous message.
    const step = 24000; // 0.75 seconds of 16 kHz int16, base64 per chunk
    for (let i = 0; i < payload.length; i += step) {
      await (source as unknown as { send(value: string): Promise<void> }).send(
        payload.slice(i, i + step),
      );
    }
    (source as unknown as { close(): void }).close();
    const result = await done;
    hint.textContent = "语音已转成文字，确认一下要加什么。";
    const input = $("#composer-input") as HTMLInputElement;
    input.value = result.text;
    await submitComposer();
  } catch (err) {
    fail(err);
    hint.textContent = "语音识别没有成功，可以直接打字。";
  } finally {
    window.setTimeout(() => {
      $("#composer-hint").textContent =
        "直接写一句话就好：AI 会补齐时间、优先级和标签；按 ⌘⇧D 或点麦克风可以说话。";
    }, 1000);
  }
}

async function toggleRecording() {
  if (recorder.isRecording) {
    await recorder.stop();
    return;
  }
  await recorder.start();
}

// ---- Task actions ----

async function toggleTask(id: string) {
  try {
    await Store.toggle(id);
    await refreshTasks();
  } catch (err) {
    fail(err);
  }
}

async function deleteTask(id: string) {
  const task = state.tasks.find((t) => t.id === id);
  try {
    await Store.delete(id);
    await refreshTasks();
    toast("已删除");
    // A small undo, which is what makes a one-click delete safe.
    const button = document.createElement("button");
    button.textContent = "撤销";
    button.className = "ghost";
    button.onclick = async () => {
      await Store.restore(id);
      await refreshTasks();
      button.remove();
    };
    const toastElement = $("#toast");
    toastElement.hidden = false;
    toastElement.textContent = `已删除「${task?.title ?? "任务"}」 `;
    toastElement.append(button);
    if (toastTimer !== undefined) window.clearTimeout(toastTimer);
    toastTimer = window.setTimeout(() => {
      toastElement.hidden = true;
      toastElement.innerHTML = "";
    }, 6000);
  } catch (err) {
    fail(err);
  }
}

async function setStatus(id: string, status: Status) {
  try {
    await Store.setStatus(id, status);
    await refreshTasks();
  } catch (err) {
    fail(err);
  }
}

/** editTask opens the task in the drafts area, where it can be changed and
 * saved — the same editor, so there is one way to change a task's fields. */
function editTask(id: string) {
  const task = state.tasks.find((t) => t.id === id);
  if (!task) return;
  const draft: Draft = {
    title: task.title,
    notes: task.notes,
    status: task.status,
    priority: task.priority,
    dueAt: task.dueAt,
    remindAt: task.remindAt,
    remindRepeat: task.remindRepeat,
    tags: task.tags,
    list: task.list,
    source: task.source,
  };
  draftCards = [{ draft, elements: {} as DraftCard["elements"] }];
  draftMemories = [];
  draftReply = "";
  renderDrafts();
  // Saving an edit updates the task rather than creating one.
  const accept = $("#draft-accept");
  if (accept) accept.textContent = "保存修改";
  accept?.addEventListener(
    "click",
    async (event) => {
      event.stopImmediatePropagation();
      const card = draftCards[0];
      if (!card) return;
      const input: TaskInput = {
        id,
        title: card.elements.title.value.trim(),
        notes: card.elements.notes.value.trim(),
        status: card.draft.status,
        priority: Number(card.elements.priority.value),
        dueAt: card.elements.due.value ? new Date(card.elements.due.value).toISOString() : "",
        remindAt: card.elements.remind.value ? new Date(card.elements.remind.value).toISOString() : "",
        remindRepeat: card.elements.repeat.value,
        list: card.elements.list.value.trim(),
        tags: card.elements.tags.value
          .split(/[,，\s]+/)
          .map((t) => t.replace(/^#/, "").trim())
          .filter(Boolean),
      };
      try {
        await Store.update(input);
        clearDrafts();
        await refreshTasks();
        toast("已保存");
      } catch (err) {
        fail(err);
      }
    },
    { once: true },
  );
}

// ---- Settings ----

function openSettings() {
  const dialog = $("#settings") as HTMLDialogElement;
  ($("#setting-server") as HTMLInputElement).value = state.settings.server ?? "";
  ($("#setting-sync") as HTMLInputElement).value = String(state.settings.syncSeconds ?? 60);
  ($("#setting-list") as HTMLInputElement).value = state.settings.defaultList ?? "";
  ($("#setting-remind") as HTMLInputElement).value = String(state.settings.reminderMinutes ?? 0);
  renderAccount();
  dialog.showModal();
}

function renderAccount() {
  const signedIn = state.auth.signedIn;
  ($("#signed-in") as HTMLElement).hidden = !signedIn;
  ($("#signed-out") as HTMLElement).hidden = signedIn;
  if (signedIn) {
    $("#account-email").textContent = state.auth.email ?? "";
    void refreshTelegram();
  }
  const status = $("#server-status");
  if (state.auth.server) {
    status.textContent = `${state.auth.server} · ${state.auth.signedIn ? "已登录" : "未登录"} · AI ${
      state.auth.ai ? "可用" : "未配置"
    } · 语音 ${state.auth.asr ? "可用" : "未配置"}`;
  } else {
    status.textContent = "还没有配置服务器：任务只存在这台电脑上。";
  }
}

async function saveSettings() {
  const next: Settings = {
    ...state.settings,
    server: ($("#setting-server") as HTMLInputElement).value.trim(),
    syncSeconds: Number(($("#setting-sync") as HTMLInputElement).value || 0),
    defaultList: ($("#setting-list") as HTMLInputElement).value.trim(),
    reminderMinutes: Number(($("#setting-remind") as HTMLInputElement).value || 0),
  };
  try {
    state.settings = await Store.saveSettings(next);
    await refreshAuth();
    toast("设置已保存");
  } catch (err) {
    fail(err);
  }
}

// ---- Wiring ----

function setView(view: ViewName) {
  state.view = view;
  for (const button of document.querySelectorAll<HTMLButtonElement>("#views button")) {
    button.setAttribute("aria-selected", String(button.dataset.view === view));
  }
  $("#view-list").hidden = view !== "list";
  $("#view-board").hidden = view !== "board";
  $("#view-memory").hidden = view !== "memory";
  renderAll();
  if (view === "memory") void refreshMemories();
}

function wire() {
  // Views.
  $("#views").addEventListener("click", (event) => {
    const button = (event.target as HTMLElement).closest<HTMLButtonElement>("button[data-view]");
    if (button?.dataset.view) setView(button.dataset.view as ViewName);
  });

  // Composer.
  $("#composer-form").addEventListener("submit", (event) => {
    event.preventDefault();
    void submitComposer();
  });
  $("#mic-button").addEventListener("click", () => void toggleRecording());

  // Drafts.
  $("#drafts").addEventListener("click", (event) => {
    const target = event.target as HTMLElement;
    if (target.id === "draft-accept") void acceptDrafts();
    if (target.id === "draft-discard") clearDrafts();
  });

  // Filters and search.
  $("#filters").addEventListener("click", (event) => {
    const button = (event.target as HTMLElement).closest<HTMLButtonElement>("button[data-filter]");
    if (!button?.dataset.filter) return;
    state.filter = button.dataset.filter as Filter;
    renderAll();
  });
  $("#search").addEventListener("input", (event) => {
    state.search = (event.target as HTMLInputElement).value;
    renderList();
  });

  // Tasks: one listener for the list and the board.
  for (const container of ["#list", "#board"]) {
    const element = $(container);
    element.addEventListener("click", (event) => {
      const target = event.target as HTMLElement;
      const card = target.closest<HTMLElement>(".task");
      if (!card?.dataset.id) return;
      const id = card.dataset.id;
      if (target.classList.contains("task__check")) {
        void toggleTask(id);
        return;
      }
      const action = target.dataset.action;
      if (action === "delete") void deleteTask(id);
      if (action === "edit") editTask(id);
    });
    element.addEventListener("change", (event) => {
      const target = event.target as HTMLElement;
      if (target.classList.contains("task__check")) {
        const id = target.closest<HTMLElement>(".task")?.dataset.id;
        if (id) void toggleTask(id);
      }
    });
  }

  // Board: drag a task to another column to change its status.
  const board = $("#board");
  board.addEventListener("dragstart", (event) => {
    const card = (event.target as HTMLElement).closest<HTMLElement>(".task");
    if (!card?.dataset.id) return;
    event.dataTransfer?.setData("text/plain", card.dataset.id);
    event.dataTransfer!.effectAllowed = "move";
  });
  board.addEventListener("dragover", (event) => {
    const column = (event.target as HTMLElement).closest<HTMLElement>(".column");
    if (!column) return;
    event.preventDefault();
    column.dataset.over = "true";
  });
  board.addEventListener("dragleave", (event) => {
    const column = (event.target as HTMLElement).closest<HTMLElement>(".column");
    if (column) delete column.dataset.over;
  });
  board.addEventListener("drop", (event) => {
    event.preventDefault();
    const column = (event.target as HTMLElement).closest<HTMLElement>(".column");
    const id = event.dataTransfer?.getData("text/plain");
    if (!column || !id) return;
    delete column.dataset.over;
    const status = column.dataset.status as Status | undefined;
    if (status) void setStatus(id, status);
  });

  // Memory.
  $("#memory-form").addEventListener("submit", async (event) => {
    event.preventDefault();
    const input: MemoryInput = {
      kind: ($("#memory-kind") as HTMLSelectElement).value,
      text: ($("#memory-text") as HTMLInputElement).value,
      tags: ($("#memory-tags") as HTMLInputElement).value
        .split(/[,，\s]+/)
        .map((t) => t.trim())
        .filter(Boolean),
    };
    if (!input.text.trim()) return;
    try {
      await Store.saveMemory(input);
      ($("#memory-text") as HTMLInputElement).value = "";
      ($("#memory-tags") as HTMLInputElement).value = "";
      await refreshMemories();
      toast("记住了");
    } catch (err) {
      fail(err);
    }
  });
  $("#memory-list").addEventListener("click", async (event) => {
    const target = event.target as HTMLElement;
    const item = target.closest<HTMLElement>(".memory__item");
    if (!item?.dataset.id) return;
    const id = item.dataset.id;
    try {
      if (target.dataset.memoryAction === "delete") {
        await Store.deleteMemory(id);
        await refreshMemories();
      }
      if (target.dataset.memoryAction === "pin") {
        const memory = state.memories.find((m) => m.id === id);
        if (memory) {
          await Store.saveMemory({
            id,
            kind: memory.kind,
            text: memory.text,
            tags: memory.tags ?? [],
            pinned: !memory.pinned,
          });
          await refreshMemories();
        }
      }
    } catch (err) {
      fail(err);
    }
  });

  // Sync and settings.
  $("#sync-button").addEventListener("click", () => void doSync());
  $("#settings-button").addEventListener("click", () => openSettings());
  $("#close-settings").addEventListener("click", () => ($("#settings") as HTMLDialogElement).close());
  $("#settings-form").addEventListener("submit", () => void saveSettings());
  $("#test-server").addEventListener("click", async () => {
    const base = ($("#setting-server") as HTMLInputElement).value.trim();
    const status = $("#server-status");
    status.textContent = "连接中…";
    try {
      const health = await Cloud.testServer(base);
      status.textContent = `${base} · 版本 ${health.version} · AI ${
        health.ai ? "可用" : "未配置"
      } · 语音 ${health.asr ? "可用" : "未配置"}`;
    } catch (err) {
      status.textContent = "连接失败：" + (err instanceof Error ? err.message : String(err));
    }
  });
  $("#login").addEventListener("click", () => void authenticate("login"));
  $("#register").addEventListener("click", () => void authenticate("register"));
  $("#logout").addEventListener("click", async () => {
    try {
      state.auth = await Cloud.logout();
      renderAccount();
      toast("已退出登录，任务仍然在这台电脑上");
    } catch (err) {
      fail(err);
    }
  });
  $("#sync-now").addEventListener("click", () => void doSync());
  $("#telegram-connect").addEventListener("click", () => void connectTelegram());
  $("#settings").addEventListener("close", () => window.clearInterval(telegramPoll));

  // Keyboard: what a desktop app is expected to answer to.
  document.addEventListener("keydown", (event) => {
    const meta = event.metaKey || event.ctrlKey;
    if (meta && event.key.toLowerCase() === "n") {
      event.preventDefault();
      ($("#composer-input") as HTMLInputElement).focus();
    }
    if (meta && event.shiftKey && event.key.toLowerCase() === "d") {
      event.preventDefault();
      void toggleRecording();
    }
    if (event.key === "Escape" && recorder.isRecording) {
      recorder.cancel();
    }
  });

  // Go events.
  events.tasksChanged.on(() => void refreshTasks());
  events.syncState.on(({ state: syncState, message }) => {
    state.syncState = syncState;
    state.syncMessage = message ?? "";
    renderSync();
  });
  events.focusComposer.on(() => ($("#composer-input") as HTMLInputElement).focus());
  events.showView.on((view) => {
    if (view === "list" || view === "board" || view === "memory") setView(view);
  });
  events.reminderDue.on((notice) => {
    const text = `${notice.title} ${notice.body}`.trim();
    if (typeof Notification === "undefined") {
      toast(text);
      return;
    }
    const show = () => {
      const n = new Notification(notice.title, { body: notice.body });
      n.onclick = () => window.focus();
    };
    if (Notification.permission === "granted") {
      show();
      return;
    }
    if (Notification.permission !== "denied") {
      void Notification.requestPermission().then((permission) => {
        if (permission === "granted") show();
        else toast(text);
      });
      return;
    }
    toast(text);
  });
}

let telegramPoll = 0;

function renderTelegram(status: TelegramStatus) {
  const button = $("#telegram-connect");
  const label = $("#telegram-status");
  if (status.linked) {
    button.textContent = "断开 Telegram";
    label.textContent = status.chat ? `已连接 @${status.chat}` : "已连接";
    return;
  }
  button.textContent = "连接 Telegram";
  label.textContent = status.url ?? "";
}

async function refreshTelegram() {
  if (!state.auth.signedIn) return;
  try {
    renderTelegram(await Cloud.telegramStatus());
  } catch {
    // The button stays usable; the next open tries again.
  }
}

async function connectTelegram() {
  if (!state.auth.signedIn) {
    toast("先登录才能连接 Telegram");
    return;
  }
  try {
    if ($("#telegram-connect").textContent === "断开 Telegram") {
      await Cloud.telegramDisconnect();
      renderTelegram({ linked: false });
      toast("已断开 Telegram");
      return;
    }
    const status = await Cloud.telegramConnect();
    renderTelegram(status);
    if (status.url) {
      window.open(status.url, "_blank");
      toast("在 Telegram 里点开始");
      window.clearInterval(telegramPoll);
      telegramPoll = window.setInterval(() => {
        void Cloud.telegramStatus()
          .then((next) => {
            if (!next.linked) return;
            window.clearInterval(telegramPoll);
            renderTelegram(next);
            toast("Telegram 已连接");
          })
          .catch(() => undefined);
      }, 2000);
      return;
    }
    toast(status.code ? `向机器人发送 /start ${status.code}` : "服务器还没有配置 Telegram");
  } catch (err) {
    fail(err);
  }
}

async function authenticate(kind: "login" | "register") {
  const email = ($("#auth-email") as HTMLInputElement).value.trim();
  const password = ($("#auth-password") as HTMLInputElement).value;
  const name = ($("#auth-name") as HTMLInputElement).value.trim();
  if (!email || !password) {
    toast("填一下邮箱和密码");
    return;
  }
  try {
    state.auth =
      kind === "login" ? await Cloud.login(email, password) : await Cloud.register(email, password, name);
    ($("#auth-password") as HTMLInputElement).value = "";
    renderAccount();
    await refreshAuth();
    await refreshTasks();
    await refreshMemories();
    toast(kind === "login" ? "登录成功" : "账号已创建");
  } catch (err) {
    fail(err);
  }
}

async function doSync() {
  try {
    state.auth = await Cloud.sync();
    await refreshTasks();
    toast("同步完成");
  } catch (err) {
    fail(err);
  }
  renderSync();
}

async function boot() {
  wire();
  try {
    const tz = Intl.DateTimeFormat().resolvedOptions().timeZone;
    if (tz) await Store.setTimeZone(tz);
    state.settings = await Store.getSettings();
  } catch (err) {
    console.warn("settings", err);
  }
  await refreshTasks();
  setView("list");
  await refreshAuth();
  void refreshMemories();
}

void boot();
