// ToGo's page: a login gate, then one list.
//
// Memories still travel with a confirmed draft into the local store, and from
// there into sync. Nothing on this page names them.

// Material Design 3 first: md3.ts registers the stylesheet, the web components
// and the icons, and style.css comes last so the app's own layout wins.
import "./md3";
import "./style.css";

import { Channel } from "mygo-runtime";
import { fillIcons, icon } from "./icons";
import { Recorder, toBase64 } from "./recorder";
import { forceTheme, watchSystemTheme } from "./theme";
import {
  composerHint,
  dueFromFields,
  duePreview,
  escapeHTML,
  fieldsFromDue,
  formatDueLabel,
  humanize,
  remindPreview,
  voiceAriaShortcut,
  voiceShortcut,
} from "./text";
import {
  Cloud,
  Store,
  Voice,
  events,
  type AnalyzeResult,
  type AuthState,
  type Draft,
  type MemoryCandidate,
  type TelegramStatus,
  type Settings,
  type TaskInput,
  type TaskView,
} from "./mygo";

const $ = <T extends HTMLElement>(selector: string): T => {
  const element = document.querySelector<T>(selector);
  if (!element) throw new Error("missing element: " + selector);
  return element;
};

const PRIORITY = ["无", "低", "中", "高"] as const;

type Phase = "loading" | "ready" | "error";
type ComposerMode = "idle" | "requesting" | "recording" | "transcribing" | "parsing";

interface State {
  tasks: TaskView[];
  settings: Settings;
  auth: AuthState;
  phase: Phase;
  listError: string;
  canVoice: boolean;
  syncState: string;
  composer: ComposerMode;
}

const state: State = {
  tasks: [],
  settings: { server: "", syncSeconds: 60, defaultList: "", reminderMinutes: 0, locale: "zh-Hans" },
  auth: { signedIn: false, status: "idle", pending: 0, ai: false, asr: false },
  phase: "loading",
  listError: "",
  canVoice: false,
  syncState: "idle",
  composer: "idle",
};

let pendingMemories: MemoryCandidate[] = [];
let editingId = "";

interface DraftCard {
  draft: Draft;
  title: HTMLTextAreaElement;
  notes: HTMLTextAreaElement;
  date: HTMLInputElement;
  time: HTMLInputElement;
  remindDate: HTMLInputElement;
  remindTime: HTMLInputElement;
  repeat: HTMLSelectElement;
  priority: HTMLSelectElement;
  list: HTMLInputElement;
  tags: HTMLInputElement;
}

let draftCards: DraftCard[] = [];

// ---- Account gate ----

function loginServer(): HTMLInputElement {
  return $("#login-server");
}

function renderLoginHelp() {
  const empty = loginServer().value.trim() === "";
  $("#login-server-help").textContent = empty
    ? "还没有填写。这里要你自己的服务器，不是示例。"
    : "没写 http 时按 https 保存。";
}

function setLoginError(message: string) {
  const el = $("#login-error");
  el.hidden = message === "";
  el.textContent = message;
}

function showLogin() {
  document.body.dataset.screen = "login";
  loginServer().value = state.settings.server ?? "";
  renderLoginHelp();
  setMenu(false);
  const focus = loginServer().value.trim() === "" ? loginServer() : $("#login-email");
  focus.focus();
}

async function connect(kind: "login" | "register") {
  const server = loginServer().value.trim();
  const email = ($("#login-email") as HTMLInputElement).value.trim();
  const password = ($("#login-password") as HTMLInputElement).value;
  setLoginError("");
  if (server === "") {
    setLoginError("先填写服务器地址。");
    loginServer().focus();
    return;
  }
  if (email === "" || password === "") {
    setLoginError("填写邮箱和密码。");
    return;
  }
  const submit = $("#login-submit") as HTMLButtonElement;
  const register = $("#login-register") as HTMLButtonElement;
  submit.disabled = true;
  register.disabled = true;
  const previous = submit.textContent;
  submit.textContent = kind === "login" ? "登录中…" : "注册中…";
  try {
    state.settings = await Store.saveSettings({ ...state.settings, server });
    loginServer().value = state.settings.server ?? "";
    renderLoginHelp();
    state.auth =
      kind === "login"
        ? await Cloud.login(email, password)
        : await Cloud.register(email, password, "");
    ($("#login-password") as HTMLInputElement).value = "";
    await enterHome();
  } catch (err) {
    const text = humanize(err);
    if (text.includes("不开放注册")) register.hidden = true;
    setLoginError(text);
    console.error(err);
  } finally {
    submit.disabled = false;
    register.disabled = false;
    submit.textContent = previous;
  }
}

async function enterHome() {
  document.body.dataset.screen = "home";
  $("#composer-hint").textContent = composerHint();
  renderAccount();
  renderSync();
  await refreshTasks(true);
  await refreshVoice();
  ($("#composer-input") as HTMLInputElement).focus();
}

/** The avatar is a disc with the account's initial, drawn as the button's icon. */
function avatarMarkup(email: string): string {
  const letter = (email.trim().charAt(0) || "?").toUpperCase().replace(/[<>&"]/g, "");
  return `<svg viewBox="0 0 24 24" width="24" height="24" aria-hidden="true" focusable="false">
    <circle cx="12" cy="12" r="12" fill="var(--mtrl-sys-color-primary-container)"/>
    <text x="12" y="16" text-anchor="middle" font-size="11" font-weight="600"
      fill="var(--mtrl-sys-color-on-primary-container)">${letter}</text>
  </svg>`;
}

function renderAccount() {
  const email = state.auth.email ?? "";
  const button = $("#account-button");
  button.setAttribute("label", email);
  button.setAttribute("icon", avatarMarkup(email));
  button.setAttribute("aria-label", email === "" ? "账号" : "账号 " + email);
}

function setMenu(open: boolean) {
  $("#account-menu").hidden = !open;
  $("#account-button").setAttribute("aria-expanded", String(open));
}

async function logout() {
  const email = state.auth.email ?? "";
  try {
    state.auth = await Cloud.logout();
  } catch (err) {
    snackbar(humanize(err));
    console.error(err);
    return;
  }
  state.canVoice = false;
  syncMic();
  ($("#login-email") as HTMLInputElement).value = email;
  ($("#login-password") as HTMLInputElement).value = "";
  $("#login-register").hidden = false;
  showLogin();
}

// ---- Sync ----

/** The count beside the wordmark: how much is left, said plainly. */
function renderCount() {
  const open = state.tasks.filter((task) => task.status !== "done").length;
  const element = $("#brand-count");
  if (state.phase === "loading") {
    element.textContent = "";
    return;
  }
  if (state.tasks.length === 0) {
    element.textContent = "";
    return;
  }
  element.textContent = open === 0 ? "都做完了" : `${open} 项待办`;
}

function renderSync() {
  const status = state.syncState || state.auth.status || "idle";
  const text =
    status === "syncing" ? "同步中" : status === "offline" ? "离线" : status === "error" ? "同步出错" : state.auth.pending > 0 ? "待同步" : "已同步";
  const button = $("#sync-button");
  button.setAttribute("label", text);
  button.setAttribute("icon", SYNC_DOT[status] ?? SYNC_DOT.idle ?? "");
  button.setAttribute("aria-label", text === "已同步" ? "已同步，点此再同步一次" : text);
}

/** The sync state as a dot, drawn as the button's leading icon. */
const SYNC_DOT: Record<string, string> = Object.fromEntries(
  [
    ["idle", "var(--mtrl-sys-color-primary)"],
    ["syncing", "var(--mtrl-sys-color-primary)"],
    ["error", "var(--mtrl-sys-color-error)"],
    ["offline", "var(--mtrl-sys-color-tertiary)"],
  ].map(([name, color]) => [
    name,
    `<svg viewBox="0 0 24 24" width="10" height="10" aria-hidden="true" focusable="false">
      <circle cx="12" cy="12" r="10" fill="${color}"/></svg>`,
  ]),
);

async function doSync() {
  try {
    state.syncState = "syncing";
    renderSync();
    state.auth = await Cloud.sync();
    state.syncState = state.auth.status || "idle";
    await refreshTasks();
  } catch (err) {
    state.syncState = "error";
    snackbar(humanize(err));
    console.error(err);
  }
  renderSync();
}

async function refreshVoice() {
  try {
    state.canVoice = await Voice.available();
  } catch {
    state.canVoice = false;
  }
  syncMic();
}

function syncMic() {
  const mic = $("#mic-button") as HTMLButtonElement;
  mic.disabled = !state.canVoice;
  mic.title = state.canVoice ? "语音（" + voiceShortcut() + "）" : "语音识别还没配置";
  if (state.canVoice) mic.setAttribute("aria-keyshortcuts", voiceAriaShortcut());
  else mic.removeAttribute("aria-keyshortcuts");
}

// ---- Tasks ----

const GROUP_ORDER = ["overdue", "today", "tomorrow", "later", "none"] as const;
const GROUP_LABEL: Record<string, string> = {
  overdue: "已过期",
  today: "今天",
  tomorrow: "明天",
  later: "以后",
  none: "没有日期",
  done: "已完成",
};

function taskHTML(task: TaskView): string {
  const done = task.status === "done";
  const badges: string[] = [];
  if (task.dueLabel) {
    badges.push(`<span class="badge due-${escapeHTML(task.dueDay ?? "")}">${escapeHTML(task.dueLabel)}</span>`);
  }
  if (task.priority > 0) {
    badges.push(`<span class="badge priority-${task.priority}">${escapeHTML(task.priorityLabel ?? "")}优先</span>`);
  }
  if (task.list) badges.push(`<span class="badge">${escapeHTML(task.list)}</span>`);
  for (const tag of task.tags ?? []) badges.push(`<span class="badge">#${escapeHTML(tag)}</span>`);
  if (task.remindAt) {
    const repeat = task.remindRepeat === "daily" ? "每天 " : task.remindRepeat === "weekly" ? "每周 " : "";
    badges.push(`<span class="badge">提醒 ${repeat}${escapeHTML(formatDueLabel(task.remindAt))}</span>`);
  }

  return `
    <article class="task" role="listitem" data-id="${escapeHTML(task.id)}" data-done="${done}">
      <m-checkbox class="task__check" slot="check" ${done ? "checked" : ""}
        aria-label="${done ? "标为未完成" : "完成"}：${escapeHTML(task.title)}"></m-checkbox>
      <div class="task__body">
        <div class="task__title">${escapeHTML(task.title)}</div>
        ${task.notes ? `<div class="task__notes">${escapeHTML(task.notes)}</div>` : ""}
        ${badges.length ? `<div class="task__meta">${badges.join("")}</div>` : ""}
      </div>
      <div class="task__actions">
        <m-icon-button data-action="edit" variant="standard" data-icon-name="edit" aria-label="编辑"></m-icon-button>
        <m-icon-button data-action="delete" variant="standard" data-icon-name="delete" aria-label="删除"></m-icon-button>
      </div>
    </article>`;
}

/** A task's HTML signature: when it changes, the row is rewritten; when it
 * does not, the row is left alone and never flickers. */
function taskSignature(task: TaskView): string {
  return [
    task.title,
    task.notes ?? "",
    task.status,
    task.priority,
    task.dueLabel ?? "",
    task.dueDay ?? "",
    task.list ?? "",
    (task.tags ?? []).join("\u001f"),
    task.remindAt ?? "",
    task.remindRepeat ?? "",
  ].join("\u001e");
}

/** The rows already on screen, by task id. */
function rowNodes(): Map<string, HTMLElement> {
  const nodes = new Map<string, HTMLElement>();
  for (const node of document.querySelectorAll<HTMLElement>("#list .task[data-id]")) {
    nodes.set(node.dataset.id ?? "", node);
  }
  return nodes;
}

function makeRow(task: TaskView): HTMLElement {
  const template = document.createElement("template");
  template.innerHTML = taskHTML(task).trim();
  return template.content.firstElementChild as HTMLElement;
}

/**
 * Renders the list without throwing the old one away.
 *
 * The list used to be rebuilt with innerHTML on every change, which meant a
 * task could not animate in or out: it was simply a different string. Rows are
 * now kept by id, created when they appear, removed after their leave
 * animation, and rewritten in place only when what they show changed.
 */
function renderTasks() {
  const panel = $("#async-state");
  const list = $("#list");
  if (state.phase === "loading") {
    panel.hidden = false;
    panel.innerHTML = `<p>正在加载任务</p>`;
    list.replaceChildren();
    list.setAttribute("aria-busy", "true");
    renderCount();
    return;
  }
  list.setAttribute("aria-busy", "false");
  renderCount();
  if (state.phase === "error") {
    panel.hidden = false;
    panel.innerHTML = `<h2>没有读出来</h2><p>${escapeHTML(state.listError)}</p><m-button type="button" variant="filled" id="retry-tasks" label="重试"></m-button>`;
    list.replaceChildren();
    return;
  }
  if (state.tasks.length === 0) {
    panel.hidden = false;
    panel.innerHTML = `<h2>还没有任务</h2><p>上面写一句，或者说出来。</p>`;
    $("#composer-hint").textContent = composerHint();
    list.replaceChildren();
    return;
  }
  panel.hidden = true;
  // With tasks on screen the placeholder already says what to do, so the hint
  // only comes back when the list empties.
  $("#composer-hint").textContent = "";

  const groups = new Map<string, TaskView[]>();
  for (const key of GROUP_ORDER) groups.set(key, []);
  const done: TaskView[] = [];
  for (const task of state.tasks) {
    if (task.status === "done") {
      done.push(task);
      continue;
    }
    const key = task.dueDay && groups.has(task.dueDay) ? task.dueDay : "none";
    groups.get(key)?.push(task);
  }

  // The headings the data asks for, and the rows under each.
  const sections: Array<[string, TaskView[]]> = [];
  for (const key of GROUP_ORDER) {
    const items = groups.get(key) ?? [];
    if (items.length > 0) sections.push([`${GROUP_LABEL[key]} · ${items.length}`, items]);
  }
  if (done.length > 0) sections.push([`${GROUP_LABEL.done} · ${done.length}`, done]);

  // Every row currently drawn, leaving ones included: the leaving ones have to
  // survive this render too, or a second render during their animation would
  // drop them mid-flight.
  const drawn = rowNodes();
  const existing = new Map(drawn);
  // A row already on its way out is not one this render can reuse: adopting it
  // again would resurrect it mid-animation.
  for (const [id, row] of existing) {
    if (row.dataset.leave === "") existing.delete(id);
  }
  const wanted = new Set<string>();
  const next: ChildNode[] = [];

  for (const [title, items] of sections) {
    const heading = document.createElement("h2");
    heading.className = "section-title";
    heading.textContent = title;
    next.push(heading);

    for (const task of items) {
      wanted.add(task.id);
      let row = existing.get(task.id);
      if (!row) {
        row = makeRow(task);
        // New rows slide in; the CSS reads this attribute.
        row.dataset.enter = "";
        row.addEventListener(
          "animationend",
          () => delete row!.dataset.enter,
          { once: true },
        );
      } else if (row.dataset.signature !== taskSignature(task)) {
        // Same row, different content: rewrite it without a re-entry.
        row.replaceWith((row = makeRow(task)));
        row.dataset.signature = taskSignature(task);
      }
      row.dataset.signature = taskSignature(task);
      next.push(row);
    }
  }

  // Two passes, so that nothing that is still on screen is ever thrown away.
  //
  // First the rows the data no longer has: they are marked and left exactly
  // where they are, and remove themselves when their animation ends. The
  // deletion is already saved; only the drawing lags behind by a beat.
  const keep = new Set<Node>(next);
  for (const node of Array.from(list.children)) {
    if (keep.has(node)) continue;
    const el = node as HTMLElement;
    if (el.dataset.leave !== undefined) continue; // already on its way out
    el.dataset.leave = "";
    const drop = () => el.remove();
    el.addEventListener("animationend", drop, { once: true });
    // A row whose animation never runs, as with reduced motion, still goes.
    window.setTimeout(drop, 400);
  }

  fillIcons(list);

  // Then the nodes this render wants, in order. A node already sitting in the
  // right place is left alone, so rows keep their identity, their focus and
  // any animation in flight; the departing rows are stepped over rather than
  // moved.
  let anchor: Node | null = list.firstChild;
  for (const node of next) {
    if (node === anchor) {
      anchor = anchor.nextSibling;
      continue;
    }
    list.insertBefore(node, anchor);
  }
}

async function refreshTasks(initial = false) {
  if (initial) {
    state.phase = "loading";
    renderTasks();
  }
  try {
    state.tasks = await Store.list();
    state.phase = "ready";
  } catch (err) {
    state.phase = "error";
    state.listError = humanize(err);
    console.error(err);
  }
  renderTasks();
}

const toggling = new Set<string>();

async function toggleTask(id: string) {
  // One gesture used to run both the click handler and the change event, and
  // the second call flipped the task back. Ignore a repeat until this one
  // finishes, and let the list re-render from the stored status.
  if (toggling.has(id)) return;
  toggling.add(id);
  try {
    await Store.toggle(id);
    await refreshTasks();
  } catch (err) {
    snackbar(humanize(err));
    console.error(err);
  } finally {
    toggling.delete(id);
  }
}

async function deleteTask(id: string) {
  const task = state.tasks.find((item) => item.id === id);
  try {
    await Store.delete(id);
    await refreshTasks();
    snackbar(`已删除「${task?.title ?? "任务"}」`, {
      label: "撤销",
      run: async () => {
        await Store.restore(id);
        await refreshTasks();
      },
    }, 6000);
  } catch (err) {
    snackbar(humanize(err));
    console.error(err);
  }
}

// ---- Edit ----

function updateEditPreview() {
  const date = ($("#edit-date") as HTMLInputElement).value;
  const time = ($("#edit-time") as HTMLInputElement).value;
  $("#edit-preview").textContent = duePreview(date, time);
  const remindDate = ($("#edit-remind-date") as HTMLInputElement).value;
  const remindTime = ($("#edit-remind-time") as HTMLInputElement).value;
  $("#edit-remind-preview").textContent = remindPreview(remindDate, remindTime);
}

function openEdit(id: string) {
  const task = state.tasks.find((item) => item.id === id);
  if (!task) return;
  editingId = id;
  ($("#edit-title") as HTMLInputElement).value = task.title;
  ($("#edit-notes") as HTMLTextAreaElement).value = task.notes ?? "";
  const due = fieldsFromDue(task.dueAt);
  ($("#edit-date") as HTMLInputElement).value = due.date;
  ($("#edit-time") as HTMLInputElement).value = due.time;
  const remind = fieldsFromDue(task.remindAt);
  ($("#edit-remind-date") as HTMLInputElement).value = remind.date;
  ($("#edit-remind-time") as HTMLInputElement).value = remind.time;
  ($("#edit-repeat") as HTMLSelectElement).value = task.remindRepeat ?? "";
  ($("#edit-priority") as HTMLSelectElement).value = String(task.priority ?? 0);
  ($("#edit-list") as HTMLInputElement).value = task.list ?? "";
  ($("#edit-tags") as HTMLInputElement).value = (task.tags ?? []).join(", ");
  updateEditPreview();
  ($("#edit") as HTMLDialogElement).showModal();
  ($("#edit-title") as HTMLInputElement).focus();
}

function closeEdit() {
  ($("#edit") as HTMLDialogElement).close();
  editingId = "";
}

async function saveEdit() {
  const title = ($("#edit-title") as HTMLInputElement).value.trim();
  if (title === "") {
    snackbar("写一个标题。");
    return;
  }
  let dueAt = "";
  let remindAt = "";
  try {
    dueAt = dueFromFields(($("#edit-date") as HTMLInputElement).value, ($("#edit-time") as HTMLInputElement).value) ?? "";
    remindAt = dueFromFields(($("#edit-remind-date") as HTMLInputElement).value, ($("#edit-remind-time") as HTMLInputElement).value) ?? "";
  } catch (err) {
    snackbar(humanize(err));
    return;
  }
  const input: TaskInput = {
    id: editingId,
    title,
    notes: ($("#edit-notes") as HTMLTextAreaElement).value.trim(),
    priority: Number(($("#edit-priority") as HTMLSelectElement).value),
    dueAt,
    remindAt,
    remindRepeat: ($("#edit-repeat") as HTMLSelectElement).value,
    list: ($("#edit-list") as HTMLInputElement).value.trim(),
    tags: splitTags(($("#edit-tags") as HTMLInputElement).value),
  };
  try {
    await Store.update(input);
    closeEdit();
    await refreshTasks();
    snackbar("已保存");
  } catch (err) {
    snackbar(humanize(err));
    console.error(err);
  }
}

function splitTags(value: string): string[] {
  return value
    .split(/[,，\s]+/)
    .map((tag) => tag.replace(/^#/, "").trim())
    .filter(Boolean);
}

// ---- Drafts ----

function quietText(value: string | undefined): string {
  const text = (value ?? "").trim();
  if (text === "" || /记忆/.test(text) || /memor/i.test(text)) return "";
  return text;
}

function renderDrafts(reply: string) {
  const container = $("#drafts");
  if (draftCards.length === 0) {
    container.hidden = true;
    container.innerHTML = "";
    return;
  }
  container.hidden = false;
  const spoken = quietText(reply);
  container.innerHTML = `
    <div class="drafts__head">
      <strong>确认</strong>
      <span>改完再添加。</span>
    </div>
    ${spoken ? `<p class="reply">${escapeHTML(spoken)}</p>` : ""}
    <div id="draft-items"></div>
    <div class="drafts__actions">
      <m-button type="button" variant="text" id="draft-discard" label="放弃"></m-button>
      <m-button type="button" variant="filled" id="draft-accept" label="${draftCards.length > 1 ? "全部添加" : "添加"}"></m-button>
    </div>`;

  const items = $("#draft-items");
  draftCards = draftCards.map((card) => {
    const due = fieldsFromDue(card.draft.dueAt);
    const remind = fieldsFromDue(card.draft.remindAt);
    const article = document.createElement("article");
    article.className = "draft";
    article.innerHTML = `
      <label class="field"><span class="field__label">标题</span><textarea class="title" rows="1"></textarea></label>
      <label class="field"><span class="field__label">备注</span><textarea class="notes" rows="1"></textarea></label>
      <div class="draft__row">
        <label class="field"><span class="field__label">日期</span><input class="due-date" type="text" inputmode="numeric" placeholder="年-月-日" autocomplete="off" spellcheck="false" /></label>
        <label class="field"><span class="field__label">时间</span><input class="due-time" type="text" inputmode="numeric" placeholder="时:分" maxlength="5" autocomplete="off" spellcheck="false" /></label>
        <label class="field"><span class="field__label">优先级</span>
          <select class="priority">${PRIORITY.map((label, index) => `<option value="${index}">${label}</option>`).join("")}</select>
        </label>
      </div>
      <div class="draft__row">
        <label class="field"><span class="field__label">提醒日期</span><input class="remind-date" type="text" inputmode="numeric" placeholder="年-月-日" autocomplete="off" spellcheck="false" /></label>
        <label class="field"><span class="field__label">提醒时间</span><input class="remind-time" type="text" inputmode="numeric" placeholder="时:分" maxlength="5" autocomplete="off" spellcheck="false" /></label>
        <label class="field"><span class="field__label">重复</span>
          <select class="repeat">
            <option value="">不重复</option>
            <option value="daily">每天</option>
            <option value="weekly">每周</option>
          </select>
        </label>
      </div>
      <div class="draft__row">
        <label class="field"><span class="field__label">清单</span><input class="list" type="text" autocomplete="off" /></label>
        <label class="field"><span class="field__label">标签</span><input class="tags" type="text" autocomplete="off" /></label>
      </div>
      <p class="due-preview"></p>
      <p class="due-preview remind-preview"></p>`;
    items.append(article);
    const title = article.querySelector<HTMLTextAreaElement>("textarea.title")!;
    const notes = article.querySelector<HTMLTextAreaElement>("textarea.notes")!;
    const date = article.querySelector<HTMLInputElement>("input.due-date")!;
    const time = article.querySelector<HTMLInputElement>("input.due-time")!;
    const remindDate = article.querySelector<HTMLInputElement>("input.remind-date")!;
    const remindTime = article.querySelector<HTMLInputElement>("input.remind-time")!;
    const repeat = article.querySelector<HTMLSelectElement>("select.repeat")!;
    const priority = article.querySelector<HTMLSelectElement>("select.priority")!;
    const list = article.querySelector<HTMLInputElement>("input.list")!;
    const tags = article.querySelector<HTMLInputElement>("input.tags")!;
    const preview = article.querySelector("p")!;
    const remindLine = article.querySelector<HTMLElement>(".remind-preview")!;
    title.value = card.draft.title;
    notes.value = card.draft.notes ?? "";
    date.value = due.date;
    time.value = due.time;
    remindDate.value = remind.date;
    remindTime.value = remind.time;
    repeat.value = card.draft.remindRepeat ?? "";
    priority.value = String(card.draft.priority ?? 0);
    list.value = card.draft.list ?? "";
    tags.value = (card.draft.tags ?? []).join(", ");
    const paint = () => {
      preview.textContent = duePreview(date.value, time.value);
      remindLine.textContent = remindPreview(remindDate.value, remindTime.value);
    };
    date.addEventListener("input", paint);
    time.addEventListener("input", paint);
    remindDate.addEventListener("input", paint);
    remindTime.addEventListener("input", paint);
    paint();
    const grow = () => {
      title.style.height = "auto";
      title.style.height = title.scrollHeight + "px";
    };
    title.addEventListener("input", grow);
    queueMicrotask(grow);
    return { draft: card.draft, title, notes, date, time, remindDate, remindTime, repeat, priority, list, tags };
  });
}

function clearDrafts() {
  draftCards = [];
  pendingMemories = [];
  renderDrafts("");
}

function applyAnalysis(result: AnalyzeResult) {
  draftCards = (result.drafts ?? [])
    .filter((draft) => draft.title.trim() !== "")
    .map((draft) => ({ draft }) as DraftCard);
  pendingMemories = result.memories ?? [];
  if (draftCards.length === 0) {
    pendingMemories = [];
    snackbar(quietText(result.reply) || "没听出要做什么。");
    return;
  }
  renderDrafts(result.reply ?? "");
  document.querySelector<HTMLTextAreaElement>("#draft-items textarea.title")?.focus();
}

async function acceptDrafts() {
  const drafts: Draft[] = [];
  for (const card of draftCards) {
    const title = card.title.value.trim();
    if (title === "") continue;
    let dueAt: string | undefined;
    let remindAt: string | undefined;
    try {
      dueAt = dueFromFields(card.date.value, card.time.value);
      remindAt = dueFromFields(card.remindDate.value, card.remindTime.value);
    } catch (err) {
      snackbar(humanize(err));
      return;
    }
    drafts.push({
      ...card.draft,
      title,
      notes: card.notes.value.trim(),
      priority: Number(card.priority.value),
      dueAt,
      remindAt,
      remindRepeat: card.repeat.value || undefined,
      list: card.list.value.trim(),
      tags: splitTags(card.tags.value),
    });
  }
  if (drafts.length === 0) {
    snackbar("至少写一个标题。");
    return;
  }
  const memories = pendingMemories;
  try {
    await Store.createDrafts(drafts, memories);
    clearDrafts();
    await refreshTasks();
    snackbar(drafts.length === 1 ? "加好了" : `加了 ${drafts.length} 个`);
  } catch (err) {
    snackbar(humanize(err));
    console.error(err);
  }
}

// ---- Composer and voice ----

let recordTimer = 0;
let recordStarted = 0;

function setLevels(level: number) {
  const bars = $("#record-levels").querySelectorAll("i");
  bars.forEach((bar, index) => {
    const scale = Math.min(1, 0.28 + level * ((index + 1) / bars.length));
    (bar as HTMLElement).style.transform = `scaleY(${scale})`;
  });
}

function tickRecord() {
  const seconds = Math.max(0, (performance.now() - recordStarted) / 1000);
  const min = Math.floor(seconds / 60);
  const sec = Math.floor(seconds % 60);
  $("#record-time").textContent = `${min}:${String(sec).padStart(2, "0")}`;
}

function setComposerMode(mode: ComposerMode) {
  state.composer = mode;
  $("#composer-form").hidden = mode === "recording" || mode === "requesting";
  $("#record-bar").hidden = mode !== "recording" && mode !== "requesting";
  $("#transcribe-bar").hidden = mode !== "transcribing" && mode !== "parsing";
  $("#record-label").textContent = mode === "requesting" ? "正在打开麦克风…" : "正在录音";
  $("#transcribe-label").textContent = mode === "parsing" ? "正在理解这句话…" : "正在把录音转成文字…";
  $("#mic-button").setAttribute("aria-pressed", String(mode === "recording"));
  window.clearInterval(recordTimer);
  if (mode === "recording") {
    recordStarted = performance.now();
    tickRecord();
    recordTimer = window.setInterval(tickRecord, 250);
  }
}

const recorder = new Recorder({
  onState: (next) => {
    if (next === "recording" || next === "requesting") setComposerMode(next);
    else if (state.composer === "recording" || state.composer === "requesting") setComposerMode("idle");
  },
  onLevel: (level) => setLevels(level),
  onError: (message) => snackbar(humanize(message)),
  onDone: (samples, seconds) => void transcribe(samples, seconds),
});

async function toggleRecording() {
  if (!state.canVoice) {
    snackbar("语音识别还没配置。");
    return;
  }
  if (recorder.isRecording) {
    await recorder.stop();
    return;
  }
  await recorder.start();
}

async function transcribe(samples: Int16Array, seconds: number) {
  setComposerMode("transcribing");
  $("#transcribe-label").textContent = `正在把 ${seconds.toFixed(0)} 秒录音转成文字…`;
  try {
    const source = new Channel<string>();
    const done = Voice.transcribe("zh", source as never);
    const payload = toBase64(samples);
    const step = 24000;
    for (let i = 0; i < payload.length; i += step) {
      await (source as unknown as { send(value: string): Promise<void> }).send(payload.slice(i, i + step));
    }
    (source as unknown as { close(): void }).close();
    const result = await done;
    ($("#composer-input") as HTMLInputElement).value = result.text;
    await submitComposer();
  } catch (err) {
    snackbar(humanize(err));
    console.error(err);
    setComposerMode("idle");
  }
}

async function submitComposer() {
  const input = $("#composer-input") as HTMLInputElement;
  const text = input.value.trim();
  if (text === "") return;
  const submit = $("#composer-submit") as HTMLButtonElement;
  submit.disabled = true;
  setComposerMode("parsing");
  try {
    const result = await Store.parse(text);
    input.value = "";
    applyAnalysis(result);
  } catch (err) {
    snackbar(humanize(err));
    console.error(err);
  } finally {
    submit.disabled = false;
    if (state.composer === "parsing") setComposerMode("idle");
  }
}

// ---- Snackbar ----

let snackAction: (() => void) | null = null;

/** The snackbar is the library's: it animates itself in and out, and reports
 * its action and its dismissal as events. */
function snackbar(message: string, action?: { label: string; run: () => void | Promise<void> }, ms = 4000) {
  const bar = $("#snackbar") as HTMLElement & { show(): void };
  snackAction = action ? () => void action.run() : null;
  bar.setAttribute("message", message);
  if (action) bar.setAttribute("action", action.label);
  else bar.removeAttribute("action");
  bar.setAttribute("duration", String(Math.max(1, Math.round(ms / 1000))));
  bar.show();
}

// ---- Wiring ----

function wire() {
  $("#login-form").addEventListener("submit", (event) => {
    event.preventDefault();
    void connect("login");
  });
  $("#login-register").addEventListener("click", () => void connect("register"));
  loginServer().addEventListener("input", () => {
    $("#login-register").hidden = false;
    renderLoginHelp();
    setLoginError("");
  });

  $("#composer-form").addEventListener("submit", (event) => {
    event.preventDefault();
    void submitComposer();
  });
  $("#mic-button").addEventListener("click", () => void toggleRecording());
  $("#record-stop").addEventListener("click", () => void recorder.stop());
  $("#record-cancel").addEventListener("click", () => {
    recorder.cancel();
    setComposerMode("idle");
  });

  $("#drafts").addEventListener("click", (event) => {
    const target = event.target as HTMLElement;
    if (target.id === "draft-accept") void acceptDrafts();
    if (target.id === "draft-discard") clearDrafts();
  });

  $("#list").addEventListener("click", (event) => {
    const target = event.target as HTMLElement;
    if (target.classList.contains("task__check")) {
      // preventDefault keeps the checkbox from flipping itself, which would
      // also fire change. The stored status is the only thing that toggles.
      event.preventDefault();
      const id = target.closest<HTMLElement>(".task")?.dataset.id;
      if (id) void toggleTask(id);
      return;
    }
    const action = target.closest<HTMLElement>("[data-action]")?.dataset.action;
    const id = target.closest<HTMLElement>(".task")?.dataset.id;
    if (!id || !action) return;
    if (action === "edit") openEdit(id);
    if (action === "delete") void deleteTask(id);
  });
  $("#async-state").addEventListener("click", (event) => {
    if ((event.target as HTMLElement).id === "retry-tasks") void refreshTasks(true);
  });

  $("#edit-form").addEventListener("submit", (event) => {
    event.preventDefault();
    void saveEdit();
  });
  $("#edit-cancel").addEventListener("click", () => closeEdit());
  $("#edit-close").addEventListener("click", () => closeEdit());
  $("#edit-date").addEventListener("input", updateEditPreview);
  $("#edit-time").addEventListener("input", updateEditPreview);
  $("#edit-remind-date").addEventListener("input", updateEditPreview);
  $("#edit-remind-time").addEventListener("input", updateEditPreview);

  $("#sync-button").addEventListener("click", () => void doSync());
  $("#account-button").addEventListener("click", () => {
    const open = Boolean($("#account-menu").hidden);
    setMenu(open);
    if (open) void refreshTelegram();
  });
  $("#telegram-connect").addEventListener("click", () => void connectTelegram());
  $("#logout").addEventListener("click", () => void logout());
  document.addEventListener("click", (event) => {
    if (!(event.target as HTMLElement).closest(".account")) setMenu(false);
  });

  $("#snackbar").addEventListener("action", () => {
    const run = snackAction;
    snackAction = null;
    void run?.();
  });
  $("#snackbar").addEventListener("close", () => {
    snackAction = null;
  });

  document.addEventListener("keydown", (event) => {
    const meta = event.metaKey || event.ctrlKey;
    if (meta && event.key.toLowerCase() === "n") {
      event.preventDefault();
      if (document.body.dataset.screen === "home") ($("#composer-input") as HTMLInputElement).focus();
      else loginServer().focus();
    }
    if (meta && event.shiftKey && event.key.toLowerCase() === "d") {
      event.preventDefault();
      if (document.body.dataset.screen !== "home") return;
      void toggleRecording();
    }
    if (event.key === "Escape") {
      if (recorder.isRecording || state.composer === "requesting") {
        recorder.cancel();
        setComposerMode("idle");
      } else if (!$("#account-menu").hidden) {
        setMenu(false);
      }
    }
  });

  events.tasksChanged.on(() => {
    if (document.body.dataset.screen === "home") void refreshTasks();
  });
  events.syncState.on(({ state: syncState }) => {
    state.syncState = syncState;
    renderSync();
  });
  events.focusComposer.on(() => {
    if (document.body.dataset.screen === "home") ($("#composer-input") as HTMLInputElement).focus();
  });
  events.reminderDue.on((notice) => {
    const text = `${notice.title} ${notice.body}`.trim();
    if (typeof Notification === "undefined") {
      snackbar(text);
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
        else snackbar(text);
      });
      return;
    }
    snackbar(text);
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
  label.textContent = status.url ? "打开 Telegram 点开始" : "";
}

async function refreshTelegram() {
  if (!state.auth.signedIn) return;
  try {
    renderTelegram(await Cloud.telegramStatus());
  } catch {
    // The row stays usable; the next open tries again.
  }
}

async function connectTelegram() {
  if (!state.auth.signedIn) {
    snackbar("先登录才能连接 Telegram");
    return;
  }
  try {
    if ($("#telegram-connect").textContent === "断开 Telegram") {
      await Cloud.telegramDisconnect();
      window.clearInterval(telegramPoll);
      renderTelegram({ linked: false });
      snackbar("已断开 Telegram");
      return;
    }
    const status = await Cloud.telegramConnect();
    renderTelegram(status);
    if (status.url) {
      window.open(status.url, "_blank");
      snackbar("在 Telegram 里点开始");
      window.clearInterval(telegramPoll);
      telegramPoll = window.setInterval(() => {
        void Cloud.telegramStatus()
          .then((next) => {
            if (!next.linked) return;
            window.clearInterval(telegramPoll);
            renderTelegram(next);
            snackbar("Telegram 已连接");
          })
          .catch(() => undefined);
      }, 2000);
      return;
    }
    snackbar(status.code ? `向机器人发送 /start ${status.code}` : "服务器还没有配置 Telegram");
  } catch (err) {
    snackbar(humanize(err));
    console.error(err);
  }
}

async function boot() {
  fillIcons();
  fillIcons(document);
  watchSystemTheme();
  wire();
  $("#composer-hint").textContent = composerHint();
  try {
    const tz = Intl.DateTimeFormat().resolvedOptions().timeZone;
    if (tz) await Store.setTimeZone(tz);
    state.settings = await Store.getSettings();
  } catch (err) {
    console.warn("settings", err);
  }
  try {
    state.auth = await Cloud.state();
  } catch (err) {
    console.warn("auth", err);
  }
  if (state.auth.signedIn) await enterHome();
  else showLogin();
}

// Screenshots drive transient states through this. It is not a control.
const preview = {
  theme(mode: "light" | "dark") {
    forceTheme(mode);
  },
  recording(on: boolean) {
    setComposerMode(on ? "recording" : "idle");
    if (on) setLevels(0.72);
  },
  transcribing(on: boolean) {
    setComposerMode(on ? "transcribing" : "idle");
  },
};
(globalThis as unknown as { __togoPreview: typeof preview }).__togoPreview = preview;

void boot();
