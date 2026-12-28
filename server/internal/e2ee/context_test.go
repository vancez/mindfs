package e2ee

import "testing"

func TestBuildStreamMetadataProof(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	got := BuildStreamMetadataProof(
		key,
		"GET",
		"/api/file?path=a.txt&raw=1&root=r",
		"MDEyMzQ1Njc4OWFiY2RlZg",
		"image/png",
		"",
		"download",
	)
	want := "sfBZL8bhSWKTJQV0FiTo6Xw4/tjN1jRV+SmHl1UTOVk="
	if got != want {
		t.Fatalf("metadata proof = %q, want %q", got, want)
	}
	if other := BuildStreamMetadataProof(
		key,
		"GET",
		"/api/file?path=a.txt&raw=1&root=r",
		"MDEyMzQ1Njc4OWFiY2RlZg",
		"text/plain",
		"",
		"download",
	); other == got {
		t.Fatal("metadata proof must bind content type")
	}
}

func TestEnvelopeAndWSFrameAAD(t *testing.T) {
	if got, want := string(RequestEnvelopeAAD("POST", "/api/x", "nonce")), "mindfs-envelope-v2\x1frequest\x1fPOST\x1f/api/x\x1fnonce"; got != want {
		t.Fatalf("request AAD = %q, want %q", got, want)
	}
	if got, want := string(ResponseEnvelopeAAD("GET", "/api/x", "nonce")), "mindfs-envelope-v2\x1fresponse\x1fGET\x1f/api/x\x1fnonce"; got != want {
		t.Fatalf("response AAD = %q, want %q", got, want)
	}
	aad := WSAAD(WSFrameClientToServer, "conn-nonce-a", 0)
	if got, want := string(aad), "mindfs-ws-frame-v3\x1fc2s\x1fconn-nonce-a\x1f0"; got != want {
		t.Fatalf("ws AAD = %q, want %q", got, want)
	}
	if string(WSAAD(WSFrameServerToClient, "conn-nonce-a", 0)) == string(aad) {
		t.Fatal("ws AAD must distinguish directions")
	}
	if string(WSAAD(WSFrameClientToServer, "conn-nonce-b", 0)) == string(aad) {
		t.Fatal("ws AAD must distinguish connection nonces")
	}
}

func TestWSFrameAADBindsConnectionNonce(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	plaintext := []byte(`{"type":"session.cancel"}`)
	aad := WSAAD(WSFrameClientToServer, "conn-nonce-a", 0)
	packet, err := SealBytes(key, aad, plaintext)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenBytes(key, WSAAD(WSFrameClientToServer, "conn-nonce-b", 0), packet, 1024); err == nil {
		t.Fatal("expected a frame from another connection nonce to be rejected")
	}
	got, err := OpenBytes(key, aad, packet, 1024)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(plaintext) {
		t.Fatalf("plaintext = %q", got)
	}
}

func TestEnvelopeAADRejectsSwappedBodies(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	plaintext := []byte(`{"content":"secret"}`)
	packet, err := SealBytes(key, RequestEnvelopeAAD("POST", "/api/file", "nonce-a"), plaintext)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenBytes(key, RequestEnvelopeAAD("POST", "/api/file", "nonce-b"), packet, 1024); err == nil {
		t.Fatal("expected a different request context to reject the packet")
	}
	got, err := OpenBytes(key, RequestEnvelopeAAD("POST", "/api/file", "nonce-a"), packet, 1024)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(plaintext) {
		t.Fatalf("plaintext = %q", got)
	}
}
