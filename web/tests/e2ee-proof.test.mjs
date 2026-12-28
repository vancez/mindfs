import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import {
  buildEnvelopeAAD,
  buildRequestProof,
  buildStreamMetadataProof,
  buildWSAAD,
  E2EE_PROTOCOL_VERSION,
  encodeBase64Url,
  generateRequestNonce,
} from "../src/services/e2eeProof.ts";

const key = new TextEncoder().encode("0123456789abcdef0123456789abcdef");

const proof = await buildRequestProof(
  key,
  "GET",
  "/api/file?path=a.txt&raw=1&root=r",
  "2026-01-01T00:00:00Z",
  "MDEyMzQ1Njc4OWFiY2RlZg",
  "test-client",
);
assert.equal(proof, "l3lM8gycLcCFW1t3jusJVhq26goHGVmXOS4uahoAcGg=", "proof must match the Go golden vector");

const other = await buildRequestProof(
  key,
  "GET",
  "/api/file?path=a.txt&raw=1&root=r",
  "2026-01-01T00:00:00Z",
  "AAAAAAAAAAAAAAAAAAAAAA",
  "test-client",
);
assert.notEqual(other, proof, "changing the nonce must change the proof");

const nonces = new Set();
for (let i = 0; i < 64; i += 1) {
  const nonce = generateRequestNonce();
  assert.match(nonce, /^[A-Za-z0-9_-]{22}$/, "nonce must be 16-byte base64url without padding");
  nonces.add(nonce);
}
assert.equal(nonces.size, 64, "nonces must be unique");

assert.equal(encodeBase64Url(new Uint8Array([0, 1, 2, 251, 252, 253, 254, 255])), "AAEC-_z9_v8");
assert.equal(E2EE_PROTOCOL_VERSION, 3);

const decoder = new TextDecoder();
assert.equal(
  decoder.decode(buildEnvelopeAAD("request", "POST", "/api/x", "nonce")),
  "mindfs-envelope-v2\x1frequest\x1fPOST\x1f/api/x\x1fnonce",
);
assert.equal(
  decoder.decode(buildEnvelopeAAD("response", "GET", "/api/x", "nonce")),
  "mindfs-envelope-v2\x1fresponse\x1fGET\x1f/api/x\x1fnonce",
);
assert.equal(
  decoder.decode(buildWSAAD("c2s", "conn-nonce-a", 0)),
  "mindfs-ws-frame-v3\x1fc2s\x1fconn-nonce-a\x1f0",
);
assert.notEqual(
  decoder.decode(buildWSAAD("c2s", "conn-nonce-a", 1)),
  decoder.decode(buildWSAAD("s2c", "conn-nonce-a", 1)),
);
assert.notEqual(
  decoder.decode(buildWSAAD("c2s", "conn-nonce-a", 0)),
  decoder.decode(buildWSAAD("c2s", "conn-nonce-b", 0)),
  "WS frame AAD must be bound to the connection nonce",
);
assert.throws(
  () => buildWSAAD("c2s", "", 0),
  /e2ee_ws_nonce_missing/,
  "connection-bound frames must fail closed without a nonce",
);

const metadataProof = await buildStreamMetadataProof(
  key,
  "GET",
  "/api/file?path=a.txt&raw=1&root=r",
  "MDEyMzQ1Njc4OWFiY2RlZg",
  "image/png",
  "",
  "download",
);
const metadataProofOther = await buildStreamMetadataProof(
  key,
  "GET",
  "/api/file?path=a.txt&raw=1&root=r",
  "MDEyMzQ1Njc4OWFiY2RlZg",
  "text/plain",
  "",
  "download",
);
assert.notEqual(metadataProof, metadataProofOther, "metadata proof must bind content type");

const e2eeSource = readFileSync(new URL("../src/services/e2ee.ts", import.meta.url), "utf8");
assert.match(e2eeSource, /responseProtectionError/, "successful JSON responses must fail closed when E2EE is required");
assert.match(e2eeSource, /buildEnvelopeAAD\("request"/, "request bodies must be bound to the request context");
assert.match(e2eeSource, /buildEnvelopeAAD\("response"/, "response bodies must be bound to the request context");
assert.match(e2eeSource, /proto_version/, "protocol version must be enforced");
assert.match(e2eeSource, /buildWSAAD\(/, "WS frames must use the connection-bound frame AAD");
assert.match(e2eeSource, /mindfs-e2ee-open-v3/, "open proofs must bind v3 protocol version");
assert.match(e2eeSource, /mindfs-e2ee-accept-v3/, "accept proofs must bind v3 protocol version");
assert.match(e2eeSource, /sealPacket/, "E2EE requests and WS frames must use binary compressed packets");
assert.match(e2eeSource, /openPacket/, "E2EE responses and WS frames must decode binary compressed packets");

const fileSource = readFileSync(new URL("../src/services/file.ts", import.meta.url), "utf8");
assert.match(fileSource, /e2ee_metadata_invalid/, "raw download metadata must be authenticated");
assert.match(fileSource, /E2EE_STREAM_META_HEADER/, "raw download metadata proof header must be read");
assert.match(fileSource, /E2EE_STREAM_CONTENT_TYPE_HEADER/, "raw download MIME type header must be read");

const uploadSource = readFileSync(new URL("../src/services/upload.ts", import.meta.url), "utf8");
assert.match(uploadSource, /xhr\.responseType = "arraybuffer";/, "upload XHR must read binary E2EE responses as arraybuffer");
assert.doesNotMatch(uploadSource, /xhr\.responseText/, "upload XHR must not decode binary E2EE responses as UTF-8 text");

console.log("e2ee proof tests passed");
