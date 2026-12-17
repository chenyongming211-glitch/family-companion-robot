import { familySession } from "../../family.ts";
import { binding } from "../../tablet.ts";
import { type CaptureMode, Homework, initialHomework } from "./homework.ts";
import { Reminders } from "./reminders.ts";
import { VoiceCall } from "./call.ts";
import { AudioCheck, discard } from "./audio.ts";
import { localPhoto, photoCanvas, photoErrorMessage, preparePhoto } from "./photo.ts";

Page({
  data: {
    reminderVoice: false, reminders: [], reminderNote: "", reminderBusy: false,
    ...initialHomework, parent: false, takingHomework: false,
    bound: false, calling:false, callNote:"",
    device: "",
    testing: false, audioNote: "", result: false, before: 0, during: 0, heard: "",
    taking: false, photo: "", photoNote: "", canvases: [],
  },
  onLoad(this: any) {
    this.api = familySession(wx);
    try {
      const { model, system } = wx.getDeviceInfo?.() || {};
      const version = wx.getAppBaseInfo?.()?.SDKVersion;
      this.setData({ device: [model, system, version && "微信基础库 " + version].filter(Boolean).join(" · ") });
    } catch {} // Device details are optional on older clients.
  },
  onShow(this: any) {
    this.active = true;
    const device = binding();
    const parent = this.api.authenticated;
    this.setData({ bound: !!device, parent });
    if (!this.homework?.valid()) {
      if (this.camera?.target) this.cancelCapture();
      this.endCall();
      this.homework = device && !parent ? new Homework(device,
        fields => this.setData(fields),
        () => this.active && !this.api.authenticated,
        note => this.call?.end(note),
      ) : undefined;
    }
    if (parent || !this.reminders?.matches(device)) {
      this.reminders?.hide();
      this.reminders = undefined;
    }
    if (device && !parent && wx.base64ToArrayBuffer && wx.createWebAudioContext) {
      this.reminders ??= new Reminders(device,
        fields => this.setData(fields),
        () => this.active && !this.api.authenticated,
        () => !this.data.testing && !this.camera && (!this.call || this.call.reminderQuiet()),
        playing => this.call?.reminderPlaying(playing),
        () => {
          this.endCall();
          if (this.camera?.target) this.cancelCapture();
          this.setData({ bound: !!binding(), callNote: "授权已失效，请联系家长。" });
        },
      );
      this.reminders.onVerified = () => this.call?.enableReminders();
      this.reminders.show();
    }
    return this.showCapture();
  },
  confirmReminder(this: any, event: any) {
    this.reminders?.confirm(event.currentTarget.dataset.id);
  },
  replayReminder(this: any, event: any) {
    this.reminders?.replay(event.currentTarget.dataset.id);
  },
  onHide(this: any) {
    this.reminders?.hide();
    this.endCall();
    this.active = false;
    this.stopAudio();
    this.audio = undefined;
    if (this.data.testing) this.setData({ testing: false, audioNote: "测试已停止。" });
    this.removePhoto();
    // The native camera may hide the page. Only its first return may
    // consume this operation, with success either before or after onShow.
    if (this.camera?.processing || this.camera?.hidden) this.cancelCapture();
    if (this.camera) this.camera.hidden = true;
    if (!this.camera?.target) this.homework = undefined;
  },
  onUnload(this: any) {
    this.onHide();
    this.cancelCapture();
    this.homework = undefined;
  },
  startCall(this:any) {
    if (!this.active || this.call || this.data.testing || this.camera || !this.homework?.valid()) return;
    this.reminders?.interrupt();
    const call = new VoiceCall((calling,callNote) => {
      if (this.call !== call) return;
      if (!calling) {
        this.call = undefined;
        this.setData({ reminderVoice: false });
        this.homework.close();
        if (!this.homework.valid()) this.reminders?.hide();
      }
      this.setData({ calling, callNote, bound: calling || !!binding(), parent: this.api.authenticated });
    }, session => {
      if (this.call !== call) return;
      if (session === undefined) this.homework.read(true);
      else this.homework.open(session);
    }, () => this.reminders?.interrupt(), this.reminders);
    call.onReminderAvailability = (reminderVoice: boolean) => {
      if (this.call === call && this.active && this.data.reminderVoice !== reminderVoice)
        this.setData({ reminderVoice });
    };
    this.call = call;
    call.start();
  },
  endCall(this: any) {
    if (this.call) this.call.end();
    else this.homework?.close();
  },
  startAudio(this: any) {
    if (!this.active || this.call || this.data.testing || this.camera || this.data.homeworkDraft) return;
    this.reminders?.interrupt();
    this.setData({ result: false, before: 0, during: 0, heard: "" });
    const audio = new AudioCheck((fields) => {
      if (this.active && this.audio === audio) this.setData(fields);
    });
    this.audio = audio;
    audio.start();
  },
  stopAudio(this: any) {
    this.audio?.stop();
  },
  confirmSound(this: any, event: any) {
    const heard = event.currentTarget.dataset.answer;
    if (this.active && this.data.result && (heard === "yes" || heard === "no"))
      this.setData({ heard });
  },
  takeHomework(this: any) { this.captureHomework("new"); },
  retakeHomework(this: any) { this.captureHomework("revise"); },
  retryHomework(this: any) { this.captureHomework("retry"); },
  captureHomework(this: any, mode: CaptureMode) {
    if (this.camera || this.data.testing) return;
    const target = this.homework?.target(mode);
    if (!target) return;
    this.endCall();
    this.capture(target);
  },
  checkHomework(this: any) { return this.homework?.check(); },
  cancelHomework(this: any) { this.homework?.stop(false); },
  clearHomework(this: any) { this.homework?.stop(true); },
  refreshHomework(this: any) { this.homework?.read(); },
  removeHomework(this: any) { this.homework?.remove(); },
  homeworkLoaded(this: any, event: any) {
    this.homework?.previewLoaded(event.currentTarget.dataset.path);
  },
  homeworkError(this: any, event: any) {
    if (this.active && this.data.homeworkPhoto === event.currentTarget.dataset.path)
      this.homework?.remove("无法预览，请重拍。");
  },
  takePhoto(this: any) { if (!this.data.homeworkDraft) this.capture(); },
  capture(this: any, target?: object) {
    if (!this.active || this.call || this.camera || this.data.testing) return;
    if (!wx.chooseMedia) {
      const note = "当前微信不支持拍照，请更新后再试。";
      this.setData(target ? { homeworkNote: note } : { photoNote: note });
      return;
    }
    this.reminders?.interrupt();
    this.removePhoto();
    const camera = this.camera = { hidden: false, result: null as any, target };
    this.setData({ taking: true, takingHomework: !!target });
    const finish = (path: string, note: string) => {
      if (camera !== this.camera || camera.result) return discard(path);
      camera.result = { path, note };
      return this.showCapture();
    };
    const failed = (error: any) => finish("", /cancel/i.test(error?.errMsg)
      ? "已取消，可以再拍。"
      : "未能打开相机，请检查微信和系统的相机权限后再试。");
    try {
      wx.chooseMedia({
        count: 1, camera: "back", sourceType: ["camera"], mediaType: ["image"],
        success: (res: any) => {
          const files = Array.isArray(res?.tempFiles) ? res.tempFiles : [];
          const path = files[0]?.tempFilePath;
          if (res?.type === "image" && files.length === 1 && localPhoto(path))
            return finish(path, "");
          for (const file of files) if (localPhoto(file?.tempFilePath)) discard(file.tempFilePath);
          return finish("", "无法预览，请重拍。");
        },
        fail: failed,
      });
    } catch (error) { failed(error); }
  },
  async showCapture(this: any) {
    const camera = this.camera;
    if (!this.active || !camera?.result || camera.processing) return;
    const { path, note } = camera.result;
    if (!path) return this.finishCapture("", note);
    camera.processing = true;
    const current = () => this.camera === camera && this.active;
    // Each attempt mounts a fresh canvas. A late export must never read
    // pixels from a newer capture, even if the user immediately retries.
    const id = this.photoId = (this.photoId || 0) + 1;
    try {
      await new Promise<void>(done => this.setData({
        canvases: [id], [camera.target ? "homeworkNote" : "photoNote"]: "正在整理照片…",
      }, done));
      if (!current()) return;
      camera.canvas = await photoCanvas(id);
      if (!current()) return;
      const preview = await preparePhoto(camera.canvas, path, current);
      if (!current()) return discard(preview);
      this.finishCapture(preview, "");
    } catch (error) {
      if (current()) this.finishCapture("", photoErrorMessage(error));
    }
  },
  finishCapture(this: any, photo: string, photoNote: string) {
    const camera = this.camera;
    this.camera = undefined;
    discard(camera?.result?.path);
    try {
      if (camera?.canvas) camera.canvas.width = camera.canvas.height = 1;
    } catch {} // The native canvas may already be detached on unload.
    if (camera?.target) {
      this.setData({ taking: false, takingHomework: false, canvases: [] });
      this.homework.preview(photo, camera.target, photoNote);
    } else this.setData({ taking: false, canvases: [], photo, photoNote });
  },
  cancelCapture(this: any) {
    if (this.camera) this.finishCapture("", "已取消，可以再拍。");
  },
  removePhoto(this: any) {
    discard(this.data.photo);
    this.setData({ photo: "", photoNote: "" });
  },
  photoError(this: any, event: any) {
    if (this.active && this.data.photo === event.currentTarget.dataset.path) {
      this.removePhoto();
      this.setData({ photoNote: "无法预览，请重拍。" });
    }
  },
});
