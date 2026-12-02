package app

import (
	"encoding/base64"
	"testing"
)

func TestSignatureCipherRoundTrip(t *testing.T) {
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	cipher, err := newSignatureCipher(base64.StdEncoding.EncodeToString(key))
	if err != nil {
		t.Fatal(err)
	}
	ciphertext, nonce, err := cipher.encrypt([]byte("signature"), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	plain, err := cipher.decrypt(ciphertext, nonce, "user-1")
	if err != nil || string(plain) != "signature" {
		t.Fatalf("decrypt result=%q err=%v", plain, err)
	}
	if _, err := cipher.decrypt(ciphertext, nonce, "other-user"); err == nil {
		t.Fatal("expected user-bound ciphertext decryption to fail")
	}
}
