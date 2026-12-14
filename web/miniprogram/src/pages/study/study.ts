import { familySession } from "../../family.ts";
import { binding } from "../../tablet.ts";
import { VoiceCall } from "./call.ts";
import { AudioCheck, discard } from "./audio.ts";

Page({
  data: {
    bound: false, calling:false, callNote:"",
    device: "",
    testing: false, audioNote: "", result: false, before: 0, during: 0, heard: "",
    taking: false, photo: "", photoNote: "",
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
    this.showCapture();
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
    if (this.camera?.hidden) this.cancelCapture();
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
    const camera = this.camera = { hidden: false, result: null as any };
    this.setData({ taking: true, photoNote: "" });
    const finish = (photo: string, photoNote: string) => {
      if (camera !== this.camera) return discard(photo);
      camera.result = { photo, photoNote };
      this.showCapture();
    };
    const failed = (error: any) => finish("", /cancel/i.test(error?.errMsg)
      ? "已取消，可以再拍。"
      : "未能打开相机，请检查微信和系统的相机权限后再试。");
    try {
      wx.chooseMedia({
        count: 1, camera: "back", sourceType: ["camera"], mediaType: ["image"],
        success: (res: any) => {
          const path = res.tempFiles?.[0]?.tempFilePath;
          if (typeof path === "string" && /^(wxfile:\/\/|file:\/\/|http:\/\/tmp\/|\/(?!\/))/.test(path))
            finish(path, "");
          else finish("", "无法预览，请重拍。");
        },
        fail: failed,
      });
    } catch (error) { failed(error); }
  },
  showCapture(this: any) {
    const result = this.camera?.result;
    if (!this.active || !result) return;
    this.camera = undefined;
    if (result.photo && this.data.photo !== result.photo) this.removePhoto();
    this.setData({ taking: false, photo: result.photo || this.data.photo, photoNote: result.photoNote });
  },
  cancelCapture(this: any) {
    discard(this.camera?.result?.photo);
    this.camera = undefined;
    this.setData({ taking: false });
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
