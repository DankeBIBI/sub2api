package handler

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"sync"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"

	"github.com/gin-gonic/gin"
)

var (
	rsaKeyOnce sync.Once
	rsaPrivKey *rsa.PrivateKey
	rsaPubPEM  string
)

func ensureRSAKey() {
	rsaKeyOnce.Do(func() {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			return
		}
		rsaPrivKey = key

		pubDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
		if err != nil {
			return
		}
		rsaPubPEM = string(pem.EncodeToMemory(&pem.Block{
			Type:  "PUBLIC KEY",
			Bytes: pubDER,
		}))
	})
}

// GetRSAPublicKey returns the RSA public key used for password encryption.
// GET /api/v1/auth/rsa-public-key
func (h *AuthHandler) GetRSAPublicKey(c *gin.Context) {
	ensureRSAKey()
	if rsaPubPEM == "" {
		response.InternalError(c, "RSA key unavailable")
		return
	}

	response.Success(c, gin.H{
		"public_key": rsaPubPEM,
		"algorithm":  "RSA-OAEP-SHA256",
	})
}

// decryptPassword decrypts a base64-encoded RSA-OAEP ciphertext.
// Returns (plaintext, true) when the input is encrypted, or ("", false) when plaintext is used.
func decryptPassword(encrypted string) (string, bool) {
	if encrypted == "" {
		return "", false
	}

	ensureRSAKey()
	if rsaPrivKey == nil {
		return "", false
	}

	ciphertext, err := base64.StdEncoding.DecodeString(encrypted)
	if err != nil {
		return "", false
	}

	plaintext, err := rsa.DecryptOAEP(sha256.New(), rand.Reader, rsaPrivKey, ciphertext, nil)
	if err != nil {
		return "", false
	}

	return string(plaintext), true
}
