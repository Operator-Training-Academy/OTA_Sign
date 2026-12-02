package app

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const maxCommanderSignatureSize = 1024 * 1024

type signatureCipher struct{ key []byte }

type commanderSignatureEnrollment struct {
	Filename    string    `json:"filename"`
	ContentType string    `json:"content_type"`
	SizeBytes   int       `json:"size_bytes"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func newSignatureCipher(encoded string) (*signatureCipher, error) {
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return nil, fmt.Errorf("decode COMMANDER_SIGNATURE_ENCRYPTION_KEY: %w", err)
	}
	if len(key) != 32 {
		return nil, errors.New("COMMANDER_SIGNATURE_ENCRYPTION_KEY must be a base64-encoded 32-byte key")
	}
	return &signatureCipher{key: key}, nil
}

func (c *signatureCipher) encrypt(plain []byte, userID string) ([]byte, []byte, error) {
	block, err := aes.NewCipher(c.key)
	if err != nil {
		return nil, nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, nil, err
	}
	return gcm.Seal(nil, nonce, plain, []byte(userID)), nonce, nil
}

func (c *signatureCipher) decrypt(ciphertext, nonce []byte, userID string) ([]byte, error) {
	block, err := aes.NewCipher(c.key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return gcm.Open(nil, nonce, ciphertext, []byte(userID))
}

func (s *Store) CommanderSignatureEnrollment(ctx context.Context, userID string) (commanderSignatureEnrollment, bool, error) {
	var result commanderSignatureEnrollment
	err := s.db.QueryRowContext(ctx, `SELECT filename, content_type, size_bytes, updated_at FROM commander_signature_enrollments WHERE user_id = $1::uuid`, userID).Scan(&result.Filename, &result.ContentType, &result.SizeBytes, &result.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return commanderSignatureEnrollment{}, false, nil
	}
	return result, err == nil, err
}

func (s *Store) SaveCommanderSignature(ctx context.Context, userID string, encrypted, nonce []byte, filename, contentType string, size int) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO commander_signature_enrollments (user_id, encrypted_data, nonce, filename, content_type, size_bytes)
		VALUES ($1::uuid, $2, $3, $4, $5, $6)
		ON CONFLICT (user_id) DO UPDATE SET encrypted_data = EXCLUDED.encrypted_data, nonce = EXCLUDED.nonce, filename = EXCLUDED.filename, content_type = EXCLUDED.content_type, size_bytes = EXCLUDED.size_bytes, updated_at = now()
	`, userID, encrypted, nonce, filename, contentType, size)
	return err
}

func (s *Store) EncryptedCommanderSignature(ctx context.Context, userID string) ([]byte, []byte, bool, error) {
	var encrypted, nonce []byte
	err := s.db.QueryRowContext(ctx, `SELECT encrypted_data, nonce FROM commander_signature_enrollments WHERE user_id = $1::uuid`, userID).Scan(&encrypted, &nonce)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, false, nil
	}
	return encrypted, nonce, err == nil, err
}

func (s *Store) DeleteCommanderSignature(ctx context.Context, userID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM commander_signature_enrollments WHERE user_id = $1::uuid`, userID)
	return err
}

func (s *Server) requireCommander(w http.ResponseWriter, user User) bool {
	if hasAny(user.Capabilities, "signascommander") {
		return true
	}
	writeJSON(w, http.StatusForbidden, map[string]string{"error": "commander access is required"})
	return false
}

func (s *Server) handleCommanderSignature(w http.ResponseWriter, r *http.Request, user User) {
	if !s.requireCommander(w, user) {
		return
	}
	enrollment, ok, err := s.store.CommanderSignatureEnrollment(r.Context(), user.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not load signature enrollment"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"enrolled": ok, "enrollment": enrollment})
}

func (s *Server) handleCommanderSignatureUpload(w http.ResponseWriter, r *http.Request, user User) {
	if !s.requireCommander(w, user) {
		return
	}
	if s.signatures == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "signature enrollment is not configured"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxCommanderSignatureSize+4096)
	if err := r.ParseMultipartForm(maxCommanderSignatureSize + 4096); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "signature image must be smaller than 1 MiB"})
		return
	}
	if r.FormValue("consent") != "true" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "signature enrollment consent is required"})
		return
	}
	file, header, err := r.FormFile("signature")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "signature image is required"})
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxCommanderSignatureSize+1))
	if err != nil || len(data) == 0 || len(data) > maxCommanderSignatureSize {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "signature image must be smaller than 1 MiB"})
		return
	}
	contentType := http.DetectContentType(data)
	if contentType != "image/png" && contentType != "image/jpeg" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "signature must be a PNG or JPEG image"})
		return
	}
	encrypted, nonce, err := s.signatures.encrypt(data, user.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not secure signature"})
		return
	}
	if err := s.store.SaveCommanderSignature(r.Context(), user.ID, encrypted, nonce, header.Filename, contentType, len(data)); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not save signature"})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]bool{"enrolled": true})
}

func (s *Server) handleCommanderSignatureDelete(w http.ResponseWriter, r *http.Request, user User) {
	if !s.requireCommander(w, user) {
		return
	}
	if err := s.store.DeleteCommanderSignature(r.Context(), user.ID); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not delete signature"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) commanderSignature(ctx context.Context, user User) ([]byte, bool, error) {
	if s.signatures == nil {
		return nil, false, nil
	}
	encrypted, nonce, ok, err := s.store.EncryptedCommanderSignature(ctx, user.ID)
	if err != nil || !ok {
		return nil, ok, err
	}
	plain, err := s.signatures.decrypt(encrypted, nonce, user.ID)
	return plain, err == nil, err
}
