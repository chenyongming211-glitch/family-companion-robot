import { photos } from "./photo-fixture.ts";
import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

const useDist = process.env.XIAOMAN_STUDY_DIST === "1";
const root = new URL(useDist ? "../dist/" : "../src/", import.meta.url);
const read = (path: string) => readFileSync(new URL(path, root), "utf8");

test("the family home links directly to the local check before either login branch", () => {
  const { pages } = JSON.parse(read("app.json"));
  assert.equal(pages[0], "pages/home/home");
  assert.ok(pages.includes("pages/study/study"));
  const header = read("pages/home/home.wxml").split("wx:if")[0];
  assert.match(header, /<navigator[^>]*url="\/pages\/study\/study"[^>]*>[\s\S]*平板自检/);
  const markup = read("pages/study/study.wxml");
  assert.match(markup, /仅本机测试/);
  assert.match(markup, /不上传/);
  assert.match(markup, /听见了/);
  assert.match(markup, /没听见/);
  assert.match(markup, /<canvas[^>]*type="2d"/);
  assert.match(markup, /bindtap="cancelCapture"/);
  assert.match(markup, /<image[^>]*src="{{photo}}"/);
});

let definition: any;
(globalThis as any).Page = (page: any) => { definition = page; };
await import(useDist ? "../dist/pages/study/study.js" : "../src/pages/study/study.ts");

function page() {
  const p = {
    ...definition,
    data: { ...definition.data },
    setData(fields: any, done?: Function) { Object.assign(this.data, fields); done?.(); },
  };
  p.onLoad({});
  p.onShow();
  return p;
}

function tablet(t: any) {
  const app: any = {};
  const requests: any[] = [], removed: string[] = [], shots: any[] = [];
  const platform: any = {
    request: (r: any) => requests.push(r),
    uploadFile: (r: any) => requests.push(r),
    chooseMedia: (options: any) => shots.push(options),
  };
  (globalThis as any).wx = platform;
  (globalThis as any).getApp = () => app;
  t.after(() => assert.deepEqual(requests, [], "the check must stay local"));
  return { app, platform, removed, shots, ...photos(platform, removed) };
}

const preview1 = "wxfile://preview1.jpg", preview2 = "wxfile://preview2.jpg";
const first = "wxfile://tmp_one.jpg", second = "wxfile://tmp_two.jpg";
const capture = (tempFilePath: string) => ({ type: "image", tempFiles: [{ tempFilePath }] });

test("capture only one rear-camera image, replace it and remove the preview", async (t) => {
  const { app, shots, removed } = tablet(t);
  const p = page();
  assert.ok(p.api && p.api === app.familyApi);
  assert.equal(shots.length, 0);
  assert.equal(typeof p.takePhoto, "function");
  p.takePhoto();
  p.takePhoto();
  assert.equal(shots.length, 1);
  assert.deepEqual(shots[0].sourceType, ["camera"]);
  assert.deepEqual(shots[0].mediaType, ["image"]);
  assert.equal(shots[0].count, 1);
  assert.equal(shots[0].camera, "back");
  await shots[0].success(capture(first));
  assert.equal(p.data.photo, preview1);
  p.takePhoto();
  await shots[1].success(capture(second));
  p.photoError({ currentTarget: { dataset: { path: preview1 } } });
  assert.equal(p.data.photo, preview2);
  p.removePhoto();
  assert.equal(p.data.photo, "");
  assert.deepEqual(removed, [first, preview1, second, preview2]);
});

test("camera results can arrive either side of onShow, never render in background or after unload", async (t) => {
  const { shots, removed } = tablet(t);
  const p = page();
  assert.equal(typeof p.takePhoto, "function");
  p.takePhoto();
  p.onHide();
  await shots[0].success(capture(first));
  assert.equal(p.data.photo, "");
  await p.onShow();
  assert.equal(p.data.photo, preview1);
  p.onHide();
  p.onShow();
  assert.equal(p.data.photo, "");
  p.takePhoto();
  p.onHide();
  p.onShow();
  await shots[1].success(capture(second));
  assert.equal(p.data.photo, preview2);
  p.takePhoto();
  p.onUnload();
  await shots[2].success(capture("wxfile://late.jpg"));
  assert.equal(p.data.photo, "");
  assert.deepEqual(removed, [first, preview1, second, preview2, "wxfile://late.jpg"]);
});

test("camera cancel, denial, unsupported API and failed previews remain retryable", async (t) => {
  const { shots, platform } = tablet(t);
  const p = page();
  assert.equal(typeof p.takePhoto, "function");
  p.takePhoto();
  shots[0].fail({ errMsg: "chooseMedia:fail cancel" });
  assert.match(p.data.photoNote, /取消/);
  p.takePhoto();
  shots[1].fail({ errMsg: "chooseMedia:fail auth deny" });
  assert.match(p.data.photoNote, /权限/);
  p.takePhoto();
  await shots[2].success(capture("https://example.invalid/a"));
  assert.equal(p.data.photo, "");
  p.takePhoto();
  await shots[3].success(capture(first));
  p.photoError({ currentTarget: { dataset: { path: preview1 } } });
  assert.equal(p.data.photo, "");
  assert.match(p.data.photoNote, /重拍/);
  delete platform.chooseMedia;
  p.takePhoto();
  assert.match(p.data.photoNote, /不支持/);
  assert.equal(p.data.taking, false);
});

// RecorderManager has one process-wide set of listeners, with no off* APIs.
const listeners: Record<string, Function[]> = {};
const recorder: any = {};
for (const event of ["Start", "FrameRecorded", "Stop", "Error", "InterruptionBegin"]) {
  listeners[event] = [];
  recorder["on" + event] = (listener: Function) => listeners[event].push(listener);
}
function emit(event: string, payload: any = {}) {
  for (const f of listeners[event]) f(payload);
}
function frame(bytes = 1024, isLastFrame = false) {
  emit("FrameRecorded", { frameBuffer: new ArrayBuffer(bytes), isLastFrame });
}
function audio(t: any) {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const env = tablet(t);
  const auth: any[] = [], starts: any[] = [], sounds: any[] = [];
  let stops = 0;
  recorder.start = (options: any) => starts.push(options);
  recorder.stop = () => stops++;
  Object.assign(env.platform, {
    authorize: (options: any) => auth.push(options),
    getRecorderManager: () => recorder,
    canIUse: () => false,
    createWebAudioContext: () => {
      const source = { started: false, stopped: false, connect() {},
        start() { this.started = true; }, stop() { this.stopped = true; } };
      const ctx = {
        source, state: "running", currentTime: 4, destination: {},
        createBuffer: (channels: number, length: number, rate: number) => {
          const data = new Float32Array(length);
          return { channels, duration: length / rate, data, getChannelData: () => data };
        },
        createBufferSource: () => source,
        close() { this.state = "closed"; return Promise.resolve(); },
      };
      sounds.push(ctx);
      return ctx;
    },
  });
  const p = page();
  t.after(() => { p.onUnload(); emit("Stop"); });
  assert.equal(typeof p.startAudio, "function");
  return { ...env, auth, starts, sounds, stops: () => stops, p };
}

test("user starts real PCM after permission, counts nonempty frames only inside the audio clock window, then confirms hearing", (t) => {
  const { p, auth, starts, sounds, stops, removed, shots } = audio(t);
  assert.equal(auth.length, 0);
  p.startAudio();
  p.startAudio();
  p.takePhoto();
  assert.equal(shots.length, 0);
  assert.equal(auth.length, 1);
  assert.equal(auth[0].scope, "scope.record");
  assert.equal(starts.length, 0);
  auth[0].success();
  const options = starts[0];
  assert.equal(options.sampleRate, 16000);
  assert.equal(options.format, "PCM");
  assert.equal(options.numberOfChannels, 1);
  assert.ok(options.frameSize > 0 && options.duration <= 8000);
  assert.ok(!("audioMode" in options));
  frame();
  t.mock.timers.tick(800);
  assert.equal(sounds.length, 0);
  emit("Start");
  frame(0);
  frame();
  t.mock.timers.tick(800);
  const ctx = sounds[0], source = ctx.source;
  assert.ok(source.started);
  assert.ok(source.buffer.duration >= 1 && source.buffer.duration <= 2);
  assert.ok(source.buffer.data.some((value: number) => value > 0.01));
  assert.ok(source.buffer.data.every((value: number) => Math.abs(value) < 0.2));
  frame();  // the audio clock has yet to advance
  ctx.currentTime += 0.1;
  frame();
  frame();
  frame(0);
  ctx.state = "suspended";
  frame();
  ctx.state = "running";
  ctx.currentTime += source.buffer.duration;
  frame();  // the ended notification may be late
  assert.equal(stops(), 0);
  source.onended();
  assert.equal(stops(), 1);
  frame();
  emit("Stop", { tempFilePath: "wxfile://clip" });
  assert.equal(ctx.state, "closed");
  assert.deepEqual(removed, ["wxfile://clip"]);
  assert.equal(p.data.testing, false);
  assert.equal(p.data.result, true);
  assert.deepEqual([p.data.before, p.data.during, p.data.heard], [1, 2, ""]);
  p.confirmSound({ currentTarget: { dataset: { answer: "no" } } });
  assert.equal(p.data.heard, "no");
  assert.ok(!JSON.stringify(p.data).includes("wxfile"));
});

for (const state of ["suspended", "closed"]) {
  test("inactive player cannot complete the local tone check: " + state, t => {
    const { p, auth, sounds, stops } = audio(t);
    p.startAudio();
    auth[0].success();
    emit("Start");
    t.mock.timers.tick(600);
    const ctx = sounds[0];
    ctx.currentTime += 0.1;
    frame();
    ctx.state = state;
    ctx.source.onended();
    assert.equal(stops(), 1);
    emit("Stop");
    assert.equal(p.data.testing, false);
    assert.equal(p.data.result, false, "interrupted tone offered hearing confirmation");
    assert.match(p.data.audioNote, /提示音.*重试/);
    p.confirmSound({ currentTarget: { dataset: { answer: "yes" } } });
    assert.equal(p.data.heard, "");
  });
}

test("a real end without any frames reports missing input, and voiceChat is requested only if supported", async (t) => {
  const { p, auth, platform, starts, sounds, shots } = audio(t);
  platform.canIUse = (value: string) => value === "RecorderManager.start.object.audioMode.voiceChat";
  p.takePhoto();
  p.startAudio();
  assert.equal(auth.length, 0);
  p.onHide();
  await shots[0].success(capture(first));
  await p.onShow();
  p.startAudio();
  auth[0].success();
  assert.equal(starts[0].audioMode, "voiceChat");
  emit("Start");
  t.mock.timers.tick(800);
  sounds[0].currentTime += 2;
  sounds[0].source.onended();
  emit("Stop");
  assert.deepEqual([p.data.before, p.data.during], [0, 0]);
  assert.match(p.data.audioNote, /未收到/);
  p.confirmSound({ currentTarget: { dataset: { answer: "yes" } } });
  assert.equal(p.data.heard, "yes");
  p.startAudio();
  assert.equal(p.data.heard, "");
});

test("hide releases the tone, waits for recorder termination, and rejects stale events across page visits", (t) => {
  const { p, auth, starts, sounds, stops, removed } = audio(t);
  p.startAudio();
  auth[0].success();
  emit("Start");
  t.mock.timers.tick(800);
  const old = sounds[0].source.onended;
  p.onHide();
  assert.equal(stops(), 1);
  assert.ok(sounds[0].source.stopped);
  assert.equal(sounds[0].state, "closed");
  p.onUnload();
  const next = page();
  next.startAudio();
  assert.equal(starts.length, 1);
  assert.match(next.data.audioNote, /上次|上一/);
  emit("Stop", { tempFilePath: "wxfile://old" });
  assert.deepEqual(removed, ["wxfile://old"]);
  next.startAudio();
  auth.at(-1).success();
  frame();
  emit("Start");
  t.mock.timers.tick(800);
  old();
  assert.equal(stops(), 1);
  assert.equal(next.data.testing, true);
  next.stopAudio();
  assert.equal(stops(), 2);
  // Stopping a WebAudio source can itself raise onended before onStop.
  sounds[1].source.onended();
  emit("Stop");
  assert.equal(next.data.result, false);
  assert.equal(next.data.testing, false);
  for (const key of ["Start", "FrameRecorded", "Stop", "Error"])
    assert.equal(listeners[key].length, 1);
  next.onUnload();
});

test("permission denial, delayed authorizations, unsupported platforms and recorder failures cannot lock the next test", (t) => {
  const { p, auth, starts, sounds, platform } = audio(t);
  p.startAudio();
  auth[0].fail({ errMsg: "auth deny" });
  assert.match(p.data.audioNote, /权限/);
  assert.equal(p.data.testing, false);
  p.startAudio();
  p.onHide();
  p.onShow();
  p.startAudio();
  p.stopAudio();
  auth[1].success();
  auth[2].success();
  assert.equal(starts.length, 0);
  const start = recorder.start;
  recorder.start = () => { throw Error("device occupied"); };
  p.startAudio();
  auth.at(-1).success();
  assert.equal(p.data.testing, false);
  recorder.start = start;
  p.startAudio();
  auth.at(-1).success();
  emit("Error");
  assert.equal(p.data.testing, false);
  p.startAudio();
  auth.at(-1).success();
  emit("Start");
  t.mock.timers.tick(800);
  emit("Error");
  assert.equal(p.data.testing, false);
  assert.equal(sounds[0].state, "closed");
  delete platform.createWebAudioContext;
  p.startAudio();
  assert.match(p.data.audioNote, /不支持/);
  assert.equal(p.data.testing, false);
});

test("cancel during startup stops a late start and cannot produce any success or sound", (t) => {
  const { p, auth, sounds, stops } = audio(t);
  p.startAudio();
  auth[0].success();
  p.onUnload();
  const requested = stops();
  emit("Start");
  assert.ok(stops() > requested);
  t.mock.timers.tick(800);
  assert.equal(sounds.length, 0);
  emit("Stop");
  assert.equal(p.data.result, false);
});

for (const failure of ["throw", "sync error", "async error"]) {
  test(`stop during startup (${failure}) keeps the old recorder for a late start`, async (t) => {
    const { p, auth, starts, sounds, stops, removed } = audio(t);
    const stop = recorder.stop;
    recorder.stop = () => {
      stop();
      if (failure === "throw") throw Error("not started yet");
      if (failure === "sync error") emit("Error");
      else queueMicrotask(() => emit("Error"));
    };
    p.startAudio();
    auth[0].success();
    p.onUnload();
    await Promise.resolve();
    t.mock.timers.tick(3000); // Page timeout does not acknowledge a stop.
    const next = page();
    next.startAudio();
    assert.equal(auth.length, 1, "a failed stop cannot transfer the microphone");
    assert.equal(stops(), 1, "wait for onStart instead of cycling on stop errors");
    recorder.stop = stop;
    emit("Start");
    assert.equal(stops(), 2, "stop the cancelled recording as soon as it starts");
    frame();
    t.mock.timers.tick(800);
    assert.equal(sounds.length, 0);
    next.startAudio();
    assert.equal(auth.length, 1);
    emit("Stop", { tempFilePath: "wxfile://cancelled" });
    assert.deepEqual(removed, ["wxfile://cancelled"]);
    next.startAudio();
    assert.equal(auth.length, 2);
    auth[1].success();
    assert.equal(starts.length, 2);
    next.onUnload();
  });
}

test("a failed stop after playback retries once without recursion or a false completion", (t) => {
  const { p, auth, sounds, stops } = audio(t);
  const stop = recorder.stop;
  recorder.stop = () => {
    stop();
    if (stops() === 1) throw Error("stop failed");
    if (stops() < 5) emit("Error");
  };
  p.startAudio();
  auth[0].success();
  emit("Start");
  t.mock.timers.tick(800);
  sounds[0].source.onended();
  assert.equal(stops(), 1, "never call stop recursively");
  assert.equal(sounds[0].state, "closed");
  t.mock.timers.tick(100);
  assert.equal(stops(), 2);
  const next = page();
  next.startAudio();
  assert.equal(auth.length, 1);
  emit("Stop");
  assert.equal(p.data.result, false);
  assert.equal(p.data.testing, false);
  next.startAudio();
  assert.equal(auth.length, 2);
  next.onUnload();
});

test("an old stop retry cannot stop the next test after onStop", (t) => {
  const { p, auth, stops } = audio(t);
  p.startAudio();
  auth[0].success();
  emit("Start");
  p.stopAudio();
  emit("Error");
  assert.equal(p.data.testing, true, "wait for actual stop");
  emit("Stop");
  p.startAudio();
  auth[1].success();
  emit("Start");
  t.mock.timers.tick(800);
  assert.equal(stops(), 1);
  assert.equal(p.data.testing, true);
});

test("no native end confirmation must never turn a timeout into a result", (t) => {
  const { p, auth, sounds, stops } = audio(t);
  p.startAudio();
  auth[0].success();
  emit("Start");
  frame();
  t.mock.timers.tick(5000); // recording deadline
  t.mock.timers.tick(4000); // separate stop acknowledgement deadline
  assert.ok(stops() > 0);
  assert.equal(sounds[0].state, "closed");
  assert.equal(p.data.testing, false);
  assert.equal(p.data.result, false);
  assert.match(p.data.audioNote, /超时/);
  p.startAudio();
  assert.equal(auth.length, 1, "a timeout cannot transfer native callbacks to a new run");
  emit("Stop");
  p.startAudio();
  assert.equal(auth.length, 2);
});

test("report the actual local model, OS and WeChat library without querying family data", (t) => {
  const { platform } = tablet(t);
  platform.getDeviceInfo = () => ({ model: "test tablet", system: "OS test" });
  platform.getAppBaseInfo = () => ({ SDKVersion: "3.10.3" });
  const p = page();
  assert.match(p.data.device, /test tablet.*OS test.*3\.10\.3/);
  assert.match(read("pages/study/study.wxml"), /{{device}}/);
});

test("a second hide invalidates a pending camera result before a new capture", async (t) => {
  const { shots, removed } = tablet(t);
  const p = page();
  p.takePhoto();
  p.onHide();
  p.onShow();
  p.onHide();
  p.onShow();
  p.takePhoto();
  await shots[0].success(capture(first));
  assert.equal(p.data.photo, "");
  assert.deepEqual(removed, [first]);
  await shots[1].success(capture(second));
  assert.equal(p.data.photo, preview1);
});

test("a late audio context resume cannot play sound after hiding the page", async (t) => {
  const { platform, p, auth, sounds } = audio(t);
  const create = platform.createWebAudioContext;
  let resume: Function;
  platform.createWebAudioContext = () => {
    const ctx = create();
    ctx.state = "suspended";
    ctx.resume = () => new Promise(resolve => { resume = resolve; });
    return ctx;
  };
  p.startAudio();
  auth[0].success();
  emit("Start");
  t.mock.timers.tick(800);
  p.onHide();
  assert.equal(sounds[0].state, "closed");
  resume!();
  await Promise.resolve();
  assert.equal(sounds[0].source.started, false);
});

test("cancel, hide and unload invalidate pending export even when a new shot finishes first", async (t) => {
  const { shots, removed, platform } = tablet(t);
  const p = page();
  const save = platform.canvasToTempFilePath;
  for (const action of ["cancelCapture", "onHide", "onUnload"]) {
    const pending = Promise.withResolvers<any>();
    platform.canvasToTempFilePath = pending.resolve;
    p.takePhoto();
    const done = shots.at(-1).success(capture(first));
    const job = await pending.promise;
    assert.equal(p.data.taking, true);
    assert.equal(p.data.photo, "");
    const count = shots.length;
    p.takePhoto();
    assert.equal(shots.length, count);
    p[action]();
    assert.equal(p.data.taking, false);
    assert.ok(job.canvas.width <= 1, "release the hidden canvas");
    if (action !== "onUnload") {
      p.onShow();
      platform.canvasToTempFilePath = save;
      p.takePhoto();
      await shots.at(-1).success(capture(second));
      assert.match(p.data.photo, /preview/);
    }
    const latest = { ...p.data };
    const late = "wxfile://late-" + action;
    job.success({ tempFilePath: late });
    await done;
    assert.ok(removed.includes(late));
    assert.deepEqual(p.data, latest);
    p.removePhoto();
  }
});

test("reject unsupported format, missing canvas API, export failure, extra files and remote output", async (t) => {
  const { shots, platform, removed, state } = tablet(t);
  const p = page();
  const take = async (result = capture(first)) => {
    p.takePhoto();
    await shots.at(-1).success(result);
    assert.equal(p.data.taking, false);
    assert.equal(p.data.photo, "");
  };
  await take({ type: "image", tempFiles: [...capture(first).tempFiles, ...capture(second).tempFiles] });
  assert.ok(removed.includes(first) && removed.includes(second));
  const input = state.input;
  state.input = new ArrayBuffer(20);
  await take();
  assert.match(p.data.photoNote, /JPEG/);
  state.input = input;
  platform.canvasToTempFilePath = (o: any) => o.fail({ errMsg: "private" });
  await take();
  assert.match(p.data.photoNote, /重拍/);
  assert.doesNotMatch(p.data.photoNote, /private/);
  platform.canvasToTempFilePath = (o: any) => o.success({ tempFilePath: "https://example.invalid/a" });
  await take();
  assert.equal(removed.some(url => url.startsWith("https:")), false);
  delete platform.createSelectorQuery;
  await take();
  assert.match(p.data.photoNote, /不支持/);
});
