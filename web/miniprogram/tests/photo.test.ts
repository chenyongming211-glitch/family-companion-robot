import test from "node:test";
import assert from "node:assert/strict";
import { photos, jpeg, jpegWithExif } from "./photo-fixture.ts";
import { preparePhoto } from "../src/pages/study/photo.ts";

const raw = "wxfile://tmp.jpg";
function setup() {
  const platform = (globalThis as any).wx = {};
  const removed: string[] = [];
  const env = photos(platform, removed);
  return { ...env, platform, removed, run: () => preparePhoto(env.canvas(), raw, () => true) };
}

test("strip APP1 before decode and export a bounded upright JPEG for all EXIF orientations", async () => {
  // Destination of original top-left, top-right and bottom-left corners.
  const corners = ["TL TR BL", "TR TL BR", "BR BL TR", "BL BR TL",
    "TL BL TR", "TR BR TL", "BR TR BL", "BL TL BR"];
  for (let n = 0; n <= 8; n++) {
    const { state, run, exports, decodes } = setup();
    state.input = jpeg(4000, 3000, n, n % 2 === 0);
    assert.equal(await run(), "wxfile://preview1.jpg");
    assert.equal(decodes.length, 1);
    assert.equal(decodes[0].includes(Buffer.from([255,225])), false);
    const output = exports[0];
    const { width, height, destWidth, destHeight, canvas, fileType } = output;
    assert.equal(fileType, "jpg");
    assert.deepEqual([width, height], n < 5 ? [2560,1920] : [1920,2560]);
    assert.deepEqual([destWidth, destHeight], [width, height]);
    assert.deepEqual(canvas.drawing.rect, [0,0,2560,1920]);
    const [a,b,c,d,e,f] = canvas.drawing.matrix;
    const corner = (x: number, y: number) => {
      const u = a*x + c*y + e, v = b*x + d*y + f;
      assert.ok([0,width].includes(u) && [0,height].includes(v));
      return (v ? "B" : "T") + (u ? "R" : "L");
    };
    assert.equal([corner(0,0), corner(2560,0), corner(0,1920)].join(" "), corners[(n || 1)-1]);
  }
});

test("EXIF orientation survives empty directories and agreeing duplicates", async () => {
  for (const dirs of [[[6], []], [[], [6]], [[6], [6]], [[6, 6]], [[], []]]) {
    const { state, run, decodes, exports } = setup();
    state.input = jpegWithExif(dirs);
    await run();
    assert.equal(decodes[0].includes(Buffer.from([255,225])), false);
    const rotated = dirs.flat().length > 0;
    assert.deepEqual(exports[0].canvas.drawing.matrix, rotated ? [0,1,-1,0,1920,0] : [1,0,0,1,0,0],
      "use the explicit orientation exactly once");
  }
});

for (const dirs of [[[1], [6]], [[6], [1]], [[8, 6]]]) {
  test("EXIF orientation conflict is rejected: " + JSON.stringify(dirs), async () => {
    const { state, run, decodes, exports } = setup();
    state.input = jpegWithExif(dirs, false);
    await assert.rejects(run(), /方向.*重拍/);
    assert.equal(decodes.length, 0);
    assert.equal(exports.length, 0);
  });
}

test("EXIF orientation must be valid even after a valid first entry", async () => {
  const { state, run, decodes } = setup();
  state.input = jpegWithExif([[6, 9]]);
  await assert.rejects(run(), /无法读取照片.*重拍/);
  assert.equal(decodes.length, 0);
});

test("check file sizes before reading and before preview, and dimensions before decoding", async () => {
  const { state, run, removed, reads, exports, decodes } = setup();
  state.size = (8 << 20) + 1;
  await assert.rejects(run());
  assert.deepEqual(reads, []);
  state.size = 8 << 20;
  for (const bytes of [jpeg(8193,1), jpeg(1,8193), jpeg(4000,4001), jpeg(0,1),
    jpeg(4000,3000,9), jpeg().slice(0,26), new ArrayBuffer(20)]) {
    state.input = bytes;
    await assert.rejects(run());
  }
  assert.deepEqual(decodes, []);
  state.input = jpeg(4000,4000);
  state.height = 4000;
  state.outputSize = (8 << 20) + 1;
  await assert.rejects(run());
  assert.ok(removed.includes("wxfile://preview1.jpg"));
  state.outputSize = 8 << 20;
  assert.equal(await run(), "wxfile://preview2.jpg");
  state.input = jpeg(240,320);
  state.width = 240;
  state.height = 320;
  await run();
  assert.deepEqual(exports.at(-1).canvas.drawing.rect, [0,0,240,320]);
});

test("cancel during decode never draws or exports, and mismatched dimensions are rejected", async () => {
  const { canvas, exports, state, run } = setup();
  const target = canvas();
  const pending = Promise.withResolvers<any>();
  target.createImage = () => ({
    width: state.width, height: state.height,
    set src(_: string) { pending.resolve(this); },
  });
  let active = true;
  const result = preparePhoto(target, raw, () => active);
  const image = await pending.promise;
  active = false;
  image.onload();
  await assert.rejects(result);
  assert.deepEqual(target.drawing, {});
  state.width--;
  await assert.rejects(run());
  assert.equal(exports.length, 0);
});

test("reject truncated or oversized file contents even if camera file info was valid", async () => {
  const { state, run, decodes } = setup();
  const data = jpeg();
  state.input = data.slice(0,-2);
  await assert.rejects(run());
  const large = new Uint8Array((8 << 20) + 1);
  large.set(new Uint8Array(data));
  large.set([255,217], large.length - 2);
  state.input = large.buffer;
  await assert.rejects(run());
  assert.deepEqual(decodes, []);
});
