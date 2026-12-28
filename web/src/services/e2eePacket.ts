export const E2EE_PACKET_VERSION = 0x01;
export const E2EE_PACKET_ENCODING_RAW = 0x00;
export const E2EE_PACKET_ENCODING_ZLIB = 0x01;
export const E2EE_PACKET_COMPRESS_MIN_BYTES = 256;
export const E2EE_DEFAULT_MAX_PLAINTEXT_BYTES = 64 << 20;

const PACKET_NONCE_SIZE = 12;
const PACKET_TAG_SIZE = 16;
const PACKET_HEADER_SIZE = 1 + PACKET_NONCE_SIZE;

export async function compressZlib(input: Uint8Array): Promise<Uint8Array> {
  const bytes = ownUint8Array(input);
  const source = new ReadableStream<Uint8Array>({
    start(controller) {
      if (bytes.byteLength > 0) {
        controller.enqueue(bytes);
      }
      controller.close();
    },
  });
  const stream = source.pipeThrough(new CompressionStream("deflate") as unknown as TransformStream<Uint8Array, Uint8Array>);
  const reader = stream.getReader();
  const chunks: Uint8Array[] = [];
  let total = 0;
  try {
    while (true) {
      const { done, value } = await reader.read();
      if (done) {
        break;
      }
      if (value && value.byteLength > 0) {
        chunks.push(value);
        total += value.byteLength;
      }
    }
  } finally {
    reader.releaseLock();
  }
  return concatChunks(chunks, total);
}

export async function decompressZlib(
  input: Uint8Array,
  expectedLength: number,
  maxBytes: number,
): Promise<Uint8Array> {
  if (!Number.isInteger(expectedLength) || expectedLength < 0 || expectedLength > maxBytes) {
    throw new Error("e2ee_plaintext_too_large");
  }
  const bytes = ownUint8Array(input);
  const source = new ReadableStream<Uint8Array>({
    start(controller) {
      if (bytes.byteLength > 0) {
        controller.enqueue(bytes);
      }
      controller.close();
    },
  });
  const stream = source.pipeThrough(new DecompressionStream("deflate") as unknown as TransformStream<Uint8Array, Uint8Array>);
  const reader = stream.getReader();
  const chunks: Uint8Array[] = [];
  let total = 0;
  try {
    while (true) {
      const { done, value } = await reader.read();
      if (done) {
        break;
      }
      if (value && value.byteLength > 0) {
        total += value.byteLength;
        if (total > expectedLength) {
          await reader.cancel("e2ee_plaintext_too_large").catch(() => {});
          throw new Error("e2ee_plaintext_too_large");
        }
        chunks.push(value);
      }
    }
  } catch (err) {
    if (err instanceof Error && err.message === "e2ee_plaintext_too_large") {
      throw err;
    }
    throw new Error("e2ee_packet_invalid");
  } finally {
    reader.releaseLock();
  }
  if (total !== expectedLength) {
    throw new Error("e2ee_packet_invalid");
  }
  return concatChunks(chunks, total);
}

async function encodeInnerPayload(plaintext: Uint8Array): Promise<Uint8Array> {
  if (plaintext.byteLength >= E2EE_PACKET_COMPRESS_MIN_BYTES && plaintext.byteLength <= 0xffffffff) {
    const compressed = await compressZlib(plaintext);
    if (1 + 4 + compressed.byteLength < 1 + plaintext.byteLength) {
      const inner = new Uint8Array(1 + 4 + compressed.byteLength);
      inner[0] = E2EE_PACKET_ENCODING_ZLIB;
      new DataView(inner.buffer).setUint32(1, plaintext.byteLength, false);
      inner.set(compressed, 5);
      return inner;
    }
  }
  const inner = new Uint8Array(1 + plaintext.byteLength);
  inner[0] = E2EE_PACKET_ENCODING_RAW;
  inner.set(plaintext, 1);
  return inner;
}

async function decodeInnerPayload(inner: Uint8Array, maxPlaintextBytes: number): Promise<Uint8Array> {
  if (inner.byteLength < 1) {
    throw new Error("e2ee_packet_invalid");
  }
  const encoding = inner[0];
  if (encoding === E2EE_PACKET_ENCODING_RAW) {
    const raw = inner.subarray(1);
    if (raw.byteLength > maxPlaintextBytes) {
      throw new Error("e2ee_plaintext_too_large");
    }
    return raw;
  }
  if (encoding === E2EE_PACKET_ENCODING_ZLIB) {
    if (inner.byteLength < 5) {
      throw new Error("e2ee_packet_invalid");
    }
    const view = new DataView(inner.buffer, inner.byteOffset, inner.byteLength);
    const expectedLen = view.getUint32(1, false);
    if (expectedLen > maxPlaintextBytes) {
      throw new Error("e2ee_plaintext_too_large");
    }
    return decompressZlib(inner.subarray(5), expectedLen, maxPlaintextBytes);
  }
  throw new Error("e2ee_packet_invalid");
}

export async function sealPacket(
  key: CryptoKey,
  plaintext: Uint8Array,
  aad?: Uint8Array,
): Promise<Uint8Array> {
  const inner = await encodeInnerPayload(plaintext);
  const nonce = crypto.getRandomValues(new Uint8Array(PACKET_NONCE_SIZE));
  const encrypted = await crypto.subtle.encrypt(
    {
      name: "AES-GCM",
      iv: toArrayBuffer(nonce),
      additionalData: aad ? toArrayBuffer(aad) : undefined,
      tagLength: 128,
    },
    key,
    toArrayBuffer(inner),
  );
  const ciphertext = new Uint8Array(encrypted);
  const packet = new Uint8Array(PACKET_HEADER_SIZE + ciphertext.byteLength);
  packet[0] = E2EE_PACKET_VERSION;
  packet.set(nonce, 1);
  packet.set(ciphertext, PACKET_HEADER_SIZE);
  return packet;
}

export async function openPacket(
  key: CryptoKey,
  packet: Uint8Array,
  aad?: Uint8Array,
  maxPlaintextBytes = E2EE_DEFAULT_MAX_PLAINTEXT_BYTES,
): Promise<Uint8Array> {
  if (packet.byteLength < PACKET_HEADER_SIZE + PACKET_TAG_SIZE) {
    throw new Error("e2ee_packet_invalid");
  }
  if (packet[0] !== E2EE_PACKET_VERSION) {
    throw new Error("e2ee_packet_invalid");
  }
  const nonce = packet.subarray(1, PACKET_HEADER_SIZE);
  const ciphertext = packet.subarray(PACKET_HEADER_SIZE);
  let decrypted: ArrayBuffer;
  try {
    decrypted = await crypto.subtle.decrypt(
      {
        name: "AES-GCM",
        iv: toArrayBuffer(nonce),
        additionalData: aad ? toArrayBuffer(aad) : undefined,
        tagLength: 128,
      },
      key,
      toArrayBuffer(ciphertext),
    );
  } catch {
    throw new Error("e2ee_packet_invalid");
  }
  return decodeInnerPayload(new Uint8Array(decrypted), maxPlaintextBytes);
}

function concatChunks(chunks: Uint8Array[], total: number): Uint8Array {
  if (chunks.length === 1) {
    return chunks[0];
  }
  const out = new Uint8Array(total);
  let offset = 0;
  for (const chunk of chunks) {
    out.set(chunk, offset);
    offset += chunk.byteLength;
  }
  return out;
}

function ownUint8Array(value: Uint8Array): Uint8Array {
  return value.byteOffset === 0 && value.byteLength === value.buffer.byteLength
    ? value
    : value.slice();
}

function toArrayBuffer(value: Uint8Array): ArrayBuffer {
  return value.buffer.slice(value.byteOffset, value.byteOffset + value.byteLength) as ArrayBuffer;
}
