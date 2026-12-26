package app

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
)

func randomID() (string, error) {
	buf, err := randomIDBytes()
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func randomIDBytes() ([]byte, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return nil, err
	}
	return buf, nil
}

func decodeJSON(w http.ResponseWriter, r *http.Request, limit int64, dest any) error {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dest); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("unexpected trailing json")
	}
	return nil
}

func sameOrigin(candidate *url.URL, allowedRaw string) bool {
	allowed, err := url.Parse(allowedRaw)
	if err != nil || candidate == nil || allowed.Scheme == "" || allowed.Host == "" {
		return false
	}
	return strings.EqualFold(candidate.Scheme, allowed.Scheme) && strings.EqualFold(candidate.Host, allowed.Host)
}

func validateServiceURL(raw string, allowPrivateHTTP bool) error {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.User != nil {
		return errors.New("invalid service url")
	}
	if parsed.Scheme == "https" {
		return nil
	}
	if allowPrivateHTTP && privateOrLocalHost(parsed.Hostname()) {
		return nil
	}
	return errors.New("https is required")
}

func privateOrLocalHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "localhost" || host == "host.docker.internal" || !strings.Contains(host, ".") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast())
}

func catalogScopeForFolder(folderID string, coreFolderID string, localFolderID string) string {
	folderID = strings.TrimSpace(folderID)
	if folderID == "" {
		return "unmanaged"
	}
	if coreFolderID != "" && folderID == strings.TrimSpace(coreFolderID) {
		return "core"
	}
	if localFolderID != "" && folderID == strings.TrimSpace(localFolderID) {
		return "local"
	}
	return "unmanaged"
}

func csrfToken(key []byte, sessionID string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(sessionID))
	return hex.EncodeToString(mac.Sum(nil))
}

func validCSRFToken(key []byte, sessionID string, supplied string) bool {
	expected := csrfToken(key, sessionID)
	return hmac.Equal([]byte(expected), []byte(strings.ToLower(strings.TrimSpace(supplied))))
}
