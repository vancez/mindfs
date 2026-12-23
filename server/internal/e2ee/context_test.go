package e2ee

import "testing"

func TestBuildStreamMetadataProofGoldenVector(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	got := BuildStreamMetadataProof(
		key,
		"GET",
		"/api/file?path=a.txt&raw=1&root=r",
		"MDEyMzQ1Njc4OWFiY2RlZg",
		"image/png",
		"1234",
		"",
		"download",
	)
	want := "yJZgeh+1F9rNRcaHqagoPaWjQsmLzjq8rVHTH8zBmFQ="
	if got != want {
		t.Fatalf("metadata proof = %q, want %q", got, want)
	}
}

func TestEnvelopeAndWSFrameAAD(t *testing.T) {
	if got, want := string(RequestEnvelopeAAD("POST", "/api/x", "nonce")), "mindfs-envelope-v1\x1frequest\x1fPOST\x1f/api/x\x1fnonce"; got != want {
		t.Fatalf("request AAD = %q, want %q", got, want)
	}
	if got, want := string(ResponseEnvelopeAAD("GET", "/api/x", "nonce")), "mindfs-envelope-v1\x1fresponse\x1fGET\x1f/api/x\x1fnonce"; got != want {
		t.Fatalf("response AAD = %q, want %q", got, want)
	}
	if got, want := string(WSAAD(WSFrameClientToServer, 0)), "mindfs-ws-frame-v1\x1fc2s\x1f0"; got != want {
		t.Fatalf("ws AAD = %q, want %q", got, want)
	}
	if string(WSAAD(WSFrameServerToClient, 1)) == string(WSAAD(WSFrameClientToServer, 1)) {
		t.Fatal("ws AAD must distinguish directions")
	}
}

func TestWSFrameAADBindsConnectionNonce(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	plaintext := []byte(`{"type":"session.cancel"}`)
	aad := WSAADForConnection(WSFrameClientToServer, "conn-nonce-a", 0)
	if got, want := string(aad), "mindfs-ws-frame-v2\x1fc2s\x1fconn-nonce-a\x1f0"; got != want {
		t.Fatalf("ws v2 AAD = %q, want %q", got, want)
	}
	if string(WSAADForConnection(WSFrameServerToClient, "conn-nonce-a", 0)) == string(aad) {
		t.Fatal("ws v2 AAD must distinguish directions")
	}
	if string(WSAADForConnection(WSFrameClientToServer, "conn-nonce-b", 0)) == string(aad) {
		t.Fatal("ws v2 AAD must distinguish connection nonces")
	}
	envelope, err := EncryptBytesWithAAD(key, aad, plaintext)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecryptBytesWithAAD(key, WSAADForConnection(WSFrameClientToServer, "conn-nonce-b", 0), envelope); err == nil {
		t.Fatal("expected a frame from another connection nonce to be rejected")
	}
	got, err := DecryptBytesWithAAD(key, aad, envelope)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(plaintext) {
		t.Fatalf("plaintext = %q", got)
	}
	if got := string(WSAADForProtocol(WSFrameProtocolVersionV1, WSFrameClientToServer, "conn-nonce-a", 0)); got != string(WSAAD(WSFrameClientToServer, 0)) {
		t.Fatalf("v1 protocol AAD = %q, want legacy AAD", got)
	}
	if got := string(WSAADForProtocol(WSFrameProtocolVersionV2, WSFrameClientToServer, "conn-nonce-a", 0)); got != string(aad) {
		t.Fatalf("v2 protocol AAD = %q, want connection AAD", got)
	}
}

func TestNegotiateWSFrameProtocol(t *testing.T) {
	cases := []struct {
		requested int
		want      int
	}{
		{0, WSFrameProtocolVersionV1},
		{WSFrameProtocolVersionV1, WSFrameProtocolVersionV1},
		{WSFrameProtocolVersionV2, WSFrameProtocolVersionV2},
		{99, WSFrameProtocolVersionV2},
	}
	for _, tc := range cases {
		if got := NegotiateWSFrameProtocol(tc.requested); got != tc.want {
			t.Fatalf("NegotiateWSFrameProtocol(%d) = %d, want %d", tc.requested, got, tc.want)
		}
	}
}

func TestEnvelopeAADRejectsSwappedBodies(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	plaintext := []byte(`{"content":"secret"}`)
	envelope, err := EncryptBytesWithAAD(key, RequestEnvelopeAAD("POST", "/api/file", "nonce-a"), plaintext)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecryptBytesWithAAD(key, RequestEnvelopeAAD("POST", "/api/file", "nonce-b"), envelope); err == nil {
		t.Fatal("expected a different request context to reject the envelope")
	}
	got, err := DecryptBytesWithAAD(key, RequestEnvelopeAAD("POST", "/api/file", "nonce-a"), envelope)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(plaintext) {
		t.Fatalf("plaintext = %q", got)
	}
}
