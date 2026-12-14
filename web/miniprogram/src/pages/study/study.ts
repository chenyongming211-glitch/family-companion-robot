import { familySession } from "../../family.ts";
import { binding } from "../../tablet.ts";
import { VoiceCall } from "./call.ts";
import { AudioCheck, discard } from "./audio.ts";
import { localPhoto, photoCanvas, photoErrorMessage, preparePhoto } from "./photo.ts";

Page({
  data: {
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
    this.setData({bound:!!binding(), parent:this.api.authenticated});
    return this.showCapture();
  },
  onHide(this: any) {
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
  },
  onUnload(this: any) {
    this.onHide();
    this.cancelCapture();
  },
  startCall(this:any) {
    if (!this.active || this.call || this.data.testing || this.camera || this.api.authenticated) return;
    const call = new VoiceCall((calling,callNote) => {
      if (this.call !== call) return;
      if (!calling) this.call = undefined;
      this.setData({ calling, callNote, bound: calling || !!binding() });
    });
    this.call = call;
    call.start();
  },
  endCall(this:any) { this.call?.end(); },
  startAudio(this: any) {
    if (!this.active || this.call || this.data.testing || this.camera) return;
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
  takePhoto(this: any) {
    if (!this.active || this.call || this.camera || this.data.testing) return;
    if (!wx.chooseMedia) {
      this.setData({ photoNote: "当前微信不支持拍照，请更新后再试。" });
      return;
    }
    this.removePhoto();
    const camera = this.camera = { hidden: false, result: null as any };
    this.setData({ taking: true });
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
      await new Promise<void>(done => this.setData({ canvases: [id], photoNote: "正在整理照片…" }, done));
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
    this.setData({ taking: false, canvases: [], photo, photoNote });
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
