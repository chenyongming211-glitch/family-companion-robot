import { ORIGIN } from "../../api.ts";
import { binding, forget } from "../../tablet.ts";
import { discard } from "./audio.ts";

type Device = NonNullable<ReturnType<typeof binding>>;
export type CaptureMode = "new" | "revise" | "retry";
type Target = {
  base: string | undefined | null; // null until first GET, undefined for empty
  revision?: Revision;
};
type Revision = Pick<Progress, "task_id" | "request_id" | "version" | "photo_id">;
type Progress = {
  status: "empty" | "pending" | "ready" | "retake" | "unknown" | "failed" | "canceled";
  ref?: string; task_id?: string; request_id?: string; photo_id?: string; version?: number;
  message: string;
};
type Upload = { task: string; request: string; data: ArrayBuffer };
type Action = "read" | "cancel" | "clear" | Upload;
type Operation = { request?: any; uploading?: boolean };
const uuid = /^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$/;
const uncertain = "暂时无法确认，请先刷新查看，不用重复提交。";

function sameRevision(a: Revision, b: Revision) {
  return a.task_id === b.task_id && a.request_id === b.request_id && a.version === b.version;
}

function validPhotoID(value: unknown): value is string {
  return typeof value === "string" && /^[0-9a-f]{32}$/.test(value);
}

function readableAnalysisText(value: unknown): value is string {
  return typeof value === "string" && !/[\uFFFD\p{Cs}]/u.test(value) &&
    /[^\p{White_Space}\p{Cc}\p{Cf}]/u.test(value);
}

function progress(r: any, action: Action, current?: Progress): Progress | undefined {
  if (!r || (action === "clear" && r.status !== "empty") ||
      (action === "cancel" && r.status !== "canceled") ||
      (typeof action === "object" && (r.task_id !== action.task || r.request_id !== action.request ||
        r.answer_source === "oral" || r.oral_condition === true))) return;
  if (r.status === "empty")
    return Object.keys(r).length === 1 ? { status: "empty", message: "拍下题目和答案，确认后再检查。" } : undefined;
  if (typeof r.ref !== "string" || !/^[A-Za-z0-9_-]{1,2048}$/.test(r.ref) ||
      typeof r.task_id !== "string" || !uuid.test(r.task_id) ||
      typeof r.request_id !== "string" || !uuid.test(r.request_id) ||
      !Number.isSafeInteger(r.version) || r.version < 1 ||
      (r.answer_source !== undefined && r.answer_source !== "oral") ||
      (r.oral_condition !== undefined && typeof r.oral_condition !== "boolean")) return;

  let photo_id = validPhotoID(r.photo_id) ? r.photo_id : undefined;
  if (action === "cancel") {
    if (!current?.ref || r.ref !== current.ref || !sameRevision(current, r)) return;
    // Only an omitted marker can inherit the photo from the pending check.
    if (r.photo_id === undefined) photo_id = current.photo_id;
    else if (!photo_id || (current.photo_id && current.photo_id !== photo_id)) return;
  }
  let source = r.oral_condition ? "题图和你补充的条件" : "题图";
  if (r.answer_source === "oral") {
    if (r.status === "ready" && r.verdict === "unanswered") return;
    source = r.oral_condition ? "你说的条件和答案" : "你说的答案";
  } else if (r.status === "ready" && r.verdict !== "unanswered") {
    source = r.oral_condition ? "你补充的条件和照片上的答案" : "照片上的答案";
  }
  let message: string;
  switch (r.status) {
    case "pending": message = "正在检查" + source + "，可以继续聊天。"; break;
    case "ready": {
      const titles: Record<string, string> = {
        correct: "做对了", incorrect: "再检查一下", partial: "部分做对了", unanswered: "作答区是空白，先想一想",
      };
      if (typeof r.verdict !== "string" || !Object.prototype.hasOwnProperty.call(titles, r.verdict) ||
          !readableAnalysisText(r.hint) ||
          (r.clarification !== undefined && r.clarification !== "")) return;
      message = titles[r.verdict] + "（" + source + "）\n" + r.hint;
      break;
    }
    case "retake":
      if (r.verdict !== "insufficient" || !readableAnalysisText(r.clarification) ||
          (r.hint !== undefined && r.hint !== "")) return;
      message = "需要补充信息（" + source + "）\n" + r.clarification;
      break;
    case "unknown": message = "检查结果未知（" + source + "）。没有自动重试。"; break;
    case "failed":
      message = photo_id ? "没能完成检查（" + source + "）。题图还在，没有自动重试。" : "这次没能完成检查。无法确认题图，请重新拍题。";
      if (photo_id && r.voice_retry === true) message += "可以说“请按刚才的材料再检查一次”。";
      break;
    case "canceled": message = "已停止检查。"; break;
    default: return;
  }
  return { status: r.status, ref: r.ref, version: r.version, task_id: r.task_id, request_id: r.request_id, photo_id, message };
}

// An oral correction changes the revision but keeps the same photo. A
// cancellation receipt can omit its marker. A failed recovery without one
// means the server could not verify the stored photo, even at the same ref.
function keepsPreview(current: Progress | undefined, next: Progress, uploaded: boolean) {
  if (next.status === "failed" && !next.photo_id) return false;
  if (uploaded) return true;
  if (!current?.ref || !next.ref || current.photo_id !== next.photo_id) return false;
  if (current.ref === next.ref) return sameRevision(current, next);
  return !!current.photo_id && current.task_id === next.task_id;
}

// Cancellation leaves the server ref unchanged. Pin what the child saw
// before opening the camera, including across the reconnect afterwards.
function uploadBase(task: Progress) {
  return task.status === "canceled" ? "canceled_" + task.ref : task.ref;
}

function revisionIdentity({ task_id, request_id, version, photo_id }: Progress): Revision {
  return { task_id, request_id, version, photo_id };
}

function randomIDs() {
  return new Promise<ArrayBuffer>((resolve, reject) => wx.getRandomValues({
    length: 32, success: (r: any) => resolve(r.randomValues), fail: reject,
  }));
}

function makeID(bytes: Uint8Array) {
  bytes[6] = (bytes[6] & 15) | 64;
  bytes[8] = (bytes[8] & 63) | 128;
  return Array.from(bytes, (byte, i) =>
    ([4, 6, 8, 10].includes(i) ? "-" : "") + byte.toString(16).padStart(2, "0")).join("");
}

export const initialHomework = {
  homeworkPhoto: "", homeworkDraft: false, homeworkRetry: false, homeworkBusy: false, homeworkStatus: "",
  homeworkNote: "", homeworkEnabled: false, homeworkCheck: "", homeworkCurrent: false,
};

// One child's foreground page. A camera trip can carry a target identity across
// calls, never a voice lease or a pending upload.
export class Homework {
  private device: Device;
  private update: (fields: object) => void;
  private authorized: () => boolean;
  private end: (note: string) => void;
  private session = "";
  private current?: Progress;
  private photo = "";
  // A contradictory read (null) invalidates the draft until removal. A new
  // camera trip starts unverified (undefined), even when retrying a draft.
  private draft?: Target & { loaded: boolean; verified?: Progress | null; conflict?: boolean; updated?: boolean };
  private operation?: Operation;
  private changed = false;
  private timer?: number;

  constructor(device: Device, update: (fields: object) => void, authorized: () => boolean, end: (note: string) => void) {
    this.device = device;
    this.update = update;
    this.authorized = authorized;
    this.end = end;
  }

  valid() {
    const device = binding();
    return this.authorized() && device?.device_id === this.device.device_id && device.credential === this.device.credential;
  }

  private get staleDraft() {
    return !!this.draft && (this.draft.verified === null || (!!this.current && this.draft.base !== uploadBase(this.current)));
  }

  target(mode: CaptureMode): Target | undefined {
    if (this.operation || !this.valid()) return;
    // Retrying only replaces the pixels. Keep the original target even
    // when disconnected, until the next successful read checks its base.
    if (mode === "retry") {
      if (!this.draft || this.staleDraft || this.draft.conflict) return;
      return { revision: this.draft.revision, base: this.draft.base };
    }
    if (this.draft) return;
    if (mode === "revise") {
      if (!this.current?.ref) return;
      return { revision: revisionIdentity(this.current), base: uploadBase(this.current) };
    }
    return { base: this.current ? uploadBase(this.current) : null };
  }

  preview(path: string, target: Target, note: string) {
    if (!this.valid()) return discard(path);
    this.photo = path;
    this.draft = path ? { ...target, loaded: false } : undefined;
    this.render(note || "先点“开始对话”，再点“检查”上传这张照片。");
  }

  // Exporting the JPEG does not mean the page has displayed the preview.
  previewLoaded(path: string) {
    if (!this.draft || this.draft.loaded || path !== this.photo || !this.valid()) return;
    this.draft.loaded = true;
    // Preserve any connection, progress or error message until the next read.
    if (this.current && !this.operation && !this.staleDraft) this.render();
  }

  remove(note = "") {
    if (!this.photo) return;
    // Once the POST starts, losing the local image cannot invalidate the
    // submission. Leave the displayed progress and task controls untouched.
    const localOnly = !this.draft || this.operation?.uploading;
    this.discardPhoto();
    if (localOnly) {
      this.update({ homeworkPhoto: "", homeworkDraft: false, homeworkRetry: false, homeworkCheck: "" });
      return;
    }
    this.render(note);
  }

  private discardPhoto() {
    discard(this.photo);
    this.photo = "";
    this.draft = undefined;
  }

  open(session: string) {
    this.session = session;
    if (!session) return this.render("本次对话不能检查作业，照片不会上传。");
    this.read();
  }

  private render(note = "") {
    const { current, draft } = this;
    const stale = this.staleDraft;
    if (!note && draft) note = stale ? "原题已变更，请移除预览后重新拍题。"
      : current && !draft.loaded ? "正在加载预览，请看清题目和答案后再检查。"
      : current && draft.updated ? "原题已更新，新照片还没提交。请核对后点“再检查”。"
      : current ? (draft.revision ? "这张照片将更新原题。" : current.ref ? "检查后会替换上一题。" : "请确认题目朝上，数字和符号都清楚。")
      : "照片还没提交，请先刷新。";
    this.update({
      homeworkPhoto: this.photo, homeworkDraft: !!draft, homeworkRetry: !!draft && !stale && !draft.conflict,
      homeworkEnabled: !!this.session,
      homeworkBusy: !!this.operation, homeworkStatus: current?.status || "",
      homeworkNote: note || current?.message || "", homeworkCurrent: !draft && !!current?.ref,
      homeworkCheck: draft?.loaded && current && !stale ? (draft.revision ? "再检查" : "检查") : "",
    });
  }

  private available() {
    if (!this.session) return false;
    if (this.valid()) return true;
    this.end("授权已变化，请重新开始。");
    return false;
  }

  read(changed = false) {
    if (!this.available()) return;
    if (this.operation) {
      if (changed) this.changed = true;
      return;
    }
    this.send("read");
  }

  stop(clear: boolean) {
    if (!this.available() || this.operation || this.draft || !this.current?.ref) return;
    if (!clear) {
      if (this.current.status === "pending") this.send("cancel");
      return;
    }

    // Keep the displayed task fixed until the dialog closes. A spoken
    // correction or cancellation invalidates this decision even at the same ref.
    clearTimeout(this.timer);
    const dialog = this.operation = {};
    this.render();
    const finish = (confirmed: boolean, failed = false) => {
      if (this.operation !== dialog || !this.available()) return;
      this.operation = undefined;
      if (this.changed) return this.send("read", "题目有更新，未清除。正在查询…");
      if (confirmed) return this.send("clear");
      this.render(failed ? "未能打开确认窗口，未清除这道题。" : "");
      this.scheduleRead();
    };
    try {
      wx.showModal({
        title: "清除这道题？",
        content: "将删除云端保存的题图、口述补充、检查结果和相关追问。清除后无法恢复。",
        cancelText: "保留", confirmText: "清除", confirmColor: "#a13d59",
        success: (result: any) => finish(result?.confirm === true),
        fail: () => finish(false, true),
      });
    } catch {
      finish(false, true);
    }
  }

  async check() {
    if (!this.available() || this.operation || !this.current || !this.draft?.loaded ||
        this.staleDraft || !this.photo) return;
    const op = this.operation = {};
    clearTimeout(this.timer);
    this.render("正在准备照片…");
    try {
      const raw = await randomIDs();
      if (this.operation !== op || !this.available()) return;
      if (!this.draft || !(raw instanceof ArrayBuffer) || raw.byteLength !== 32) throw Error();
      const task = this.draft.revision ? this.draft.revision.task_id : makeID(new Uint8Array(raw, 0, 16));
      const request = makeID(new Uint8Array(raw, 16, 16));
      if (!task || task === request) throw Error();
      const data = await new Promise<ArrayBuffer>((resolve, reject) => wx.getFileSystemManager().readFile({
        filePath: this.photo, success: (r: any) => resolve(r.data), fail: reject,
      }));
      if (this.operation !== op || !this.available()) return;
      if (!this.draft || !(data instanceof ArrayBuffer) || !data.byteLength || data.byteLength > 8 << 20) throw Error();
      if (!this.changed) return this.send({ task, request, data });
    } catch {
      if (this.operation !== op || !this.available()) return;
    }
    this.operation = undefined;
    if (this.changed) return this.read();
    this.render("未能准备照片，请更新微信或重拍。");
    this.scheduleRead();
  }

  private scheduleRead() {
    if (this.changed) this.read();
    else if (this.current?.status === "pending") this.timer = setTimeout(() => this.read(), 3000);
  }

  private send(action: Action, notice?: string) {
    clearTimeout(this.timer);
    this.changed = false;
    const op: Operation = { uploading: typeof action === "object" };
    this.operation = op;
    const current = this.current;
    const base = typeof action === "object" ? this.draft?.base ?? undefined : current?.ref;
    const header: Record<string, string> = {
      Authorization: "Bearer " + this.device.credential, "X-Session-ID": this.session,
    };
    if (action !== "read" && base) header["X-Homework-Base"] = base;
    if (typeof action === "object") {
      header["Content-Type"] = "image/jpeg";
      header["X-Homework-Task"] = action.task;
      header["X-Homework-Request"] = action.request;
    }
    this.render(notice ?? (action === "read" ? "正在查询…" : typeof action === "object" ? "正在提交…" : "正在处理…"));
    const finish = (response?: any) => {
      if (this.operation !== op || !this.available()) return;
      this.operation = undefined;
      const status = response?.statusCode;
      if (status === 401 || status === 403 || status === 404) {
        if (status === 401) {
          try { forget(this.device.device_id); } catch {}
        }
        return this.end(status === 401 ? "授权已失效，请联系家长。" : "本次连接已失效，请重新开始。");
      }
      const data = response?.data;
      // Older results can omit the marker. A damaged one also breaks the
      // draft's link to the original photo, even if other fields are invalid.
      const damagedMarker = status === 200 && (data?.status === "ready" || data?.status === "retake") &&
        data.photo_id !== undefined && !validPhotoID(data.photo_id);
      const next = status === 200 && !damagedMarker && progress(data, action, current);
      if (!next) {
        // A rejected revision can race a spoken correction. Only a GET
        // may follow, never a retry of the upload or an uncertain write.
        if (status === 409 && typeof action === "object" && this.draft?.revision && this.current?.photo_id) {
          this.draft.conflict = true;
          this.current = undefined;
          return this.read();
        }
        this.current = undefined;
        if (action !== "read" || !this.draft) this.discardPhoto();
        else if (damagedMarker && this.draft.revision) {
          this.draft.verified = null;
          this.draft.conflict = undefined;
        }
        if (action === "read") this.render("没查到最新进度，请先刷新，再问作业。");
        else this.render(status === 409 ? "题目已更新，请刷新后再操作。" : status === 413 ? "照片太大，请刷新后重拍。" : uncertain);
      } else {
        let notice = "";
        const uploaded = typeof action === "object";
        if (uploaded) this.draft = undefined;
        if (this.draft) {
          // A photo taken before connecting cannot acknowledge a cancellation
          // first seen on this read. Only a fresh capture can do that.
          if (this.draft.base === null) this.draft.base = next.ref;
          // The first read after a camera trip must still match exactly.
          // During this call, a higher version on the same stored photo
          // can only be a spoken change or a recalculation.
          const previous = this.draft.verified;
          if (previous?.photo_id &&
              previous.task_id === next.task_id && previous.photo_id === next.photo_id &&
              next.ref !== previous.ref && (next.version ?? 0) > (previous.version ?? 0) &&
              next.status !== "canceled") {
            this.draft.base = uploadBase(next);
            this.draft.revision = revisionIdentity(next);
            this.draft.updated = true;
            this.draft.conflict = undefined;
          } else if (this.draft.conflict) {
            this.discardPhoto();
            notice = "未能确认原题，这张照片未被接受。请核对后重新拍题。";
          }
          if (this.draft?.revision && previous !== null) {
            const original = this.draft.revision;
            const samePhoto = next.photo_id !== undefined && original.photo_id === next.photo_id;
            // A missing original can be replaced explicitly. Keep its pinned
            // marker for later reads, but never advance from a markerless read.
            const missing = data.photo_id === undefined && (next.status === "failed" || next.status === "canceled");
            this.draft.verified = this.draft.base === uploadBase(next) && sameRevision(original, next) &&
              (samePhoto || missing) ? next : null;
          }
        } else if (this.photo && !keepsPreview(current, next, uploaded)) {
          this.discardPhoto();
        }
        this.current = next;
        // Keep the verified base for the next GET without displaying a superseded result.
        if (!this.changed) this.render(notice);
      }
      // A voice change can race any request. Only a read may follow.
      this.scheduleRead();
    };
    try {
      op.request = wx.request({
        url: ORIGIN + "/api/tablet/homework" + (action === "cancel" ? "/cancel" : ""),
        method: action === "read" ? "GET" : action === "clear" ? "DELETE" : "POST",
        header, timeout: 25000, enableCache: false,
        ...(typeof action === "object" ? { data: action.data } : {}),
        success: finish, fail: () => finish(),
      });
    } catch { finish(); }
  }

  close() {
    clearTimeout(this.timer);
    const op = this.operation;
    this.operation = undefined;
    this.changed = false;
    this.session = "";
    this.current = undefined;
    this.discardPhoto();
    try { op?.request?.abort?.(); } catch {}
    this.update(initialHomework);
  }
}
