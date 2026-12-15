import { deviceID } from "./family.ts";

const slot = "xiaoman.tablet.v1";
// A failed storage operation must not make a revoked terminal active again
// in this process. Rebinding issues a fresh device ID.
const revokedDevices = new Set<string>();
type Binding = { device_id: string; credential: string };

export function secret(value: unknown): value is string {
  return typeof value === "string" && /^[a-f0-9]{64}$/.test(value);
}
export function binding(): Binding | undefined {
  try {
    const row = wx.getStorageSync(slot);
    if (secret(row?.credential) && !revokedDevices.has(row.device_id))
      return { device_id: deviceID(row.device_id), credential: row.credential };
  } catch {}
}

export function forget(id: string) {
  revokedDevices.add(id);
  if (wx.getStorageSync(slot)?.device_id === id) wx.removeStorageSync(slot);
  if (wx.getStorageSync(slot)?.device_id !== id) revokedDevices.delete(id);
}

// Keep the credential out of page data. A successful bind expires the
// management cookie, so the normal change listener clears all parent pages.
export async function manageTablet(page: any) {
  const current = () => page.data.families[page.data.familyIndex];
  const family = current(),
    epoch = page.epoch,
    api = page.api;
  const active = () =>
    page.active && page.epoch === epoch && current()?.id === family.id && api.authenticated;
  if (page.tabletBusy || !family?.canAddDevices || !active()) return;
  page.tabletBusy = true;
  page.setData({ error: "", notice: "" });
  try {
    const result = await api.request("/tablets");
    if (!active()) return;
    if (!Array.isArray(result.tablets)) throw Error("授权信息无法读取，请重试。");
    const row = result.tablets.find((entry: any) => entry.family_id === family.id);
    const old = row && deviceID(row.device_id);
    if (!old && binding()) throw Error("这台平板已有其他授权，请先由原家庭撤销。");
    const confirmed = await new Promise<boolean>((resolve) =>
      wx.showModal({
        title: old ? "撤销平板授权" : "授权这台平板",
        content: old
          ? "撤销后，“" + family.name + "”的平板将结束通话，不能再使用旧授权。"
          : "允许孩子在这台平板上与小满通话。作业试用开启后，孩子可确认上传单题照片。授权给“" + family.name + "”后将退出家长管理。",
        confirmText: old ? "撤销" : "授权",
        success: (r: any) => resolve(r.confirm === true),
        fail: () => resolve(false),
      }),
    );
    if (!confirmed || !active()) return;
    if (old) {
      await api.request("/tablets/" + old, "DELETE");
      forget(old);
      if (active()) page.setData({ notice: "已撤销平板授权。", bound: !!binding() });
      return;
    }
    page.bindingInFlight = true;
    const session = api.sessionVersion;
    let reply;
    try {
      reply = await api.request("/tablets", "POST", { family_id: family.id });
    } catch {
      // The server may already have committed the binding. Do not leave
      // family data on screen or sign out a later login.
      if (api.sessionVersion === session) api.clear();
      if (page.active && !api.authenticated)
        page.setData({ error: "授权结果未确认，请家长重新登录并核实平板授权。" });
      return;
    }
    if (api.authenticated) api.clear();
    let saved = false;
    try {
      const id = deviceID(reply.device_id);
      if (secret(reply.credential)) {
        wx.setStorageSync(slot, { device_id: id, credential: reply.credential });
        saved = binding()?.credential === reply.credential;
      }
    } catch {}
    if (page.active)
      page.setData({
        username: "",
        bound: saved,
        notice: saved ? "已授权，家长管理已退出。" : "",
        error: saved ? "" : "未能保存授权，请家长重新登录并撤销后再试。",
      });
  } catch (e: any) {
    if (active()) page.setData({ error: e.message || "未能更新授权，请重试。" });
  } finally {
    page.bindingInFlight = false;
    page.tabletBusy = false;
  }
}
