package e2ee

import (
	"bytes"
	"compress/zlib"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"

	"golang.org/x/crypto/hkdf"
)

const (
	InfoTransport = "transport"

	// PacketVersion identifies the binary AES-GCM packet wire layout:
	//   [version(1B)=0x01 | nonce(12B) | ciphertext+tag(>=16B)]
	// Decrypted inner payload layout:
	//   - Raw:  [0x00 | plaintext...]
	//   - Zlib: [0x01 | uint32_be(uncompressed_len) | zlib_stream...]
	PacketVersion byte = 0x01

	PacketEncodingRaw  byte = 0x00
	PacketEncodingZlib byte = 0x01

	// PacketCompressMinBytes skips compression on tiny payloads where headers
	// rarely pay for themselves.
	PacketCompressMinBytes = 256

	// DefaultMaxPlaintextBytes caps decompressed payload size when callers do
	// not specify a stricter bound.
	DefaultMaxPlaintextBytes = 64 << 20

	packetNonceSize  = 12
	packetTagSize    = 16
	packetHeaderSize = 1 + packetNonceSize
)

var (
	// ErrPacketInvalid is returned for malformed, unknown-version, or tampered packets.
	ErrPacketInvalid = errors.New("e2ee packet invalid")
	// ErrPlaintextTooLarge is returned when a decoded or decompressed payload exceeds the allowed limit.
	ErrPlaintextTooLarge = errors.New("e2ee plaintext too large")
)

type DerivedKey struct {
	Transport []byte
}

func GenerateECDHKeypair() (*ecdh.PrivateKey, string, error) {
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, "", err
	}
	return priv, base64.StdEncoding.EncodeToString(priv.PublicKey().Bytes()), nil
}

func DecodePublicKey(encoded string) (*ecdh.PublicKey, error) {
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, err
	}
	return ecdh.P256().NewPublicKey(raw)
}

// BuildOpenProof binds the requested protocol version into the client pairing
// proof so a relay cannot downgrade or replay handshakes across versions.
func BuildOpenProof(pairingSecret, nodeID, clientEphPK, clientNonce string, protoVersion int) string {
	return buildProof(pairingSecret, "mindfs-e2ee-open-v3", nodeID, clientEphPK, clientNonce, strconv.Itoa(protoVersion))
}

// BuildAcceptProof authenticates the server handshake response and protocol version.
func BuildAcceptProof(pairingSecret, nodeID, clientEphPK, nodeEphPK, clientNonce, serverNonce string, protoVersion int) string {
	return buildProof(pairingSecret, "mindfs-e2ee-accept-v3", nodeID, clientEphPK, nodeEphPK, clientNonce, serverNonce, strconv.Itoa(protoVersion))
}

func buildProof(pairingSecret, label string, parts ...string) string {
	h := hmac.New(sha256.New, []byte(pairingSecret))
	sum := sha256.Sum256([]byte(joinParts(label, parts...)))
	_, _ = h.Write(sum[:])
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

func VerifyProof(expected, provided string) bool {
	return hmac.Equal([]byte(expected), []byte(provided))
}

func BuildRequestProof(key []byte, method, path, ts, nonce, clientID string) string {
	return buildTransportProof(key, "mindfs-request-proof", method, path, ts, nonce, clientID)
}

func DeriveKey(pairingSecret, nodeID, clientEphPK, nodeEphPK, clientNonce, serverNonce string, localPriv *ecdh.PrivateKey, remotePub *ecdh.PublicKey) (DerivedKey, error) {
	sharedSecret, err := localPriv.ECDH(remotePub)
	if err != nil {
		return DerivedKey{}, err
	}
	infoHash := sha256.Sum256([]byte(joinParts("", nodeID, clientEphPK, nodeEphPK, clientNonce, serverNonce)))
	salt := sha256.Sum256([]byte(pairingSecret))
	sessionMaster, err := hkdfBytes(sharedSecret, salt[:], infoHash[:], 32)
	if err != nil {
		return DerivedKey{}, err
	}
	transportKey, err := hkdfBytes(sessionMaster, nil, []byte(InfoTransport), 32)
	if err != nil {
		return DerivedKey{}, err
	}
	return DerivedKey{Transport: transportKey}, nil
}

// SealJSON marshals value as JSON and encrypts it into a binary packet,
// compressing before encryption when beneficial.
func SealJSON(key, aad []byte, value any) ([]byte, error) {
	payload, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return SealBytes(key, aad, payload)
}

// SealBytes compresses plaintext (when >= PacketCompressMinBytes and smaller)
// and encrypts it into a binary AES-GCM packet: [0x01 | nonce(12B) | ct+tag].
func SealBytes(key, aad, plaintext []byte) ([]byte, error) {
	inner, err := encodeInnerPayload(plaintext)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	out := make([]byte, packetHeaderSize, packetHeaderSize+len(inner)+packetTagSize)
	out[0] = PacketVersion
	nonce := out[1:packetHeaderSize]
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	out = aead.Seal(out, nonce, inner, aad)
	return out, nil
}

// OpenJSON decrypts, decompresses (if compressed), and unmarshals a binary packet.
func OpenJSON(key, aad, packet []byte, maxPlaintextBytes int, out any) error {
	plaintext, err := OpenBytes(key, aad, packet, maxPlaintextBytes)
	if err != nil {
		return err
	}
	return json.Unmarshal(plaintext, out)
}

// OpenBytes decrypts and (when compressed) decompresses a binary packet while
// enforcing maxPlaintextBytes to prevent decompression bombs.
func OpenBytes(key, aad, packet []byte, maxPlaintextBytes int) ([]byte, error) {
	if maxPlaintextBytes <= 0 {
		maxPlaintextBytes = DefaultMaxPlaintextBytes
	}
	if len(packet) < packetHeaderSize+packetTagSize {
		return nil, fmt.Errorf("%w: packet too short", ErrPacketInvalid)
	}
	if packet[0] != PacketVersion {
		return nil, fmt.Errorf("%w: unsupported version 0x%02x", ErrPacketInvalid, packet[0])
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := packet[1:packetHeaderSize]
	inner, err := aead.Open(nil, nonce, packet[packetHeaderSize:], aad)
	if err != nil {
		return nil, fmt.Errorf("%w: authentication failed", ErrPacketInvalid)
	}
	return decodeInnerPayload(inner, maxPlaintextBytes)
}

func encodeInnerPayload(plaintext []byte) ([]byte, error) {
	if len(plaintext) >= PacketCompressMinBytes && uint64(len(plaintext)) <= uint64(^uint32(0)) {
		compressed, err := compressZlib(plaintext)
		if err != nil {
			return nil, err
		}
		if 1+4+len(compressed) < 1+len(plaintext) {
			inner := make([]byte, 1+4+len(compressed))
			inner[0] = PacketEncodingZlib
			binary.BigEndian.PutUint32(inner[1:5], uint32(len(plaintext)))
			copy(inner[5:], compressed)
			return inner, nil
		}
	}
	inner := make([]byte, 1+len(plaintext))
	inner[0] = PacketEncodingRaw
	copy(inner[1:], plaintext)
	return inner, nil
}

func decodeInnerPayload(inner []byte, maxPlaintextBytes int) ([]byte, error) {
	if len(inner) < 1 {
		return nil, fmt.Errorf("%w: empty inner payload", ErrPacketInvalid)
	}
	switch inner[0] {
	case PacketEncodingRaw:
		raw := inner[1:]
		if len(raw) > maxPlaintextBytes {
			return nil, ErrPlaintextTooLarge
		}
		return raw, nil
	case PacketEncodingZlib:
		if len(inner) < 5 {
			return nil, fmt.Errorf("%w: truncated compressed header", ErrPacketInvalid)
		}
		expectedLen := int(binary.BigEndian.Uint32(inner[1:5]))
		if expectedLen < 0 || expectedLen > maxPlaintextBytes {
			return nil, ErrPlaintextTooLarge
		}
		return decompressZlib(inner[5:], expectedLen, maxPlaintextBytes)
	default:
		return nil, fmt.Errorf("%w: unknown encoding 0x%02x", ErrPacketInvalid, inner[0])
	}
}

func compressZlib(src []byte) ([]byte, error) {
	var buf bytes.Buffer
	zw, err := zlib.NewWriterLevel(&buf, zlib.BestSpeed)
	if err != nil {
		return nil, err
	}
	if _, err := zw.Write(src); err != nil {
		_ = zw.Close()
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func decompressZlib(src []byte, expectedLen, maxBytes int) ([]byte, error) {
	if expectedLen < 0 || expectedLen > maxBytes {
		return nil, ErrPlaintextTooLarge
	}
	zr, err := zlib.NewReader(bytes.NewReader(src))
	if err != nil {
		return nil, fmt.Errorf("%w: invalid zlib stream: %v", ErrPacketInvalid, err)
	}
	defer zr.Close()
	// Read up to expectedLen+1 bytes to detect streams that expand beyond the declared length.
	out, err := io.ReadAll(io.LimitReader(zr, int64(expectedLen)+1))
	if err != nil {
		return nil, fmt.Errorf("%w: zlib read failed: %v", ErrPacketInvalid, err)
	}
	if len(out) > expectedLen {
		return nil, ErrPlaintextTooLarge
	}
	if len(out) != expectedLen {
		return nil, fmt.Errorf("%w: decompressed length %d != declared %d", ErrPacketInvalid, len(out), expectedLen)
	}
	if err := zr.Close(); err != nil {
		return nil, fmt.Errorf("%w: zlib checksum failed: %v", ErrPacketInvalid, err)
	}
	return out, nil
}

func hkdfBytes(secret, salt, info []byte, length int) ([]byte, error) {
	reader := hkdf.New(sha256.New, secret, salt, info)
	out := make([]byte, length)
	if _, err := io.ReadFull(reader, out); err != nil {
		return nil, err
	}
	return out, nil
}

func joinParts(label string, parts ...string) string {
	buf := label
	for _, part := range parts {
		if buf != "" {
			buf += "\x1f"
		}
		buf += part
	}
	return buf
}
