import { ORIGIN } from "../../api.ts";
import { binding, forget, secret } from "../../tablet.ts";
import type { Reminders } from "./reminders.ts";
import { AudioCheck } from "./audio.ts";

const idleNote = "正在对话，随时可以说话。";

type Pending = { source: AudioBufferSourceNode; ended: boolean };
type Reply = { id: number; accepted: number; completed: number; terminal?: "played" | "drained" };

// One foreground call. Every async callback belongs to this instance.
// Queue admission, source completion and terminal acknowledgement are distinct.
export class VoiceCall {
  private closed = false;
  private socket: any;
  private microphone?: AudioCheck;
  private context?: AudioContext;
  private session = "";
  private timeout?: number;
  private playbackTimeout?: number;
  private nextStart = 0;
  private reply?: Reply;
  private note = idleNote;
  private playbackOwnsNote = false;
  private pending: Pending[] = [];
  private remainder = new Uint8Array(0);
  private sequence = 0;
  private sending = 0;
  private update: (calling: boolean, note: string) => void;

  private homework: (session?: string) => void;

  private device?: ReturnType<typeof binding>;
  private reminderOffered = false;
  private awaitingReminders = false;
  private acknowledged = false;
  onReminderAvailability?: (available: boolean) => void;
  private reminders?: Reminders;
  private interruptReminder: () => void;
  private quietAfter = 0;
  private mutedUntil = 0;

  reminderQuiet() {
    return !this.closed && !!this.microphone && !!this.session && !this.pending.length &&
      (!this.reply || !!this.reply.terminal) && Date.now() >= this.quietAfter;
  }

  reminderPlaying(playing: boolean) {
    this.mutedUntil = playing ? Infinity : Date.now() + 250;
  }

  enableReminders() {
    if (this.closed || !this.sequence || !this.device) return;
    const available = this.context?.state === "running" && !!this.reminders?.canDeliver(this.device);
    if (this.acknowledged) {
      this.onReminderAvailability?.(available);
      return;
    }
    if (!this.reminderOffered || !available) return;
    this.reminderOffered = false;
    this.awaitingReminders = true;
    this.send(JSON.stringify({ type: "reminder_ready", session_id: this.session }));
  }

  constructor(update: (calling: boolean, note: string) => void, homework: (session?: string) => void, interruptReminder = () => {}, reminders?: Reminders) {
    this.reminders = reminders;
    this.interruptReminder = interruptReminder;
    this.homework = homework;
    this.update = update;
  }

  start() {
    const device = binding();
    if (!device) return this.end("请先由家长授权这台平板。");
    this.device = device;
    this.update(true, "正在连接小满…");
    this.timeout = setTimeout(() => this.end("连接超时，请重新开始。"), 20000);
    try {
      wx.request({
        url: ORIGIN + "/api/tablet/ticket",
        method: "POST",
        timeout: 10000,
        enableCache: false,
        header: { Authorization: "Bearer " + device.credential, "Content-Type": "application/json" },
        success: (r: any) => {
          if (this.closed) return;
          if (r.statusCode === 401) {
            try {
              forget(device.device_id);
            } catch {}
            return this.end("授权已失效，请联系家长。");
          }
          if (r.statusCode !== 200 || !secret(r.data?.ticket))
            return this.end("暂时无法通话，请稍后再试。");
          this.connect(r.data.ticket);
        },
        fail: () => this.end("无法连接，请检查网络。"),
      });
    } catch {
      this.end("无法连接，请检查网络。");
    }
  }

  private connect(ticket: string) {
    const lost = () => this.end("连接已断开，请重新开始。");
    try {
      const ws = (this.socket = wx.connectSocket({
        url: ORIGIN.replace("https:", "wss:") + "/api/tablet/live",
        header: { Authorization: "Bearer " + ticket },
        timeout: 10000,
        fail: lost,
        success: () => {},
      }));
      if (this.closed) return ws.close({});
      ws.onClose(lost);
      ws.onError(lost);
      ws.onMessage(({ data }: any) => {
        if (this.closed) return;
        try {
          if (typeof data === "string") this.event(JSON.parse(data));
          else this.play(data);
        } catch {
          this.end("声音传输异常，请重新开始。");
        }
      });
    } catch {
      lost();
    }
  }

  // A new turn or error takes priority over callbacks from the previous reply.
  private showNote(note: string, playback = false) {
    if (this.closed || (playback && !this.playbackOwnsNote)) return;
    this.playbackOwnsNote = playback;
    this.note = note;
    if (this.microphone?.streaming) this.update(true, note);
  }

  private event(e: any) {
    if (!this.session) {
      if (
        e.type !== "ready" ||
        typeof e.session_id !== "string" ||
        !/^[0-9a-f]{32}$/.test(e.session_id) ||
        e.input_rate !== 16000 ||
        e.output_rate !== 24000 ||
        e.packet_samples !== 1440
      )
        throw Error();
      this.session = e.session_id;
      this.reminderOffered = e.reminders === true;
      void this.listen();
      if (!this.closed) this.homework(e.homework === true ? this.session : "");
      return;
    }
    if (e.session_id !== this.session) throw Error();
    if (e.type === "status") {
      if (e.code === "listening" || e.code === "thinking") {
        this.quietAfter = Math.max(this.quietAfter, Date.now() + 1000);
        this.interruptReminder();
        this.showNote(e.code === "listening" ? "正在听…" : "小满正在想…");
      }
      if (e.code === "reminder_ready" && this.awaitingReminders) {
        this.awaitingReminders = false;
        this.acknowledged = true;
        this.enableReminders();
      }
      if (e.code === "homework_changed") this.homework();
      if (e.code === "turn_failed") this.showNote("这次回复未完成，可以继续说话。");
      if (e.code === "input_too_long") this.showNote("这句话较长，请分几句说。");
      if (e.code === "drain_failed") return this.end("未收到播放完成确认，请重新开始。");
      if (e.code === "homework_idle" && !this.pending.length && (!this.reply || this.reply.terminal))
        this.showNote(idleNote);
      return;
    }
    if (e.type === "begin") {
      if (
        !Number.isSafeInteger(e.id) ||
        e.id <= 0 ||
        this.pending.length ||
        (this.reply && (!this.reply.terminal || e.id <= this.reply.id))
      )
        throw Error();
      this.interruptReminder();
      this.reply = { id: e.id, accepted: 0, completed: 0 };
      this.playbackOwnsNote = true;
      this.nextStart = 0;
      return;
    }
    const reply = this.reply;
    if (!reply || e.id !== reply.id) throw Error();
    if (e.type === "drain" && e.sent === reply.accepted) {
      if (reply.terminal === "drained") return;
      reply.terminal = "drained";
    } else if (e.type === "end" && !reply.terminal) reply.terminal = "played";
    else throw Error();
    if (!this.pending.length) this.receipt(reply);
    else if (reply.terminal === "drained") this.showNote("正在播完刚才的尾音，可以继续说话。", true);
  }

  private async listen() {
    try {
      const audio = (this.context = wx.createWebAudioContext());
      if (audio.state === "suspended") await audio.resume();
      if (this.closed) return;
      if (audio.state !== "running") throw Error();
      this.microphone = new AudioCheck(
        (s: any) => {
          if (this.closed) return;
          if (s.testing === false) return this.end(s.audioNote);
          if (s.streaming) this.update(true, this.note);
          else if (s.audioNote) this.update(true, s.audioNote);
        },
        (pcm) => this.capture(pcm),
      );
      this.microphone.start();
    } catch {
      this.end("当前微信无法打开录音或播放。");
    }
  }

  private capture(pcm: ArrayBuffer) {
    if (this.closed) return;
    if (!(pcm instanceof ArrayBuffer) || pcm.byteLength > 32768) return this.end("麦克风数据异常。");
    clearTimeout(this.timeout);
    const raw = new Uint8Array(this.remainder.length + pcm.byteLength);
    raw.set(this.remainder);
    const now = Date.now();
    if (now >= this.mutedUntil) {
      raw.set(new Uint8Array(pcm), this.remainder.length);
      const view = new DataView(raw.buffer);
      for (let i = 0; i + 1 < raw.length; i += 2) {
        if (Math.abs(view.getInt16(i, true)) > 1200) {
          this.quietAfter = Math.max(this.quietAfter, now + 650);
          break;
        }
      }
    }
    let pos = 0;
    for (; pos + 640 <= raw.length && !this.closed; pos += 640) {
      const packet = new Uint8Array(644);
      new DataView(packet.buffer).setUint32(0, this.sequence++);
      packet.set(raw.subarray(pos, pos + 640), 4);
      if (this.sequence === 1) this.enableReminders();
      this.send(packet.buffer);
    }
    this.remainder = raw.slice(pos);
  }

  private send(data: string | ArrayBuffer) {
    if (this.closed) return;
    if (++this.sending > 32) return this.end("网络太慢，请重新开始。");
    try {
      this.socket.send({
        data,
        success: () => this.sending--,
        fail: () => this.end("声音发送失败，请重新开始。"),
      });
    } catch {
      this.end("连接已断开。");
    }
  }

  // A missing callback can close the call, never advance playback credit.
  private watchPlayback() {
    clearTimeout(this.playbackTimeout);
    if (this.pending.length)
      this.playbackTimeout = setTimeout(() => this.end("无法确认播放进度，请重新开始。"), 4000);
  }

  private play(data: ArrayBuffer) {
    const audio = this.context,
      reply = this.reply;
    if (
      !audio ||
      audio.state !== "running" ||
      !reply ||
      reply.terminal ||
      this.pending.length >= 5 ||
      !(data instanceof ArrayBuffer) ||
      data.byteLength !== 2888
    )
      throw Error();
    const v = new DataView(data);
    if (v.getUint32(0) !== reply.id || v.getUint32(4) !== reply.accepted / 1440) throw Error();
    const buffer = audio.createBuffer(1, 1440, 24000);
    const samples = buffer.getChannelData(0);
    for (let i = 0; i < 1440; i++) samples[i] = v.getInt16(8 + 2 * i, true) / 32768;
    const source = audio.createBufferSource();
    source.buffer = buffer;
    source.connect(audio.destination);
    const entry = { source, ended: false };
    source.onended = () => {
      if (this.closed || entry.ended || reply !== this.reply) return;
      if (audio.state !== "running") return this.end("无法确认播放进度，请重新开始。");
      entry.ended = true;
      const previous = reply.completed;
      while (this.pending[0]?.ended) {
        this.pending.shift();
        reply.completed += 1440;
      }
      if (reply.completed !== previous) {
        this.watchPlayback();
        this.receipt(reply);
      }
    };
    this.pending.push(entry);
    if (this.pending.length === 1) this.watchPlayback();
    reply.accepted += 1440;
    this.nextStart = Math.max(audio.currentTime, this.nextStart);
    source.start(this.nextStart);
    if (reply.accepted === 1440) this.showNote("正在播放小满的回复，可以插话。", true);
    this.nextStart += 0.06;
    this.receipt(reply);
  }

  private receipt(r: Reply) {
    const terminal = this.pending.length ? "progress" : r.terminal || "progress";
    this.send(
      JSON.stringify({
        type: "receipt",
        session_id: this.session,
        id: r.id,
        basis: "wechat_audio_ended",
        completed: r.completed,
        accepted: r.accepted,
        terminal,
      }),
    );
    if (terminal !== "progress") {
      this.showNote(idleNote, true);
      // A later drain after played needs a receipt only.
      this.playbackOwnsNote = false;
    }
  }

  end(note = "对话已结束。") {
    if (this.closed) return;
    this.closed = true;
    clearTimeout(this.playbackTimeout);
    clearTimeout(this.timeout);
    for (const item of this.pending) {
      try {
        item.source.stop();
      } catch {}
    }
    this.pending = [];
    this.remainder = new Uint8Array(0);
    try {
      this.context?.close().catch(() => {});
    } catch {}
    this.microphone?.stop();
    if (this.session) {
      try {
        this.socket.send({ data: JSON.stringify({ type: "stop", session_id: this.session }) });
      } catch {}
    }
    try {
      this.socket?.close({ code: 1000 });
    } catch {}
    this.update(false, note);
  }
}
