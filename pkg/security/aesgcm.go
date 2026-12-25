package security

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
)

const aesGCMKeyDomainPrefix = "archdoc-git-auth-v1:"

// DeriveAES256Key 从配置密钥派生 32 字节 AES-256 密钥：
// - 若 secret 为合法 base64 且解码长度恰好为 32 字节，直接使用解码字节；
// - 否则使用域分离 SHA-256 摘要派生固定 32 字节密钥。
func DeriveAES256Key(secret string) []byte {
	trimmed := strings.TrimSpace(secret)
	if decoded, err := base64.StdEncoding.DecodeString(trimmed); err == nil && len(decoded) == 32 {
		return decoded
	}
	sum := sha256.Sum256([]byte(aesGCMKeyDomainPrefix + trimmed))
	return sum[:]
}

// EncryptAESGCM 使用 32 字节密钥和随机 12 字节 nonce 对明文执行 AES-256-GCM 加密，
// 返回 base64(nonce || ciphertext)。
func EncryptAESGCM(plaintext string, key []byte) (string, error) {
	if len(key) != 32 {
		return "", fmt.Errorf("AES-256-GCM 密钥长度必须为 32 字节，实际为 %d", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", fmt.Errorf("创建 AES cipher 失败: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("创建 GCM 失败: %w", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("生成随机 nonce 失败: %w", err)
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plaintext), nil)
	return base64.StdEncoding.EncodeToString(sealed), nil
}

// DecryptAESGCM 解密 EncryptAESGCM 生成的密文；密文损坏、被篡改或密钥不匹配时返回错误。
func DecryptAESGCM(encrypted string, key []byte) (string, error) {
	if len(key) != 32 {
		return "", fmt.Errorf("AES-256-GCM 密钥长度必须为 32 字节，实际为 %d", len(key))
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encrypted))
	if err != nil {
		return "", fmt.Errorf("密文 base64 解码失败: %w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", fmt.Errorf("创建 AES cipher 失败: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("创建 GCM 失败: %w", err)
	}
	nonceSize := gcm.NonceSize()
	if len(raw) < nonceSize+gcm.Overhead() {
		return "", errors.New("密文长度非法或已被截断")
	}
	plain, err := gcm.Open(nil, raw[:nonceSize], raw[nonceSize:], nil)
	if err != nil {
		return "", errors.New("密文解密失败：密钥不匹配或内容已被篡改")
	}
	return string(plain), nil
}
