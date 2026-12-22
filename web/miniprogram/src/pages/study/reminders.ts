import { ORIGIN } from "../../api.ts";
import { binding, forget } from "../../tablet.ts";

type Device = NonNullable<ReturnType<typeof binding>>;
const labels = {
  scheduled: "待提醒", due: "已到点", claimed: "已领取", received: "已收到，未证实播完",
  played: "已播放", confirmed: "本人已确认", missed: "已错过", unconfirmed: "未确认播完", canceled: "已取消",
};
type Status = keyof typeof labels;
type Row = { id: string; text: string; when: string; status: Status };
type Audio = { id: string; delivery?: string; bytes: ArrayBuffer };
const token = (v: unknown) => typeof v === "string" && /^[a-f0-9]{32}$/.test(v);
const replayable = (r: Row) => ["missed", "unconfirmed", "played", "confirmed"].includes(r.status);

function parseRow(r: any): Row {
  if (!token(r?.id) || r.recipient !== "self" || r.zone !== "Asia/Shanghai" ||
      typeof r.text !== "string" || !r.text.trim() || r.text.length > 512 ||
      !Object.prototype.hasOwnProperty.call(labels, r.status) ||
      typeof r.due !== "string" || !r.due.endsWith("Z")) throw Error();
  const date = new Date(Date.parse(r.due.replace(/\.\d+Z$/, "Z")) + 8 * 3600000);
  const when = date.getUTCMonth() + 1 + "月" + date.getUTCDate() + "日 " + date.toISOString().slice(11, 16);
  return { id: r.id, text: r.text, status: r.status, when };
}

// Owned by the study page. Only public display fields go into setData.
// The server owns deadlines. A foreground visit never retries a lost claim.
export class Reminders {
  private rows: Row[] = [];
  private receipts = new Map<string, string>();
  private active = false;
  private verified = false;
  private hadAccess = false;
  onVerified?: () => void;

  canDeliver(device: Device) {
    return this.verified && this.matches(device) && this.current(this.epoch);
  }
  private epoch = 0;
  private timer?: number;
  private busy = false;
  private task: any;
  private pending?: Audio;
  private playing?: Audio;
  private stop?: () => void;
  private completed?: Audio;
  private note = "";

  constructor(device: Device, update: (fields: object) => void, visible: () => boolean,
              quiet: () => boolean, mute: (playing: boolean) => void, expired: () => void) {
    this.expired = expired;
    this.device = device;
    this.update = update;
    this.visible = visible;
    this.quiet = quiet;
    this.mute = mute;
  }
  private expired: () => void;
  private device: Device;
  private update: (fields: object) => void;
  private visible: () => boolean;
  private quiet: () => boolean;
  private mute: (playing: boolean) => void;

  matches(d?: Device) {
    return d?.device_id === this.device.device_id && d.credential === this.device.credential;
  }

  show() {
    if (this.active) return;
    this.active = true;
    this.poll();
  }

  hide() {
    this.active = false;
    this.hadAccess = false;
    this.verified = false;
    this.update({ reminderVoice: false });
    this.epoch++;
    clearTimeout(this.timer);
    this.busy = false;
    this.pending = this.completed = undefined;
    this.interrupt();
    this.rows = [];
    this.note = "";
    this.render();
    const task = this.task;
    this.task = undefined;
    try { task?.abort(); } catch {}
  }

  interrupt() {
    this.stop?.();
  }

  private current(epoch: number) {
    if (!this.active || this.epoch !== epoch) return false;
    if (this.visible() && this.matches(binding())) return true;
    this.receipts.clear();
    this.hide();
    return false;
  }

  private render() {
    this.update({
      reminderNote: this.note,
      reminderBusy: this.busy || !!this.playing || !!this.pending,
      reminders: this.rows.map(r => ({
        id: r.id, text: r.text, when: r.when, label: labels[r.status],
        confirm: r.status === "played" && this.receipts.has(r.id),
        replay: replayable(r) ? (r.status === "missed" || r.status === "unconfirmed" ? "补听" : "重听") : "",
      })),
    });
  }

  private async request(epoch: number, path = "", headers: Record<string, string> = {}) {
    if (!this.current(epoch)) throw Error();
    const r = await new Promise<any>((resolve, reject) => {
      this.task = wx.request({
        url: ORIGIN + "/api/tablet/reminders" + path, method: path ? "POST" : "GET",
        timeout: path === "/audio" ? 15000 : 6000, enableCache: false,
        header: { Authorization: "Bearer " + this.device.credential, ...headers },
        success: resolve, fail: reject,
      });
    });
    if (!this.current(epoch)) throw Error();
    this.task = undefined;
    if ([401, 403, 404].includes(r.statusCode)) {
      this.receipts.clear();
      // An unreadable binding can temporarily look like a disabled feature.
      // Retry only if this foreground visit already had an authorized list.
      if (!this.hadAccess || r.statusCode === 401) this.hide();
      if (r.statusCode === 401) {
        try { forget(this.device.device_id); } catch {}
        this.expired();
      }
    }
    if (r.statusCode !== 200) throw r.statusCode;
    return r.data;
  }

  private async receipt(epoch: number, delivery: string, status: Status) {
    const data = await this.request(epoch, "/receipt", {
      "X-Reminder-Delivery": delivery, "X-Reminder-Receipt": status,
    });
    if (!this.current(epoch) || data?.status !== status) throw Error();
  }

  private async load(epoch: number) {
    const data = await this.request(epoch);
    if (!this.current(epoch) || !Array.isArray(data?.items) || data.items.length > 128) throw Error();
    this.rows = data.items.map(parseRow);
    this.hadAccess = this.verified = true;
    this.onVerified?.();
    if (!this.current(epoch)) return;
    this.note = "";
    for (const id of this.receipts.keys())
      if (!this.rows.some(r => r.id === id && r.status === "played")) this.receipts.delete(id);
    const allowed = (a: Audio) => this.rows.some(r => r.id === a.id &&
      (a.delivery ? r.status === "received" : replayable(r)));
    if (this.playing && !allowed(this.playing)) this.interrupt();
    if (this.pending && !allowed(this.pending)) this.pending = undefined;
    this.render();
  }

  private async fetchAudio(epoch: number, id: string, delivery?: string) {
    const headers: Record<string, string> = { "X-Reminder-ID": id };
    if (delivery) headers["X-Reminder-Delivery"] = delivery;
    const data = await this.request(epoch, "/audio", headers);
    if (!this.current(epoch) || data?.id !== id || data.rate !== 24000 ||
        typeof data.pcm !== "string" || data.pcm.length > 1920000) throw Error();
    const bytes = wx.base64ToArrayBuffer(data.pcm);
    if (!(bytes instanceof ArrayBuffer) || !bytes.byteLength || bytes.byteLength % 2 ||
        bytes.byteLength > 1440000) throw Error();
    this.pending = { id, delivery, bytes };
    this.note = "";
    this.play(epoch);
  }

  private play(epoch: number) {
    if (!this.pending || !this.current(epoch) || !this.quiet()) return;
    // A deferred resume callback belongs only to this playback attempt.
    const item = { ...this.pending };
    this.pending = undefined;
    const ctx: AudioContext = wx.createWebAudioContext();
    this.playing = item;
    let source: AudioBufferSourceNode | undefined, timer: number, started = false;
    const finish = (natural = false, preempted = false) => {
      if (this.playing !== item) return;
      this.playing = this.stop = undefined;
      clearTimeout(timer);
      const played = natural && started && ctx.state === "running";
      if (source) {
        source.onended = null;
        if (!played) try { source.stop(); } catch {}
      }
      try { ctx.close().catch(() => {}); } catch {}
      if (started) this.mute(false);
      if (!this.current(epoch)) return;
      if (preempted && !started && item.delivery) {
        this.pending = item;
        this.render();
        return;
      }
      if (played && item.delivery) {
        this.completed = item;
        this.flush();
      } else {
        this.note = played ? "" : "播报中断，稍后可补听。";
        this.render();
      }
    };
    this.stop = () => finish(false, true);
    timer = setTimeout(() => finish(), 5000 + Math.ceil(item.bytes.byteLength / 48));
    const start = () => {
      if (this.playing !== item || !this.current(epoch)) return;
      if (!this.quiet()) return finish(false, true);
      if (ctx.state !== "running") return finish();
      const pcm = new DataView(item.bytes);
      const buffer = ctx.createBuffer(1, pcm.byteLength / 2, 24000);
      const samples = buffer.getChannelData(0);
      for (let i = 0; i < samples.length; i++) samples[i] = pcm.getInt16(2 * i, true) / 32768;
      source = ctx.createBufferSource();
      source.buffer = buffer;
      source.connect(ctx.destination);
      source.onended = () => finish(true);
      source.start();
      started = true;
      this.mute(true);
    };
    try {
      if (ctx.state === "suspended") void ctx.resume().then(start).catch(() => finish());
      else start();
    } catch { finish(); }
  }

  private flush() {
    const item = this.completed;
    if (!item?.delivery || this.busy) return;
    this.completed = undefined;
    const delivery = item.delivery;
    // Keep the delivery in memory if the reply gets lost. Confirmation
    // still requires a successful receipt or a fresh server row marked played.
    this.receipts.set(item.id, delivery);
    void this.run(async epoch => {
      await this.receipt(epoch, delivery, "played");
      if (!this.current(epoch)) return;
      const row = this.rows.find(r => r.id === item.id);
      if (row) row.status = "played";
    });
  }

  private async run(action: (epoch: number) => Promise<void>) {
    const epoch = this.epoch;
    if (this.busy || !this.current(epoch)) return;
    clearTimeout(this.timer);
    this.busy = true;
    this.render();
    try { await action(epoch); }
    catch (error) {
      if (!this.current(epoch)) return;
      this.interrupt();
      this.pending = this.completed = undefined;
      this.rows = [];
      this.verified = false;
      this.update({ reminderVoice: false });
      this.note = error === 429 ? "请等十秒再试。" : "提醒暂时不可用，请稍后再试。";
    } finally {
      if (this.current(epoch)) {
        this.busy = false;
        this.render();
        if (this.completed) this.flush();
        else this.timer = setTimeout(() => this.poll(), this.verified ? 3000 : 10000);
      }
    }
  }

  poll() {
    void this.run(async epoch => {
      await this.load(epoch);
      if (!this.current(epoch) || this.playing || this.completed || !this.quiet()) return;
      if (this.pending) return this.play(epoch);
      if (!this.rows.some(r => r.status === "due")) return;
      const claim = await this.request(epoch, "/claim");
      if (!this.current(epoch) || claim?.status === "empty") return;
      const row = parseRow(claim);
      const delivery = claim.delivery_id;
      if (row.status !== "claimed" || !token(delivery)) throw Error();
      await this.receipt(epoch, delivery, "received");
      if (!this.current(epoch)) return;
      row.status = "received";
      this.rows = [row, ...this.rows.filter(r => r.id !== row.id)];
      this.render();
      await this.fetchAudio(epoch, row.id, delivery);
    });
  }

  confirm(id: string) {
    const row = this.rows.find(r => r.id === id);
    const delivery = this.receipts.get(id);
    if (!row || row.status !== "played" || !delivery) return;
    void this.run(async epoch => {
      await this.receipt(epoch, delivery, "confirmed");
      if (!this.current(epoch)) return;
      row.status = "confirmed";
      this.receipts.delete(id);
      this.note = "";
    });
  }

  replay(id: string) {
    if (this.playing || this.pending || !this.rows.some(r => r.id === id && replayable(r))) return;
    void this.run(async epoch => {
      await this.load(epoch);
      if (!this.current(epoch) || !this.rows.some(r => r.id === id && replayable(r))) return;
      if (!this.quiet()) { this.note = "请等对话或自检结束再听。"; return; }
      await this.fetchAudio(epoch, id);
    });
  }
}
