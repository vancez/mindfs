import assert from "node:assert/strict";
import {
  buildStreamAAD,
  concatBytes,
  decryptBufferedStream,
  decryptResponseToBlob,
  E2EE_STREAM_CHUNK_SIZE,
  E2EE_STREAM_FLAG_COMPRESSED,
  E2EE_STREAM_FLAG_FINAL,
  E2EE_STREAM_MAGIC,
  E2EE_STREAM_PURPOSE_DOWNLOAD,
  E2EE_STREAM_PURPOSE_UPLOAD,
  encryptedStreamSize,
  isCompressibleFile,
  StreamDecryptor,
  StreamEncryptor,
} from "../src/services/e2eeStream.ts";

const keyBytes = new TextEncoder().encode("0123456789abcdef0123456789abcdef");
const key = await crypto.subtle.importKey("raw", keyBytes, { name: "AES-GCM" }, false, ["encrypt", "decrypt"]);
const nonce = "MDEyMzQ1Njc4OWFiY2RlZg";

async function encryptStream(plaintext, options = {}) {
  const frames = [];
  const encryptor = new StreamEncryptor(
    options.key || key,
    options.purpose || E2EE_STREAM_PURPOSE_UPLOAD,
    options.nonce || nonce,
    (frame) => frames.push(frame.slice()),
    { compress: options.compress ?? false },
  );
  const chunkSize = options.writeChunkSize || 0;
  if (chunkSize > 0) {
    for (let offset = 0; offset < plaintext.length; offset += chunkSize) {
      await encryptor.write(plaintext.subarray(offset, Math.min(offset + chunkSize, plaintext.length)));
    }
  } else {
    await encryptor.write(plaintext);
  }
  await encryptor.close();
  return concatBytes(frames);
}

async function decryptStream(ciphertext, options = {}) {
  const decryptor = new StreamDecryptor(
    options.key || key,
    options.purpose || E2EE_STREAM_PURPOSE_UPLOAD,
    options.nonce || nonce,
  );
  const parts = [];
  const chunkSize = options.readChunkSize || 0;
  if (chunkSize > 0) {
    for (let offset = 0; offset < ciphertext.length; offset += chunkSize) {
      parts.push(...await decryptor.push(ciphertext.subarray(offset, Math.min(offset + chunkSize, ciphertext.length))));
    }
  } else {
    parts.push(...await decryptor.push(ciphertext));
  }
  decryptor.finish();
  return concatBytes(parts);
}

function splitFrames(ciphertext) {
  assert.deepEqual([...ciphertext.subarray(0, E2EE_STREAM_MAGIC.length)], [...E2EE_STREAM_MAGIC], "magic");
  const frames = [];
  let offset = E2EE_STREAM_MAGIC.length;
  while (offset < ciphertext.length) {
    const view = new DataView(ciphertext.buffer, ciphertext.byteOffset, ciphertext.byteLength);
    const length = view.getUint32(offset, false);
    const end = offset + 17 + length;
    assert.ok(end <= ciphertext.length, "frame must fit");
    frames.push({
      start: offset,
      end,
      length,
      flags: ciphertext[offset + 4],
      nonce: ciphertext.slice(offset + 5, offset + 17),
      ciphertext: ciphertext.slice(offset + 17, end),
    });
    offset = end;
  }
  return frames;
}

function joinFrames(frames) {
  return concatBytes([
    E2EE_STREAM_MAGIC,
    ...frames.map(frame => frame.bytes),
  ]);
}

function frameBytes(ciphertext, frame) {
  return ciphertext.slice(frame.start, frame.end);
}

const sizes = [0, 1, E2EE_STREAM_CHUNK_SIZE - 1, E2EE_STREAM_CHUNK_SIZE, E2EE_STREAM_CHUNK_SIZE + 1, 2 * E2EE_STREAM_CHUNK_SIZE + 7];
for (const compress of [false, true]) {
  for (const size of sizes) {
    const plaintext = new Uint8Array(size);
    for (let i = 0; i < size; i += 1) {
      plaintext[i] = (i * 31 + 7) & 0xff;
    }
    const ciphertext = await encryptStream(plaintext, { writeChunkSize: 100003, compress });
    if (!compress) {
      assert.equal(ciphertext.length, encryptedStreamSize(size), `ciphertext size for ${size}`);
    } else if (size >= E2EE_STREAM_CHUNK_SIZE) {
      assert.ok(ciphertext.length < size / 4, `compressed stream should shrink significantly for ${size}`);
    }
    const decrypted = await decryptStream(ciphertext);
    assert.equal(decrypted.length, plaintext.length, `decrypted length for ${size}`);
    assert.deepEqual(decrypted, plaintext, `round trip for ${size} (compress=${compress})`);
  }
}

const exact = await encryptStream(new Uint8Array(E2EE_STREAM_CHUNK_SIZE), { compress: false });
const exactFrames = splitFrames(exact);
assert.equal(exactFrames.length, 2, "exact chunk emits a trailing empty final frame");
assert.equal(exactFrames[0].flags, 0);
assert.equal(exactFrames[0].length, E2EE_STREAM_CHUNK_SIZE + 16);
assert.equal(exactFrames[1].flags, E2EE_STREAM_FLAG_FINAL);
assert.equal(exactFrames[1].length, 16);

const compressedExact = await encryptStream(new Uint8Array(E2EE_STREAM_CHUNK_SIZE), { compress: true });
const compressedFrames = splitFrames(compressedExact);
assert.equal(compressedFrames.length, 2);
assert.equal(compressedFrames[0].flags, E2EE_STREAM_FLAG_COMPRESSED);
assert.ok(compressedFrames[0].length < E2EE_STREAM_CHUNK_SIZE / 20);

const empty = await encryptStream(new Uint8Array(0), { compress: true });
const emptyFrames = splitFrames(empty);
assert.equal(emptyFrames.length, 1);
assert.equal(emptyFrames[0].flags, E2EE_STREAM_FLAG_FINAL);
assert.equal(emptyFrames[0].length, 16);

assert.equal(
  new TextDecoder().decode(buildStreamAAD(E2EE_STREAM_PURPOSE_DOWNLOAD, nonce, 0, 0)),
  `mindfs-stream-v2\x1f${E2EE_STREAM_PURPOSE_DOWNLOAD}\x1f${nonce}\x1f0\x1f0`,
);
assert.equal(
  new TextDecoder().decode(buildStreamAAD(E2EE_STREAM_PURPOSE_DOWNLOAD, nonce, 2, E2EE_STREAM_FLAG_FINAL | E2EE_STREAM_FLAG_COMPRESSED)),
  `mindfs-stream-v2\x1f${E2EE_STREAM_PURPOSE_DOWNLOAD}\x1f${nonce}\x1f2\x1f3`,
);

const plaintext = new TextEncoder().encode("stream integrity payload ".repeat(90000));
const ciphertext = await encryptStream(plaintext, { compress: true });
const frames = splitFrames(ciphertext);

async function assertRejects(name, data, options = {}) {
  await assert.rejects(
    () => decryptStream(data, options),
    undefined,
    name,
  );
}

const magicTampered = ciphertext.slice();
magicTampered[0] ^= 0xff;
await assertRejects("magic tamper", magicTampered);

const flagsTampered = ciphertext.slice();
flagsTampered[frames[0].start + 4] ^= E2EE_STREAM_FLAG_FINAL;
await assertRejects("final flag tamper", flagsTampered);

const compFlagTampered = ciphertext.slice();
compFlagTampered[frames[0].start + 4] ^= E2EE_STREAM_FLAG_COMPRESSED;
await assertRejects("compressed flag tamper", compFlagTampered);

const cipherTampered = ciphertext.slice();
cipherTampered[frames[0].start + 17] ^= 0xff;
await assertRejects("ciphertext tamper", cipherTampered);

const truncated = ciphertext.slice(0, ciphertext.length - 1);
await assertRejects("truncated final frame", truncated);

const droppedFinal = joinFrames(frames.slice(0, -1).map(frame => ({ bytes: frameBytes(ciphertext, frame) })));
await assertRejects("missing final frame", droppedFinal);

const reordered = joinFrames([
  { bytes: frameBytes(ciphertext, frames[1]) },
  { bytes: frameBytes(ciphertext, frames[0]) },
  ...frames.slice(2).map(frame => ({ bytes: frameBytes(ciphertext, frame) })),
]);
await assertRejects("reordered frames", reordered);

const duplicated = joinFrames([
  { bytes: frameBytes(ciphertext, frames[0]) },
  ...frames.map(frame => ({ bytes: frameBytes(ciphertext, frame) })),
]);
await assertRejects("duplicated frame", duplicated);

const trailing = concatBytes([ciphertext, new Uint8Array([0])]);
await assertRejects("trailing data", trailing);

await assertRejects("wrong nonce", ciphertext, { nonce: "AAAAAAAAAAAAAAAAAAAAAA" });
await assertRejects("wrong purpose", ciphertext, { purpose: E2EE_STREAM_PURPOSE_DOWNLOAD });

const wrongKey = await crypto.subtle.importKey(
  "raw",
  new TextEncoder().encode("ffffffffffffffffffffffffffffffff"),
  { name: "AES-GCM" },
  false,
  ["encrypt", "decrypt"],
);
await assertRejects("wrong key", ciphertext, { key: wrongKey });

const buffered = await decryptBufferedStream(ciphertext, key, E2EE_STREAM_PURPOSE_UPLOAD, nonce);
assert.deepEqual(buffered, plaintext);

const response = new Response(ciphertext, { headers: { "Content-Type": "application/octet-stream" } });
const blob = await decryptResponseToBlob(response, key, E2EE_STREAM_PURPOSE_UPLOAD, nonce, "text/plain");
assert.equal(blob.type, "text/plain");
assert.deepEqual(new Uint8Array(await blob.arrayBuffer()), plaintext);

assert.equal(isCompressibleFile("text/plain", "notes.txt"), true);
assert.equal(isCompressibleFile("application/json", "data.json"), true);
assert.equal(isCompressibleFile("image/png", "photo.png"), false);
assert.equal(isCompressibleFile("video/mp4", "clip.mp4"), false);
assert.equal(isCompressibleFile("application/zip", "archive.zip"), false);

console.log("e2ee stream tests passed");
