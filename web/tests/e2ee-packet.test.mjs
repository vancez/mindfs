import assert from "node:assert/strict";
import {
  E2EE_PACKET_VERSION,
  openPacket,
  sealPacket,
} from "../src/services/e2eePacket.ts";
import { buildEnvelopeAAD } from "../src/services/e2eeProof.ts";

const encoder = new TextEncoder();
const decoder = new TextDecoder();
const keyBytes = encoder.encode("0123456789abcdef0123456789abcdef");
const key = await crypto.subtle.importKey("raw", keyBytes, { name: "AES-GCM" }, false, ["encrypt", "decrypt"]);
const aad = buildEnvelopeAAD("response", "GET", "/api/tree", "MDEyMzQ1Njc4OWFiY2RlZg");

// Empty payload
{
  const pkt = await sealPacket(key, new Uint8Array(0), aad);
  assert.equal(pkt[0], E2EE_PACKET_VERSION);
  const out = await openPacket(key, pkt, aad);
  assert.equal(out.byteLength, 0);
}

// Small payload stays raw
{
  const plain = encoder.encode(JSON.stringify({ ok: true, name: "mindfs" }));
  const pkt = await sealPacket(key, plain, aad);
  assert.equal(pkt.byteLength, 1 + 12 + 1 + plain.byteLength + 16);
  const out = await openPacket(key, pkt, aad);
  assert.equal(decoder.decode(out), decoder.decode(plain));
}

// Large compressible JSON shrinks heavily
{
  const plain = encoder.encode(JSON.stringify({
    items: Array.from({ length: 200 }, (_, i) => ({
      path: `server/internal/api/file_${i}.go`,
      kind: "file",
      status: "modified",
    })),
  }));
  const pkt = await sealPacket(key, plain, aad);
  assert.ok(pkt.byteLength < plain.byteLength / 4, `expected strong compression: pkt=${pkt.byteLength} plain=${plain.byteLength}`);
  const out = await openPacket(key, pkt, aad, plain.byteLength);
  assert.deepEqual(out, plain);
  await assert.rejects(() => openPacket(key, pkt, aad, plain.byteLength - 1), /e2ee_plaintext_too_large/);
}

// Incompressible random bytes stay raw
{
  const plain = crypto.getRandomValues(new Uint8Array(4096));
  const pkt = await sealPacket(key, plain, aad);
  assert.equal(pkt.byteLength, 1 + 12 + 1 + plain.byteLength + 16);
  const out = await openPacket(key, pkt, aad);
  assert.deepEqual(out, plain);
}

// Tampering & wrong AAD & wrong version
{
  const plain = encoder.encode("secret message ".repeat(100));
  const pkt = await sealPacket(key, plain, aad);

  const badVersion = pkt.slice();
  badVersion[0] = 0x99;
  await assert.rejects(() => openPacket(key, badVersion, aad), /e2ee_packet_invalid/);

  const badCipher = pkt.slice();
  badCipher[badCipher.length - 1] ^= 0xff;
  await assert.rejects(() => openPacket(key, badCipher, aad), /e2ee_packet_invalid/);

  const wrongAAD = buildEnvelopeAAD("response", "GET", "/api/other", "MDEyMzQ1Njc4OWFiY2RlZg");
  await assert.rejects(() => openPacket(key, pkt, wrongAAD), /e2ee_packet_invalid/);
}

console.log("e2ee packet tests passed");
