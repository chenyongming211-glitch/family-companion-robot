// Run by the isolated Go test. Never print inputs, responses or assertion values.
import { readFileSync } from "node:fs";
import { request } from "node:http";
import { json } from "node:stream/consumers";
import { setImmediate } from "node:timers/promises";
import { ORIGIN } from "../src/api.ts";
import { Reminders } from "../src/pages/study/reminders.ts";

const fail = () => process.exit(1);
function check(ok: boolean) { if (!ok) fail(); }
const [origin, device_id, credential, mode] = readFileSync(0, "utf8").split(/\r?\n/);
const port = /^http:\/\/127\.0\.0\.1:([1-9]\d{0,4})$/.exec(origin)?.[1];
check(Number(port) <= 65535);
check(mode === "online" || mode === "missed");
const device = { device_id, credential };
let starts = 0, replay = false, ended = false, confirmed = false;
let source: any, wake: () => void;

(globalThis as any).wx = {
  getStorageSync: (key: string) => key === "xiaoman.tablet.v1" ? device : undefined,
  request({ url, method, header, success }: any) {
    const path = url.slice(ORIGIN.length);
    check(url === ORIGIN + path && /^\/api\/tablet\/reminders(\/(claim|receipt|audio))?$/.test(path));
    if (header["X-Reminder-Receipt"] === "played") check(ended);
    if (header["X-Reminder-Receipt"] === "confirmed") check(confirmed);
    if (mode === "missed" && method === "POST") check(replay && path.endsWith("/audio"));
    // node:http never follows redirects. Only a successful loopback response is accepted.
    const req = request(origin + path, { method, headers: header, agent: false }, res => {
      check(res.statusCode === 200);
      void json(res).then(data => success({ statusCode: res.statusCode, data })).catch(fail);
    });
    req.on("error", fail).end();
    return { abort: () => req.destroy() };
  },
  base64ToArrayBuffer: (s: string) => Uint8Array.from(Buffer.from(s, "base64")).buffer,
  createWebAudioContext: () => ({
    state: "running", destination: {}, close: async () => {},
    createBuffer(channels: number, length: number, rate: number) {
      check(channels === 1 && length === 4800 && rate === 24000);
      const samples = new Float32Array(length);
      return { getChannelData: (i: number) => { check(i === 0); return samples; } };
    },
    createBufferSource() {
      source = {
        connect() {}, stop: fail,
        start() {
          check(++starts === 1 && (mode === "online" || replay));
          check(source.buffer.getChannelData(0).every((v: number) => v === 513 / 32768));
          wake();
        },
      };
      return source;
    },
  }),
};

const view: any = {};
const reminders = new Reminders(device, (fields: any) => {
  Object.assign(view, fields);
  if (fields.reminderBusy === false) wake();
}, () => true, () => true, () => {}, fail);

// Wait for playback start or an idle render, then let the current action's finally run.
async function step(action: () => void) {
  await new Promise<void>(resolve => { wake = resolve; action(); });
  await setImmediate();
  const rows = view.reminders;
  check(!view.reminderNote && rows.length === 2 && rows.some((r: any) => r.label === "已取消"));
  const item = rows.find((r: any) => r.label !== "已取消");
  check(item?.text === "喝水");
  return item;
}

async function run() {
  let item = await step(() => reminders.show());
  const id = item.id;
  if (mode === "missed") {
    check(starts === 0 && item.label === "已错过" && item.replay === "补听" && !item.confirm);
    replay = true;
    item = await step(() => reminders.replay(id));
  }
  check(starts === 1 && view.reminderBusy && !item.confirm);
  check(item.label === (replay ? "已错过" : "已收到，未证实播完"));
  item = await step(() => { ended = true; source.onended(); });
  if (mode === "online") {
    check(item.label === "已播放" && item.confirm && !view.reminderBusy);
    confirmed = true;
    item = await step(() => reminders.confirm(id));
  } else reminders.confirm(id); // A stale tap after replay must also be ignored.
  for (const row of [item, await step(() => reminders.poll())]) {
    check(row.id === id && row.label === (replay ? "已错过" : "本人已确认") && !row.confirm);
  }
  check(starts === 1 && !view.reminderBusy);
  reminders.hide();
}

const deadline = setTimeout(fail, 15000);
await run().catch(fail);
clearTimeout(deadline);
