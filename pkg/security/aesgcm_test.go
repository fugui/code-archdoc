package security

import (
	"crypto/rand"
	"encoding/base64"
	"testing"
)

func TestDeriveAES256Key(t *testing.T) {
	// 1. base64 编码的恰好 32 字节密钥应直接还原
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	b64 := base64.StdEncoding.EncodeToString(raw)
	got := DeriveAES256Key(b64)
	if len(got) != 32 {
		t.Fatalf("expected 32 bytes, got %d", len(got))
	}
	for i := range raw {
		if got[i] != raw[i] {
			t.Fatalf("byte mismatch at %d", i)
		}
	}

	// 2. 任意文本密钥应确定性派生 32 字节
	k1 := DeriveAES256Key("my-secret-passphrase")
	k2 := DeriveAES256Key("  my-secret-passphrase  ")
	k3 := DeriveAES256Key("other-passphrase")
	if len(k1) != 32 || string(k1) != string(k2) {
		t.Fatal("derived keys should be deterministic and 32 bytes")
	}
	if string(k1) == string(k3) {
		t.Fatal("different secrets must derive different keys")
	}
}

func TestEncryptDecryptAESGCMRoundTripAndTamper(t *testing.T) {
	key := DeriveAES256Key("unit-test-encryption-secret")
	for _, plain := range []string{"", "glpat-abc123456789", "中文令牌测试-Token!@#"} {
		enc, err := EncryptAESGCM(plain, key)
		if err != nil {
			t.Fatalf("EncryptAESGCM failed for %q: %v", plain, err)
		}
		if plain != "" && enc == plain {
			t.Fatalf("ciphertext must not equal plaintext")
		}
		dec, err := DecryptAESGCM(enc, key)
		if err != nil {
			t.Fatalf("DecryptAESGCM failed for %q: %v", plain, err)
		}
		if dec != plain {
			t.Fatalf("roundtrip mismatch: want %q got %q", plain, dec)
		}
	}

	// 错误密钥解密失败
	enc, err := EncryptAESGCM("secret-token-value", key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecryptAESGCM(enc, DeriveAES256Key("wrong-secret")); err == nil {
		t.Fatal("expected error with wrong key")
	}

	// 篡改密文解密失败
	raw, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)-1] ^= 0xff
	tampered := base64.StdEncoding.EncodeToString(raw)
	if _, err := DecryptAESGCM(tampered, key); err == nil {
		t.Fatal("expected error with tampered ciphertext")
	}

	// 非法长度密钥拒绝
	if _, err := EncryptAESGCM("x", []byte("short")); err == nil {
		t.Fatal("expected error for short key on encrypt")
	}
	if _, err := DecryptAESGCM(enc, []byte("short")); err == nil {
		t.Fatal("expected error for short key on decrypt")
	}
	// 截断密文拒绝
	if _, err := DecryptAESGCM(base64.StdEncoding.EncodeToString([]byte("tiny")), key); err == nil {
		t.Fatal("expected error for truncated ciphertext")
	}
}
