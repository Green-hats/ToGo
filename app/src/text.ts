// Text the page shows: platform shortcuts, 24-hour times, and errors a
// person can read. Raw browser and Go transport errors stay in the console.

import { isCallError } from "mygo-runtime";

const WEEKDAYS = ["周日", "周一", "周二", "周三", "周四", "周五", "周六"];

export function applePlatform(): boolean {
  const platform = navigator.platform || "";
  const agent = navigator.userAgent || "";
  return /Mac|iPhone|iPad/.test(platform) || /Mac OS X/.test(agent);
}

export function voiceShortcut(): string {
  return applePlatform() ? "⌘⇧D" : "Ctrl+Shift+D";
}

/** aria-keyshortcuts uses the ARIA token, not the glyph we show. */
export function voiceAriaShortcut(): string {
  return applePlatform() ? "Meta+Shift+D" : "Control+Shift+D";
}

export function composerHint(): string {
  return `写一句，或按 ${voiceShortcut()} 说话。添加前可以改。`;
}

export function escapeHTML(text: string): string {
  return text.replace(
    /[&<>"']/g,
    (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c] ?? c,
  );
}

function pad(n: number): string {
  return String(n).padStart(2, "0");
}

export interface DueFields {
  date: string;
  time: string;
}

/**
 * fieldsFromDue splits an ISO time into a calendar date and a 24-hour clock.
 *
 * 23:59 is how this app stores "that day, no clock" (the list then omits the
 * time), so the editor shows the date alone.
 */
export function fieldsFromDue(iso: string | undefined): DueFields {
  if (!iso) return { date: "", time: "" };
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return { date: "", time: "" };
  const day = `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}`;
  if (date.getHours() === 23 && date.getMinutes() === 59) return { date: day, time: "" };
  return { date: day, time: `${pad(date.getHours())}:${pad(date.getMinutes())}` };
}

/**
 * dueFromFields reads the editor's date and 24-hour time.
 *
 * The result is an ISO string in the local zone, which is what the list's
 * "明天 15:00" is computed from. An empty pair means "no due time". A date
 * without a clock is stored as 23:59, the app's date-only value.
 */
export function dueFromFields(dateText: string, timeText: string): string | undefined {
  const datePart = dateText.trim();
  const timePart = timeText.trim();
  if (datePart === "" && timePart === "") return undefined;

  let year: number;
  let month: number;
  let day: number;
  if (datePart === "") {
    const now = new Date();
    year = now.getFullYear();
    month = now.getMonth() + 1;
    day = now.getDate();
  } else {
    const match = /^(\d{4})-(\d{2})-(\d{2})$/.exec(datePart);
    if (!match) throw new Error("日期写成 2026-12-06 这样。");
    year = Number(match[1]);
    month = Number(match[2]);
    day = Number(match[3]);
    const check = new Date(year, month - 1, day);
    if (check.getFullYear() !== year || check.getMonth() !== month - 1 || check.getDate() !== day) {
      throw new Error("这个日期不存在。");
    }
  }

  let hour = 23;
  let minute = 59;
  if (timePart !== "") {
    const match = /^(\d{1,2}):(\d{2})$/.exec(timePart);
    if (!match) throw new Error("时间用 24 小时制，例如 15:00。");
    hour = Number(match[1]);
    minute = Number(match[2]);
    if (hour > 23 || minute > 59) throw new Error("时间用 24 小时制，例如 15:00。");
  }
  return new Date(year, month - 1, day, hour, minute, 0, 0).toISOString();
}

/**
 * formatDueLabel matches the list badge the Go side builds ("明天 15:00",
 * "已过期 18:00"), always in 24-hour time, so a draft and the list agree
 * even when the operating system clock is 12-hour.
 */
export function formatDueLabel(iso: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return "";
  const now = new Date();
  const start = new Date(now.getFullYear(), now.getMonth(), now.getDate());
  const dueStart = new Date(date.getFullYear(), date.getMonth(), date.getDate());
  const days = Math.round((dueStart.getTime() - start.getTime()) / 86_400_000);
  const hm = `${pad(date.getHours())}:${pad(date.getMinutes())}`;
  const clock = hm === "23:59" ? "" : hm;
  const withClock = (label: string) => (clock ? `${label} ${clock}` : label);
  if (days < 0) return withClock("已过期");
  if (days === 0) return withClock("今天");
  if (days === 1) return withClock("明天");
  let label = `${date.getMonth() + 1}月${date.getDate()}日`;
  if (days < 7) label += " " + (WEEKDAYS[date.getDay()] ?? "");
  return withClock(label);
}

export function duePreview(dateText: string, timeText: string): string {
  if (dateText.trim() === "" && timeText.trim() === "") return "没有截止时间";
  try {
    const iso = dueFromFields(dateText, timeText);
    return iso ? formatDueLabel(iso) : "没有截止时间";
  } catch {
    return "日期写成 2026-12-06，时间写成 15:00。";
  }
}

export function remindPreview(dateText: string, timeText: string): string {
  if (dateText.trim() === "" && timeText.trim() === "") return "没有提醒";
  try {
    const iso = dueFromFields(dateText, timeText);
    return iso ? "提醒 " + formatDueLabel(iso) : "没有提醒";
  } catch {
    return "日期写成 2026-12-06，时间写成 15:00。";
  }
}

function rawMessage(cause: unknown): string {
  if (isCallError(cause)) return cause.message;
  if (cause instanceof Error) return cause.message;
  return String(cause ?? "");
}

function isTransportError(raw: string): boolean {
  return (
    /dial tcp|connection refused|connection reset|no such host|i\/o timeout|network is unreachable|tls:|x509:|EOF|context deadline|Client\.Timeout|fetch failed|Failed to fetch|ECONNREFUSED|ENOTFOUND|EAI_AGAIN|temporarily unavailable/i.test(
      raw,
    ) || /^(Get|Post|Put|Patch|Delete|Head) ["']https?:/i.test(raw)
  );
}

/**
 * humanize turns a failure into one sentence.
 *
 * App errors are already written for the screen ("先填写服务器地址") and
 * pass through. Transport failures and WebRTC device errors do not: those
 * strings are Go and browser dumps.
 */
export function humanize(cause: unknown): string {
  const raw = rawMessage(cause).trim();
  if (raw === "") return "出了点问题，请再试一次。";
  if (isTransportError(raw) || raw.startsWith("sync: ")) {
    return "连不上服务器，请检查地址或稍后再试。";
  }
  if (/NotAllowedError|Permission denied/i.test(raw)) {
    return "没有麦克风权限。请在系统设置里允许 ToGo 使用麦克风。";
  }
  if (
    /OverconstrainedError|NotFoundError|NotReadableError|DevicesNotFoundError|Invalid constraint|Requested device not found/i.test(
      raw,
    )
  ) {
    return "没有可用的麦克风。";
  }
  return raw;
}
