package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
)

const (
	SignatureHeader = "X-Hub-Signature-256"
	EventHeader     = "X-GitHub-Event"
	DeliveryHeader  = "X-GitHub-Delivery"
)

var (
	ErrEmptySecret            = errors.New("webhook secret is empty")
	ErrMissingSignature       = errors.New("missing webhook signature header")
	ErrInvalidSignatureFormat = errors.New("invalid webhook signature format")
	ErrSignatureMismatch      = errors.New("webhook signature mismatch")
)

func VerifySignature(payload []byte, signatureHeader string, secret []byte) error {
	if len(secret) == 0 {
		return ErrEmptySecret
	}
	trimmed := strings.TrimSpace(signatureHeader)
	if trimmed == "" {
		return ErrMissingSignature
	}
	hexDigest, ok := strings.CutPrefix(trimmed, "sha256=")
	if !ok {
		return ErrInvalidSignatureFormat
	}
	gotMAC, err := hex.DecodeString(hexDigest)
	if err != nil || len(gotMAC) != sha256.Size {
		return ErrInvalidSignatureFormat
	}

	mac := hmac.New(sha256.New, secret)
	mac.Write(payload)
	wantMAC := mac.Sum(nil)

	if !hmac.Equal(gotMAC, wantMAC) {
		return ErrSignatureMismatch
	}
	return nil
}

func Header(headers map[string]string, name string) string {
	if val, ok := headers[name]; ok {
		return val
	}
	for k, val := range headers {
		if strings.EqualFold(k, name) {
			return val
		}
	}
	return ""
}
