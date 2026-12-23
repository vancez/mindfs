package e2ee

import "testing"

func TestWSFrameProtocolProofsBindVersion(t *testing.T) {
	const secret = "secret"
	legacyOpen := BuildOpenProof(secret, "node", "client-pk", "client-nonce")
	v2Open := BuildOpenProofV2(secret, "node", "client-pk", "client-nonce", WSFrameProtocolVersionV2)
	if legacyOpen == v2Open {
		t.Fatal("v2 open proof must differ from the legacy proof")
	}
	if other := BuildOpenProofV2(secret, "node", "client-pk", "client-nonce", 3); other == v2Open {
		t.Fatal("open proof must change with the requested protocol version")
	}
	legacyAccept := BuildAcceptProof(secret, "node", "client-pk", "node-pk", "client-nonce", "server-nonce")
	v2Accept := BuildAcceptProofV2(secret, "node", "client-pk", "node-pk", "client-nonce", "server-nonce", WSFrameProtocolVersionV2)
	if legacyAccept == v2Accept {
		t.Fatal("v2 accept proof must differ from the legacy proof")
	}
	if other := BuildAcceptProofV2(secret, "node", "client-pk", "node-pk", "client-nonce", "server-nonce", 3); other == v2Accept {
		t.Fatal("accept proof must change with the negotiated protocol version")
	}
}

func TestBuildRequestProofGoldenVector(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	got := BuildRequestProof(
		key,
		"GET",
		"/api/file?path=a.txt&raw=1&root=r",
		"2026-01-01T00:00:00Z",
		"MDEyMzQ1Njc4OWFiY2RlZg",
		"test-client",
	)
	want := "l3lM8gycLcCFW1t3jusJVhq26goHGVmXOS4uahoAcGg="
	if got != want {
		t.Fatalf("proof = %q, want %q", got, want)
	}
	if other := BuildRequestProof(
		key,
		"GET",
		"/api/file?path=a.txt&raw=1&root=r",
		"2026-01-01T00:00:00Z",
		"AAAAAAAAAAAAAAAAAAAAAA",
		"test-client",
	); other == got {
		t.Fatal("changing the nonce must change the proof")
	}
}
