package e2ee

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"strconv"
)

const (
	WSFrameClientToServer = "c2s"
	WSFrameServerToClient = "s2c"

	// WSFrameProtocolVersionV1 binds frames to their direction and sequence
	// only. It is kept for older clients that still negotiate v1.
	WSFrameProtocolVersionV1 = 1
	// WSFrameProtocolVersionV2 additionally binds every frame to the unique
	// random nonce of its WebSocket connection, so frames captured from an
	// earlier connection cannot be replayed on a reconnect.
	WSFrameProtocolVersionV2 = 2
	// WSFrameProtocolVersion is the latest frame protocol version.
	WSFrameProtocolVersion = WSFrameProtocolVersionV2
)

// WSConnectionContext carries the negotiated transport parameters bound to a
// single WebSocket connection.
type WSConnectionContext struct {
	ProtoVersion    int
	ConnectionNonce string
}

// NegotiateWSFrameProtocol picks the frame protocol supported by both ends.
func NegotiateWSFrameProtocol(requested int) int {
	if requested >= WSFrameProtocolVersionV2 {
		return WSFrameProtocolVersionV2
	}
	return WSFrameProtocolVersionV1
}

func buildTransportProof(key []byte, label string, parts ...string) string {
	h := hmac.New(sha256.New, key)
	sum := sha256.Sum256([]byte(joinParts(label, parts...)))
	_, _ = h.Write(sum[:])
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

// RequestEnvelopeAAD binds an encrypted JSON request body to the proof context.
func RequestEnvelopeAAD(method, path, nonce string) []byte {
	return []byte(joinParts("mindfs-envelope-v1", "request", method, path, nonce))
}

// ResponseEnvelopeAAD binds an encrypted JSON response body to the request that
// produced it. A relay cannot move a valid response envelope to another request.
func ResponseEnvelopeAAD(method, path, nonce string) []byte {
	return []byte(joinParts("mindfs-envelope-v1", "response", method, path, nonce))
}

// WSAAD binds a WebSocket frame to its direction and position in the stream.
// It is the legacy protocol v1 AAD, which is not bound to the connection.
func WSAAD(direction string, sequence uint64) []byte {
	return []byte(joinParts("mindfs-ws-frame-v1", direction, strconv.FormatUint(sequence, 10)))
}

// WSAADForConnection binds a WebSocket frame to its direction, the unique random
// nonce of the WebSocket connection, and its position in the stream. Replaying
// frames captured from a previous connection fails authentication because that
// connection used a different nonce.
func WSAADForConnection(direction, connectionNonce string, sequence uint64) []byte {
	return []byte(joinParts("mindfs-ws-frame-v2", direction, connectionNonce, strconv.FormatUint(sequence, 10)))
}

// WSAADForProtocol returns the frame AAD for the negotiated protocol version.
func WSAADForProtocol(version int, direction, connectionNonce string, sequence uint64) []byte {
	if version >= WSFrameProtocolVersionV2 {
		return WSAADForConnection(direction, connectionNonce, sequence)
	}
	return WSAAD(direction, sequence)
}

// BuildStreamMetadataProof authenticates the HTTP metadata served alongside an
// encrypted raw-download stream.
func BuildStreamMetadataProof(key []byte, method, path, nonce, contentType, contentLength, contentDisposition, streamMarker string) string {
	return buildTransportProof(
		key,
		"mindfs-stream-meta-v1",
		method,
		path,
		nonce,
		contentType,
		contentLength,
		contentDisposition,
		streamMarker,
	)
}
