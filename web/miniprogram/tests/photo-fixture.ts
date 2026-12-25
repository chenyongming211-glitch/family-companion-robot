import assert from "node:assert/strict";

// Minimal JPEG headers. The fake decoder below records its input and drawing calls.
export function jpeg(width = 4000, height = 3000, orientation = 1, little = true) {
  return jpegWithExif(orientation ? [[orientation]] : [], little, width, height);
}

// Each array describes the orientation entries of one EXIF segment's IFD0.
export function jpegWithExif(directories: number[][], little = true, width = 4000, height = 3000) {
  const marker = (tag: number, ...body: number[]) => [255, tag, 0, body.length + 2, ...body];
  const word = (n: number) => little ? [n & 255, n >> 8] : [n >> 8, n & 255];
  const long = (n: number) => little ? [...word(n), 0, 0] : [0, 0, ...word(n)];
  const endian = little ? 73 : 77;
  const exif = directories.flatMap(entries => marker(225, 69,120,105,102,0,0, endian,endian, ...word(42), ...long(8),
    ...word(entries.length), ...entries.flatMap(value => [
      ...word(0x112), ...word(3), ...long(1), ...word(value), 0,0,
    ]), ...long(0)));
  return Uint8Array.from([255,216, ...marker(225,88,77,80), ...exif,
    ...marker(192,8,height >> 8,height & 255,width >> 8,width & 255,1,1,17,0),
    ...marker(218,1,1,0,0,63,0), 72,255,217]).buffer;
}

export function photos(platform: any, removed: string[]) {
  const exports: any[] = [], decodes: Buffer[] = [], reads: string[] = [];
  const state = { input: jpeg(), size: 80, outputSize: 80, width: 4000, height: 3000 };
  const fs = {
    unlinkSync: (path: string) => removed.push(path),
    getFileInfo: ({ filePath, success }: any) => success({ size: filePath.includes("preview") ? state.outputSize : state.size }),
    readFile: ({ filePath, success }: any) => { reads.push(filePath); success({ data: state.input.slice(0) }); },
  };
  const canvas = () => {
    const drawing: any = {};
    return {
      drawing,
      createImage: () => ({
        width: state.width, height: state.height,
        set src(url: string) {
          assert.match(url, /^data:image\/jpeg;base64,/);
          decodes.push(Buffer.from(url.split(",")[1], "base64"));
          (this as any).onload();
        },
      }),
      getContext: () => ({
        setTransform: (...matrix: number[]) => { drawing.matrix = matrix; },
        drawImage: (_: any, ...rect: number[]) => { drawing.rect = rect; },
      }),
    };
  };
  Object.assign(platform, {
    getFileSystemManager: () => fs,
    createSelectorQuery: () => ({
      select: () => ({ node: (fn: any) => ({ exec: () => fn({ node: canvas() }) }) }),
    }),
    arrayBufferToBase64: (data: ArrayBuffer) => Buffer.from(data).toString("base64"),
    canvasToTempFilePath: (args: any) => {
      exports.push(args);
      args.success({ tempFilePath: "wxfile://preview" + exports.length + ".jpg" });
    },
  });
  return { state, exports, decodes, reads, canvas, fs };
}
