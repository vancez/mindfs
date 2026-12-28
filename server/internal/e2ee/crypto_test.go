package e2ee

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

func TestProtocolProofsBindVersion(t *testing.T) {
	const secret = "secret"
	openV3 := BuildOpenProof(secret, "node", "client-pk", "client-nonce", ProtocolVersion)
	if other := BuildOpenProof(secret, "node", "client-pk", "client-nonce", ProtocolVersion+1); other == openV3 {
		t.Fatal("open proof must change with the requested protocol version")
	}
	acceptV3 := BuildAcceptProof(secret, "node", "client-pk", "node-pk", "client-nonce", "server-nonce", ProtocolVersion)
	if other := BuildAcceptProof(secret, "node", "client-pk", "node-pk", "client-nonce", "server-nonce", ProtocolVersion+1); other == acceptV3 {
		t.Fatal("accept proof must change with the protocol version")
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

func TestSealAndOpenBytesRawAndCompressed(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	aad := RequestEnvelopeAAD("POST", "/api/file", "nonce-1")

	t.Run("empty", func(t *testing.T) {
		pkt, err := SealBytes(key, aad, nil)
		if err != nil {
			t.Fatal(err)
		}
		if pkt[0] != PacketVersion {
			t.Fatalf("version = 0x%02x, want 0x%02x", pkt[0], PacketVersion)
		}
		got, err := OpenBytes(key, aad, pkt, 1024)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 0 {
			t.Fatalf("got %d bytes, want 0", len(got))
		}
	})

	t.Run("small_uncompressed", func(t *testing.T) {
		plain := []byte(`{"ok":true,"name":"mindfs"}`)
		pkt, err := SealBytes(key, aad, plain)
		if err != nil {
			t.Fatal(err)
		}
		if len(pkt) != packetHeaderSize+1+len(plain)+packetTagSize {
			t.Fatalf("packet length = %d, want uncompressed length %d", len(pkt), packetHeaderSize+1+len(plain)+packetTagSize)
		}
		got, err := OpenBytes(key, aad, pkt, 1024)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, plain) {
			t.Fatalf("got %q, want %q", got, plain)
		}
	})

	t.Run("large_compressible", func(t *testing.T) {
		plain := bytes.Repeat([]byte(`{"path":"server/internal/api/http.go","status":"modified","lines":128}`), 200)
		pkt, err := SealBytes(key, aad, plain)
		if err != nil {
			t.Fatal(err)
		}
		if len(pkt) >= len(plain)/4 {
			t.Fatalf("expected strong compression: packet=%d plain=%d", len(pkt), len(plain))
		}
		got, err := OpenBytes(key, aad, pkt, len(plain))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, plain) {
			t.Fatal("decompressed payload mismatch")
		}
		if _, err := OpenBytes(key, aad, pkt, len(plain)-1); !errors.Is(err, ErrPlaintextTooLarge) {
			t.Fatalf("oversized plaintext err = %v, want ErrPlaintextTooLarge", err)
		}
	})

	t.Run("incompressible_random_falls_back_to_raw", func(t *testing.T) {
		plain := make([]byte, 4096)
		if _, err := rand.Read(plain); err != nil {
			t.Fatal(err)
		}
		pkt, err := SealBytes(key, aad, plain)
		if err != nil {
			t.Fatal(err)
		}
		if len(pkt) != packetHeaderSize+1+len(plain)+packetTagSize {
			t.Fatalf("random payload should stay raw: packet=%d want=%d", len(pkt), packetHeaderSize+1+len(plain)+packetTagSize)
		}
		got, err := OpenBytes(key, aad, pkt, len(plain))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, plain) {
			t.Fatal("random payload mismatch")
		}
	})

	t.Run("rejects_tampering_and_bad_version", func(t *testing.T) {
		plain := bytes.Repeat([]byte("secret payload "), 64)
		pkt, err := SealBytes(key, aad, plain)
		if err != nil {
			t.Fatal(err)
		}

		badVer := append([]byte(nil), pkt...)
		badVer[0] = 0x99
		if _, err := OpenBytes(key, aad, badVer, 65536); !errors.Is(err, ErrPacketInvalid) {
			t.Fatalf("bad version err = %v, want ErrPacketInvalid", err)
		}

		tampered := append([]byte(nil), pkt...)
		tampered[len(tampered)-1] ^= 0xff
		if _, err := OpenBytes(key, aad, tampered, 65536); !errors.Is(err, ErrPacketInvalid) {
			t.Fatalf("tampered err = %v, want ErrPacketInvalid", err)
		}

		if _, err := OpenBytes(key, RequestEnvelopeAAD("POST", "/api/file", "other"), pkt, 65536); !errors.Is(err, ErrPacketInvalid) {
			t.Fatalf("wrong AAD err = %v, want ErrPacketInvalid", err)
		}
	})
}

func TestOpenBytesDecryptsWebCompressedFixture(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	aad := ResponseEnvelopeAAD("GET", "/api/tree", "MDEyMzQ1Njc4OWFiY2RlZg")
	fixture, err := base64.StdEncoding.DecodeString("AXCNOSbx0VFsnxJQjaZbSWQo2VQjVEeub+H8bAu/XJ81YrGpC3LpNeUD4WqV7HTNKyXYU3g6zRPbj+quxNSuv8j+04yxDdba7yJzPp2W4DBwpBQXfA==")
	if err != nil {
		t.Fatal(err)
	}
	got, err := OpenBytes(key, aad, fixture, 4096)
	if err != nil {
		t.Fatalf("OpenBytes(web fixture): %v", err)
	}
	want := strings.Repeat("cross-language compressed fixture! ", 20)
	if string(got) != want {
		t.Fatalf("plaintext = %q, want %q", got, want)
	}
}
