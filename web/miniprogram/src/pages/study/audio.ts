// The native singleton has no off* methods or per-recording IDs. Install one
// listener set, keep its owner through stop, and count only after onStart.
let recorder: any;
let owner: AudioCheck | undefined;

export function discard(path?: string) {
  if (!path) return;
  try { wx.getFileSystemManager().unlinkSync(path); } catch {
    // WeChat may manage temporary files itself. Never persist them.
  }
}

function bindRecorder() {
  if (recorder) return;
  const mic = wx.getRecorderManager();
  for (const name of ["start", "stop", "onStart", "onStop", "onError", "onFrameRecorded"]) {
    if (typeof mic?.[name] !== "function") throw Error("recorder unavailable");
  }
  mic.onStart(() => owner?.started());
  mic.onFrameRecorded(({ frameBuffer, isLastFrame }: any) => {
    if (!isLastFrame && frameBuffer?.byteLength > 0) owner?.frame(frameBuffer);
  });
  mic.onStop(({ tempFilePath }: any) => {
    discard(tempFilePath);
    owner?.stopped();
  });
  mic.onError(() => owner?.failed());
  mic.onInterruptionBegin?.(() => owner?.stop("麦克风被占用，请稍后再试。"));
  recorder = mic;
}

// Three soft notes with a short fade at both ends of each note.
function chime(context: AudioContext) {
  const buffer = context.createBuffer(1, 36000, 24000);
  const samples = buffer.getChannelData(0);
  const notes = [523.25, 659.25, 784];
  for (let i = 0; i < samples.length; i++) {
    const t = (i % 12000) / 24000;
    samples[i] = 0.09 * Math.sin(2 * Math.PI * notes[Math.floor(i / 12000)] * t)
      * Math.sin(2 * Math.PI * t);
  }
  const source = context.createBufferSource();
  source.buffer = buffer;
  source.connect(context.destination);
  return source;
}

type Phase = "permission" | "starting" | "before" | "playing" | "stopping" | "done";

export class AudioCheck {
  private phase: Phase = "permission";
  private deadline?: number;
  private delay?: number;
  private context?: AudioContext;
  private source?: AudioBufferSourceNode;
  private startTime = 0;
  private before = 0;
  private during = 0;
  private completed = false;
  private canRetryStop = false;
  private note = "";
  private update: (fields: object) => void;

  private stream?: (pcm:ArrayBuffer) => void;
  constructor(update: (fields: object) => void, stream?: (pcm:ArrayBuffer) => void) {
    this.stream = stream;
    this.update = update;
  }

  get streaming() {
    return !!this.stream && this.phase === "playing";
  }

  start() {
    if (owner) return this.finish("上次录音还在结束，请稍后再试。");
    if (!wx.authorize || !wx.getRecorderManager || !wx.createWebAudioContext)
      return this.finish("当前微信不支持录放测试，请更新后再试。");
    this.update({ testing: true, audioNote: "正在申请麦克风权限…" });
    const denied = () => {
      if (this.phase === "permission")
        this.finish("请在小程序设置和系统设置中允许麦克风权限后再试。");
    };
    try {
      wx.authorize({ scope: "scope.record", success: () => this.record(), fail: denied });
    } catch { denied(); }
  }

  private record() {
    if (this.phase !== "permission") return;
    if (owner) return this.finish("上次录音还在结束，请稍后再试。");
    try { bindRecorder(); } catch { return this.finish("当前微信不支持分帧录音。"); }
    this.phase = "starting";
    owner = this;
    this.update({ audioNote: "正在打开麦克风…" });
    this.deadline = setTimeout(() => this.stop("录放超时，请重试。"), 5000);
    try {
      const voice = wx.canIUse?.("RecorderManager.start.object.audioMode.voiceChat");
      recorder.start({
        duration: this.stream ? 600000 : 5000, format: "PCM", sampleRate: 16000, numberOfChannels: 1, frameSize: 1,
        ...(voice ? { audioMode: "voiceChat" } : {}),
      });
    } catch { this.failed(); }
  }

  started() {
    this.canRetryStop = true;
    if (this.phase === "stopping") return this.requestStop();
    if (this.phase !== "starting") return;
    if (this.stream) {
      clearTimeout(this.deadline);
      this.phase = "playing";
      this.update({ streaming: true });
      return;
    }
    this.phase = "before";
    this.update({ audioNote: "正在收音，请准备说话。" });
    this.delay = setTimeout(() => this.play(), 600);
  }

  private async play() {
    if (this.phase !== "before") return;
    try {
      const context: AudioContext = this.context = wx.createWebAudioContext();
      if (context.state === "suspended") await context.resume();
      if (this.phase !== "before") return;
      if (context.state !== "running") throw Error("audio unavailable");
      const source = this.source = chime(context);
      source.onended = () => {
        if (this.phase !== "playing") return;
        if (context.state !== "running") return this.stop("提示音播放中断，请重试。");
        this.completed = true;
        this.stop(this.during ? "请确认是否听见提示音。" : "播放中未收到麦克风数据，请再试一次。");
      };
      this.startTime = context.currentTime;
      source.start();
      this.phase = "playing";
      this.update({ audioNote: "正在播放提示音，同时收音…" });
    } catch { this.stop("提示音未能播放，请检查外放后再试。"); }
  }

  frame(pcm:ArrayBuffer) {
    if (this.stream) {
      if (this.phase === "playing") this.stream(pcm);
      return;
    }
    if (this.phase === "before") this.before++;
    if (this.phase !== "playing" || this.context?.state !== "running") return;
    const elapsed = this.context.currentTime - this.startTime;
    if (elapsed > 0 && elapsed < this.source!.buffer!.duration) this.during++;
  }

  stop(note = "测试已停止。") {
    if (this.phase === "done" || this.phase === "stopping") return;
    if (owner !== this) return this.finish(note);
    this.phase = "stopping";
    this.note = note;
    this.release();
    this.update({ audioNote: "正在结束录音…" });
    this.deadline = setTimeout(() => {
      // Do not transfer untagged callbacks until WeChat actually stops.
      this.update({ testing: false, audioNote: "停止录音超时，请稍后重试。如仍未结束，请重启小程序。" });
      this.update = () => {};
    }, 2000);
    this.requestStop();
  }

  private requestStop() {
    try { recorder.stop(); } catch { this.failed(); }
  }

  stopped() {
    if (this.phase === "stopping") return this.finish(this.note, this.completed);
    if (this.phase !== "starting") this.finish("录音提前结束，请再试一次。");
  }

  failed() {
    if (this.phase !== "stopping")
      return this.finish("录音失败，请检查麦克风权限或稍后再试。");
    // A rejected stop is not an acknowledgement. Keep the owner for a late
    // onStart. Once started, allow one retry outside a synchronous onError.
    this.completed = false;
    this.note = "录音结束时出错，请再试一次。";
    if (this.canRetryStop) {
      this.canRetryStop = false;
      this.delay = setTimeout(() => this.requestStop(), 0);
    }
  }

  private finish(audioNote: string, result = false) {
    if (this.phase === "done") return;
    this.phase = "done";
    if (owner === this) owner = undefined;
    this.release();
    this.update({ testing: false, audioNote, result, before: this.before, during: this.during });
  }

  private release() {
    clearTimeout(this.delay);
    clearTimeout(this.deadline);
    try { this.source?.stop(); } catch {}
    try { this.context?.close().catch(() => {}); } catch {}
    this.context = undefined;
    this.source = undefined;
  }
}
