import { discard } from "./audio.ts";

class PhotoError extends Error {}

const maxBytes = 8 << 20;
const unsupported = "当前微信不支持照片处理，请更新后再试。";
const tooLarge = "照片太大，请调低相机分辨率后重拍。";
const invalid = "无法读取照片，请重拍。";

export function localPhoto(path: unknown): path is string {
  return typeof path === "string" && /^(wxfile:\/\/|file:\/\/|http:\/\/tmp\/|\/(?!\/))/.test(path);
}

// TIFF offsets are relative to the TIFF header inside this APP1 segment.
// Only IFD0 describes the full photo. Do not follow thumbnail/GPS pointers.
function exifOrientation(tiff: DataView, orientation: number | undefined): number | undefined {
  const little = tiff.getUint16(0) === 0x4949;
  const short = (i: number) => tiff.getUint16(i, little);
  const long = (i: number) => tiff.getUint32(i, little);
  if ((!little && short(0) !== 0x4d4d) || short(2) !== 42) throw new PhotoError(invalid);
  const dir = long(4);
  const count = short(dir);
  if (dir < 8 || dir + 2 + 12 * count > tiff.byteLength) throw new PhotoError(invalid);
  for (let i = dir + 2; i < dir + 2 + 12 * count; i += 12) {
    if (short(i) !== 0x112) continue;
    const value = short(i + 8);
    if (short(i + 2) !== 3 || long(i + 4) !== 1 || value < 1 || value > 8) throw new PhotoError(invalid);
    if (orientation !== undefined && orientation !== value) throw new PhotoError("照片方向信息冲突，请重拍。");
    orientation = value;
  }
  return orientation;
}

function jpegHeader(data: ArrayBuffer) {
  if (data.byteLength > maxBytes) throw new PhotoError(tooLarge);
  const view = new DataView(data);
  if (data.byteLength < 4 || view.getUint16(0) !== 0xffd8)
    throw new PhotoError("仅支持 JPEG 格式的相机照片。");
  if (view.getUint16(data.byteLength - 2) !== 0xffd9) throw new PhotoError(invalid);

  // Strip every APP1 (EXIF and XMP) before decoding so the native decoder
  // cannot apply orientation a second time. Compact the input in place.
  const bytes = new Uint8Array(data);
  let width = 0, height = 0, write = 2;
  let orientation: number | undefined;
  for (let start = 2; start < bytes.length;) {
    let pos = start;
    if (bytes[pos++] !== 0xff) throw new PhotoError(invalid);
    while (bytes[pos] === 0xff) pos++;
    const marker = bytes[pos++];
    const end = pos + view.getUint16(pos);
    if (end < pos + 2 || end > bytes.length - 2) throw new PhotoError(invalid);
    if (marker === 0xda) {
      if (!width || !height) throw new PhotoError(invalid);
      bytes.copyWithin(write, start);
      return { width, height, orientation: orientation ?? 1, stripped: data.slice(0, write + bytes.length - start) };
    }
    if (marker === 0xe1) {
      const app = pos + 2;
      if (end - app >= 6 && view.getUint32(app) === 0x45786966 && view.getUint16(app + 4) === 0)
        orientation = exifOrientation(new DataView(data, app + 6, end - app - 6), orientation);
    } else {
      if (marker === 0xc0 || marker === 0xc1 || marker === 0xc2) {
        if (width || end < pos + 8) throw new PhotoError(invalid);
        height = view.getUint16(pos + 3);
        width = view.getUint16(pos + 5);
        if (!width || !height) throw new PhotoError(invalid);
        if (width > 8192 || height > 8192 || width * height > 16_000_000) throw new PhotoError(tooLarge);
      }
      bytes.copyWithin(write, start, end);
      write += end - start;
    }
    start = end;
  }
  throw new PhotoError(invalid);
}

function checkSize(fs: any, filePath: string) {
  return new Promise<void>((resolve, reject) => fs.getFileInfo({
    filePath, fail: reject,
    success: ({ size }: any) => Number.isInteger(size) && size > 0 && size <= maxBytes
      ? resolve() : reject(new PhotoError(tooLarge)),
  }));
}

export function photoErrorMessage(error: unknown) {
  if (error instanceof PhotoError) return error.message;
  return "无法生成预览，请重拍。";
}

export function photoCanvas(id: number) {
  return new Promise<any>((resolve, reject) => {
    const target = wx.createSelectorQuery?.().select("#photo-" + id);
    if (!target?.node) return reject(new PhotoError(unsupported));
    target.node((result: any) =>
      result?.node ? resolve(result.node) : reject(new PhotoError(unsupported))).exec();
  });
}

// The page owns the source path and canvas. Only the returned temporary
// JPEG may be used for preview. Discard failed or cancelled exports here.
export async function preparePhoto(canvas: any, path: string, current: () => boolean): Promise<string> {
  const fs = wx.getFileSystemManager?.();
  if (!fs?.getFileInfo || !fs.readFile || !wx.arrayBufferToBase64 || !wx.canvasToTempFilePath ||
      !canvas?.createImage || !canvas.getContext) throw new PhotoError(unsupported);
  if (!localPhoto(path)) throw new PhotoError(invalid);
  await checkSize(fs, path);
  if (!current()) throw new PhotoError(invalid);
  const data = await new Promise<ArrayBuffer>((resolve, reject) => fs.readFile({
    filePath: path, success: (r: any) => resolve(r.data), fail: reject,
  }));
  if (!current()) throw new PhotoError(invalid);
  const { width, height, orientation, stripped } = jpegHeader(data);
  const image = canvas.createImage();
  await new Promise<void>((resolve, reject) => {
    image.onload = () => resolve();
    image.onerror = reject;
    image.src = "data:image/jpeg;base64," + wx.arrayBufferToBase64(stripped);
  });
  if (!current() || image.width !== width || image.height !== height) throw new PhotoError(invalid);

  const scale = Math.min(1, 2560 / Math.max(width, height));
  const w = Math.max(1, Math.round(width * scale)), h = Math.max(1, Math.round(height * scale));
  const transforms = [
    [1,0,0,1,0,0], [-1,0,0,1,w,0], [-1,0,0,-1,w,h], [1,0,0,-1,0,h],
    [0,1,1,0,0,0], [0,1,-1,0,h,0], [0,-1,-1,0,h,w], [0,-1,1,0,0,w],
  ];
  canvas.width = orientation < 5 ? w : h;
  canvas.height = orientation < 5 ? h : w;
  const ctx = canvas.getContext("2d");
  if (!ctx?.setTransform || !ctx.drawImage) throw new PhotoError(unsupported);
  ctx.setTransform(...transforms[orientation - 1]);
  ctx.drawImage(image, 0, 0, w, h);
  const output = await new Promise<string>((resolve, reject) => wx.canvasToTempFilePath({
    canvas, fileType: "jpg", quality: 0.92,
    width: canvas.width, height: canvas.height, destWidth: canvas.width, destHeight: canvas.height,
    success: (r: any) => resolve(r.tempFilePath), fail: reject,
  }));
  if (!localPhoto(output) || output === path) throw new PhotoError(invalid);
  try {
    if (!current()) throw new PhotoError(invalid);
    await checkSize(fs, output);
    if (!current()) throw new PhotoError(invalid);
    return output;
  } catch (error) {
    discard(output);
    throw error;
  }
}
