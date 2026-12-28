package e2ee

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"strconv"
)

const (
	// ProtocolVersion is the current MindFS E2EE transport protocol version.
	// v3 uses binary compressed AES-GCM packets for HTTP APIs and WebSocket
	// frames, plus MFSC2 chunk-compressed binary streams for files.
	ProtocolVersion = 3

	WSFrameClientToServer = "c2s"
	WSFrameServerToClient = "s2c"
)

// WSConnectionContext carries the authenticated per-connection nonce bound to
// every WebSocket frame on that connection.
type WSConnectionContext struct {
	ConnectionNonce string
}

func buildTransportProof(key []byte, label string, parts ...string) string {
	h := hmac.New(sha256.New, key)
	sum := sha256.Sum256([]byte(joinParts(label, parts...)))
	_, _ = h.Write(sum[:])
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

// RequestEnvelopeAAD binds an encrypted HTTP request body to the request proof context.
func RequestEnvelopeAAD(method, path, nonce string) []byte {
	return []byte(joinParts("mindfs-envelope-v2", "request", method, path, nonce))
}

// ResponseEnvelopeAAD binds an encrypted HTTP response body to the request that
// produced it. A relay cannot move a valid response packet to another request.
func ResponseEnvelopeAAD(method, path, nonce string) []byte {
	return []byte(joinParts("mindfs-envelope-v2", "response", method, path, nonce))
}

// WSAAD binds a WebSocket frame to its direction, the unique random nonce of
// the WebSocket connection, and its position in the stream.
func WSAAD(direction, connectionNonce string, sequence uint64) []byte {
	return []byte(joinParts("mindfs-ws-frame-v3", direction, connectionNonce, strconv.FormatUint(sequence, 10)))
}

// BuildStreamMetadataProof authenticates the HTTP metadata served alongside an
// encrypted raw-download stream.
func BuildStreamMetadataProof(key []byte, method, path, nonce, contentType, contentDisposition, streamMarker string) string {
	return buildTransportProof(
		key,
		"mindfs-stream-meta-v2",
		method,
		path,
		nonce,
		contentType,
		contentDisposition,
		streamMarker,
	)
}
