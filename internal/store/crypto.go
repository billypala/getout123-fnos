package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// token 落盘用 AES-GCM 加密，密钥由机器标识派生。
// 拷走 token.bin 到另一台机器解不开，前端也永远拿不到明文。

const keySalt = "getout123|v1|"

// machineID 取机器标识：Linux 用 /etc/machine-id，Windows 用主机名。
func machineID() string {
	if runtime.GOOS != "windows" {
		for _, p := range []string{"/etc/machine-id", "/var/lib/dbus/machine-id"} {
			if b, err := os.ReadFile(p); err == nil {
				if s := strings.TrimSpace(string(b)); s != "" {
					return s
				}
			}
		}
	}
	if h, err := os.Hostname(); err == nil && h != "" {
		return h
	}
	return "getout123-fallback"
}

// deriveKey 由机器标识派生 32 字节密钥。
func deriveKey() []byte {
	sum := sha256.Sum256([]byte(keySalt + machineID()))
	return sum[:]
}

// encrypt 返回 nonce||ciphertext。
func encrypt(plain string) ([]byte, error) {
	block, err := aes.NewCipher(deriveKey())
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return gcm.Seal(nonce, nonce, []byte(plain), nil), nil
}

// decrypt 解开 nonce||ciphertext。机器变了或文件被换过会失败。
func decrypt(blob []byte) (string, error) {
	block, err := aes.NewCipher(deriveKey())
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(blob) < gcm.NonceSize()+gcm.Overhead() {
		return "", errors.New("token 密文长度不对")
	}
	nonce, ct := blob[:gcm.NonceSize()], blob[gcm.NonceSize():]
	out, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		return "", fmt.Errorf("token 解密失败（可能换过机器）：%w", err)
	}
	return string(out), nil
}

func (s *Store) tokenPath() string { return filepath.Join(s.dir, "token.bin") }

// readTokenFromDisk 读并解密 token，失败返回空串。
func (s *Store) readTokenFromDisk() string {
	blob, err := os.ReadFile(s.tokenPath())
	if err != nil || len(blob) == 0 {
		return ""
	}
	tok, err := decrypt(blob)
	if err != nil {
		return ""
	}
	return tok
}

// MaskToken 生成给前端看的掩码，例如 eyJhbGci...****。
func MaskToken(tok string) string {
	if tok == "" {
		return ""
	}
	n := 8
	if len(tok) < n {
		n = len(tok)
	}
	return tok[:n] + "...****"
}
