package app

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type Server struct {
	cfg           Config
	store         *Store
	docuseal      *DocuSealClient
	notifications *NotificationClient
	keycloak      *KeycloakClient
	signatures    *signatureCipher
	csrfKey       []byte
}

func NewServer(cfg Config) (*Server, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	store, err := NewStore(context.Background(), cfg)
	if err != nil {
		return nil, err
	}

	csrfKey, err := randomIDBytes()
	if err != nil {
		store.Close()
		return nil, err
	}
	server := &Server{
		cfg:           cfg,
		store:         store,
		docuseal:      NewDocuSealClient(cfg),
		notifications: NewNotificationClient(cfg),
		csrfKey:       csrfKey,
	}
	if cfg.CommanderSignatureEncryptionKey != "" {
		signatures, err := newSignatureCipher(cfg.CommanderSignatureEncryptionKey)
		if err != nil {
			store.Close()
			return nil, err
		}
		server.signatures = signatures
	}
	if cfg.AuthProvider == "keycloak" {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		keycloak, err := NewKeycloakClient(ctx, cfg)
		if err != nil {
			store.Close()
			return nil, err
		}
		server.keycloak = keycloak
	}

	return server, nil
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /readyz", s.handleReady)
	mux.HandleFunc("GET /healthz/full", s.handleFullHealth)
	mux.HandleFunc("GET /launch", s.handleLaunch)
	mux.HandleFunc("GET /auth/login", s.handleLogin)
	mux.HandleFunc("GET /auth/keycloak/callback", s.handleKeycloakCallback)
	mux.HandleFunc("POST /auth/logout", s.handleLogout)
	mux.HandleFunc("POST /webhooks/docuseal", s.handleDocuSealWebhook)
	mux.HandleFunc("GET /api/me", s.withAuth(s.handleMe))
	mux.HandleFunc("GET /api/templates", s.withAuth(s.handleTemplates))
	mux.HandleFunc("GET /api/unit/local-templates", s.withAuth(s.handleLocalTemplates))
	mux.HandleFunc("POST /api/unit/local-templates", s.withAuth(s.handleEnableLocalTemplate))
	mux.HandleFunc("DELETE /api/unit/local-templates/{id}", s.withAuth(s.handleRemoveLocalTemplate))
	mux.HandleFunc("POST /api/configure/template-rules", s.withAuth(s.handleLockTemplateRequirement))
	mux.HandleFunc("POST /api/submissions", s.withAuth(s.handleCreateSubmission))
	mux.HandleFunc("POST /api/submissions/{id}/commander-sign", s.withAuth(s.handleCommanderSign))
	mux.HandleFunc("GET /api/me/commander-signature", s.withAuth(s.handleCommanderSignature))
	mux.HandleFunc("POST /api/me/commander-signature", s.withAuth(s.handleCommanderSignatureUpload))
	mux.HandleFunc("DELETE /api/me/commander-signature", s.withAuth(s.handleCommanderSignatureDelete))
	mux.HandleFunc("GET /api/submissions/{id}/download", s.withAuth(s.handleDownloadSubmission))
	mux.HandleFunc("GET /api/submissions/{id}/view", s.withAuth(s.handleViewSubmission))
	mux.HandleFunc("DELETE /api/submissions/{id}", s.withAuth(s.handleDeleteSubmission))
	mux.HandleFunc("GET /api/my/submissions", s.withAuth(s.handleMySubmissions))
	mux.HandleFunc("GET /api/unit/submissions", s.withAuth(s.handleUnitSubmissions))
	mux.HandleFunc("GET /api/unit/soldiers/{id}/download", s.withAuth(s.handleDownloadSoldierSubmissions))

	return s.withHTTPS(s.withCORS(s.withCSRF(mux)))
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()

	checks := map[string]string{"database": "ok"}
	if err := s.store.Check(ctx); err != nil {
		checks["database"] = "error"
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"status": "error",
			"checks": checks,
		})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"checks": checks,
	})
}

func (s *Server) handleFullHealth(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()

	statusCode := http.StatusOK
	checks := map[string]string{
		"database": "ok",
		"docuseal": "ok",
	}

	if err := s.store.Check(ctx); err != nil {
		checks["database"] = "error"
		statusCode = http.StatusServiceUnavailable
	}

	if err := s.docuseal.Check(ctx); err != nil {
		if errors.Is(err, ErrDocuSealNotConfigured) {
			checks["docuseal"] = "not_configured"
		} else {
			checks["docuseal"] = "error"
			statusCode = http.StatusServiceUnavailable
		}
	}

	status := "ok"
	if statusCode != http.StatusOK {
		status = "error"
	}

	writeJSON(w, statusCode, map[string]any{
		"status": status,
		"checks": checks,
	})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if s.cfg.AuthProvider == "moodle" {
		http.Redirect(w, r, s.cfg.MoodleLoginURL, http.StatusFound)
		return
	}
	url, err := s.keycloak.authorizationURL(w)
	if err != nil {
		log.Printf("create Keycloak authorization request failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not start login"})
		return
	}
	http.Redirect(w, r, url, http.StatusFound)
}

func (s *Server) handleLaunch(w http.ResponseWriter, r *http.Request) {
	if s.cfg.AuthProvider != "moodle" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "disabled"})
		return
	}

	claims, err := VerifyLaunchToken(r.URL.Query().Get("token"), s.cfg.MoodleLaunchSigningSecret, time.Now().UTC())
	if err != nil {
		log.Printf("Moodle launch rejected: %v", err)
		http.Redirect(w, r, s.cfg.MoodleLoginURL, http.StatusFound)
		return
	}
	if claims.MoodleUserID == "" || claims.FullName == "" || claims.Email == "" || claims.UIC == "" || !hasAny(claims.Capabilities, "viewown") {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Moodle launch is missing required OTA Sign access"})
		return
	}

	user := User{
		ID:             "moodle-" + claims.MoodleUserID,
		IdentityUserID: "moodle-" + claims.MoodleUserID,
		FullName:       formattedMilitaryName(claims),
		FirstName:      claims.FirstName,
		LastName:       claims.LastName,
		MiddleInitial:  claims.MiddleInitial,
		Email:          claims.Email,
		ArmyEmail:      validArmyEmail(claims.ArmyEmail),
		DoDID:          claims.DoDID,
		Rank:           claims.Rank,
		UIC:            claims.UIC,
		Roles:          claims.Roles,
		Capabilities:   claims.Capabilities,
	}
	s.enrichPayGradeFromRank(r.Context(), &user)

	sessionID, err := randomID()
	if err != nil {
		log.Printf("create session id failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not start session"})
		return
	}
	if err := s.store.SaveSession(r.Context(), sessionID, user, time.Now().UTC().Add(s.cfg.SessionMaxAge)); err != nil {
		log.Printf("save Moodle launch session failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not start session"})
		return
	}
	s.setSessionCookie(w, sessionID)
	http.Redirect(w, r, s.cfg.FrontendURL+"/dashboard", http.StatusFound)
}

func (s *Server) handleKeycloakCallback(w http.ResponseWriter, r *http.Request) {
	if s.cfg.AuthProvider != "keycloak" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "disabled"})
		return
	}
	defer s.keycloak.clearState(w)
	if providerError := strings.TrimSpace(r.URL.Query().Get("error")); providerError != "" {
		log.Printf("Keycloak login rejected: %s", providerError)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Keycloak login was not completed"})
		return
	}

	user, err := s.keycloak.exchange(r)
	if err != nil {
		log.Printf("Keycloak login rejected: %v", err)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Keycloak identity could not be verified"})
		return
	}
	s.enrichPayGradeFromRank(r.Context(), &user)

	sessionID, err := randomID()
	if err != nil {
		log.Printf("create session id failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not start session"})
		return
	}
	if err := s.store.SaveSession(r.Context(), sessionID, user, time.Now().UTC().Add(s.cfg.SessionMaxAge)); err != nil {
		log.Printf("save Keycloak session failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not start session"})
		return
	}
	s.setSessionCookie(w, sessionID)
	http.Redirect(w, r, s.cfg.FrontendURL+"/dashboard", http.StatusFound)
}

func formattedMilitaryName(claims LaunchClaims) string {
	last := strings.TrimSpace(claims.LastName)
	first := strings.TrimSpace(claims.FirstName)
	mi := strings.Trim(strings.TrimSpace(claims.MiddleInitial), ".")
	if last != "" && first != "" {
		name := last + ", " + first
		if mi != "" {
			name += " " + strings.ToUpper(mi[:1]) + "."
		}
		return name
	}
	return strings.TrimSpace(claims.FullName)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(s.cfg.SessionCookieName); err == nil {
		if err := s.store.DeleteSession(r.Context(), cookie.Value); err != nil {
			log.Printf("delete session failed: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not sign out"})
			return
		}
	}
	http.SetCookie(w, &http.Cookie{
		Name:     s.cfg.SessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   s.cfg.SessionCookieSecure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
	writeJSON(w, http.StatusOK, map[string]string{"status": "signed out"})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request, user User) {
	writeJSON(w, http.StatusOK, user)
}

func (s *Server) handleLocalTemplates(w http.ResponseWriter, r *http.Request, user User) {
	if !hasAny(user.Capabilities, "viewunit", "configure") {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "not authorized to manage unit templates"})
		return
	}
	templates, err := s.store.LocalTemplatesForUnit(r.Context(), user.UIC, r.URL.Query().Get("search"))
	if err != nil {
		log.Printf("load local templates failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not load local templates"})
		return
	}
	writeJSON(w, http.StatusOK, templates)
}

func (s *Server) handleEnableLocalTemplate(w http.ResponseWriter, r *http.Request, user User) {
	if !hasAny(user.Capabilities, "viewunit") {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "not authorized to manage unit templates"})
		return
	}
	var input struct {
		TemplateID string `json:"template_id"`
	}
	if err := decodeJSON(w, r, 4<<10, &input); err != nil || strings.TrimSpace(input.TemplateID) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "template_id is required"})
		return
	}
	if err := s.store.EnableLocalTemplate(r.Context(), user.UIC, input.TemplateID); err != nil {
		if errors.Is(err, errTemplateNotAssignable) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "local template not found"})
			return
		}
		log.Printf("enable local template failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not enable local template"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "enabled"})
}

func (s *Server) handleRemoveLocalTemplate(w http.ResponseWriter, r *http.Request, user User) {
	if !hasAny(user.Capabilities, "viewunit") {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "not authorized to manage unit templates"})
		return
	}
	if err := s.store.RemoveLocalTemplate(r.Context(), user.UIC, r.PathValue("id")); err != nil {
		if errors.Is(err, errTemplateLocked) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "required template cannot be removed"})
			return
		}
		log.Printf("remove local template failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not remove local template"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "removed"})
}

func (s *Server) handleLockTemplateRequirement(w http.ResponseWriter, r *http.Request, user User) {
	if !hasAny(user.Capabilities, "configure") {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "not authorized to configure template requirements"})
		return
	}
	var input struct {
		TemplateID string `json:"template_id"`
		UIC        string `json:"uic"`
		Country    string `json:"country"`
	}
	if err := decodeJSON(w, r, 8<<10, &input); err != nil || strings.TrimSpace(input.TemplateID) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "template_id is required"})
		return
	}
	if err := s.store.LockTemplateRequirement(r.Context(), input.TemplateID, input.UIC, input.Country); err != nil {
		if errors.Is(err, errInvalidRequirementScope) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if errors.Is(err, errTemplateNotAssignable) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "local template not found"})
			return
		}
		log.Printf("lock template requirement failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not lock template requirement"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "locked"})
}

func (s *Server) handleTemplates(w http.ResponseWriter, r *http.Request, user User) {
	s.syncDocuSealTemplates(r.Context())

	templates, err := s.store.MyTemplates(r.Context(), user)
	if err != nil {
		log.Printf("load templates failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not load templates"})
		return
	}

	writeJSON(w, http.StatusOK, templates)
}

func (s *Server) syncDocuSealTemplates(ctx context.Context) {
	docusealTemplates, err := s.docuseal.ListTemplates(ctx)
	if errors.Is(err, ErrDocuSealNotConfigured) {
		return
	}
	if err != nil {
		log.Printf("docuseal template sync failed: %v", err)
		return
	}
	for i := range docusealTemplates {
		docusealTemplates[i].CatalogScope = catalogScopeForFolder(docusealTemplates[i].FolderID, s.cfg.DocuSealCoreFolderID, s.cfg.DocuSealLocalFolderID)
	}
	if err := s.store.SyncDocuSealTemplates(ctx, docusealTemplates); err != nil {
		log.Printf("store docuseal template sync failed: %v", err)
	}
}

func (s *Server) handleMySubmissions(w http.ResponseWriter, r *http.Request, user User) {
	s.refreshPendingSubmissions(r.Context(), user)

	submissions, err := s.store.MySubmissions(r.Context(), user)
	if err != nil {
		log.Printf("load my submissions failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not load submissions"})
		return
	}

	writeJSON(w, http.StatusOK, submissions)
}

func (s *Server) handleCreateSubmission(w http.ResponseWriter, r *http.Request, user User) {
	var input struct {
		TemplateID string `json:"template_id"`
	}
	if err := decodeJSON(w, r, 8<<10, &input); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if input.TemplateID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "template_id is required"})
		return
	}

	template, ok, err := s.store.EligibleTemplateByID(r.Context(), user, input.TemplateID)
	if err != nil {
		log.Printf("load template failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not load template"})
		return
	}
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "template not found"})
		return
	}

	prefillUser := user
	s.enrichPayGradeFromRank(r.Context(), &prefillUser)

	docusealSubmitters := []DocuSealSubmitterRequest{
		{
			Role:       template.SoldierRoleName,
			Name:       prefillUser.FullName,
			Email:      user.Email,
			ExternalID: user.ID,
			Values:     docusealPrefillValues(prefillUser),
			Metadata: map[string]string{
				"otasign_user_id":     user.ID,
				"identity_user_id":    user.IdentityUserID,
				"uic":                 user.UIC,
				"otasign_template_id": template.ID,
				"otasign_signer_role": template.SoldierRoleName,
			},
		},
	}
	if template.RequiresCommanderSignature && template.CommanderRoleName != "" {
		pendingID, err := randomID()
		if err != nil {
			log.Printf("create commander placeholder id failed: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not start submission"})
			return
		}
		docusealSubmitters = append(docusealSubmitters, DocuSealSubmitterRequest{
			Role:       template.CommanderRoleName,
			Name:       "Pending Commander",
			Email:      "pending-commander+" + pendingID + "@example.invalid",
			ExternalID: "pending-commander:" + user.UIC + ":" + template.ID,
			Metadata: map[string]string{
				"uic":                 user.UIC,
				"otasign_template_id": template.ID,
				"otasign_signer_role": template.CommanderRoleName,
			},
		})
	}

	docusealResult, err := s.docuseal.CreateSubmission(r.Context(), DocuSealSubmissionRequest{
		TemplateID: template.DocuSealTemplateID,
		Submitters: docusealSubmitters,
	})
	if errors.Is(err, ErrDocuSealNotConfigured) {
		writeJSON(w, http.StatusFailedDependency, map[string]string{"error": "docuseal is not configured"})
		return
	}
	if err != nil {
		log.Printf("docuseal create submission failed: %v", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "could not create docuseal submission"})
		return
	}

	submission, err := s.store.CreateSubmission(r.Context(), user, template, docusealResult)
	if err != nil {
		log.Printf("store submission failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not store submission"})
		return
	}

	writeJSON(w, http.StatusCreated, submission)
}

func (s *Server) handleDownloadSubmission(w http.ResponseWriter, r *http.Request, user User) {
	s.handleSubmissionDocument(w, r, user, true)
}

func (s *Server) handleViewSubmission(w http.ResponseWriter, r *http.Request, user User) {
	s.handleSubmissionDocument(w, r, user, false)
}

func (s *Server) handleSubmissionDocument(w http.ResponseWriter, r *http.Request, user User, attachment bool) {
	submissionID := strings.TrimSpace(r.PathValue("id"))
	if submissionID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "submission id is required"})
		return
	}

	download, ok, err := s.store.SubmissionDownloadForUser(r.Context(), submissionID, user)
	if err != nil {
		log.Printf("load submission download failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not load submission"})
		return
	}
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "submission not found"})
		return
	}
	if download.Status != "complete" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "submission is not complete"})
		return
	}
	if download.DocuSealSubmissionID == "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "docuseal submission not found"})
		return
	}

	body, contentType, err := s.downloadSubmissionPDF(r.Context(), download)
	if errors.Is(err, ErrDocuSealNotConfigured) {
		writeJSON(w, http.StatusFailedDependency, map[string]string{"error": "docuseal is not configured"})
		return
	}
	if errors.Is(err, ErrDocuSealNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "docuseal document not found"})
		return
	}
	if err != nil {
		log.Printf("docuseal document download failed: %v", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "could not download docuseal document"})
		return
	}

	filename := safePDFName(download.TemplateName)
	w.Header().Set("Content-Type", contentType)
	disposition := "inline"
	if attachment {
		disposition = "attachment"
	}
	w.Header().Set("Content-Disposition", disposition+`; filename="`+filename+`"`)
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func (s *Server) handleDownloadSoldierSubmissions(w http.ResponseWriter, r *http.Request, user User) {
	if !hasAny(user.Capabilities, "viewunit") {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "not authorized to view unit submissions"})
		return
	}

	soldierUserID := strings.TrimSpace(r.PathValue("id"))
	if soldierUserID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "soldier id is required"})
		return
	}

	downloads, ok, err := s.store.SoldierSubmissionDownloadsForUser(r.Context(), soldierUserID, user)
	if err != nil {
		log.Printf("load soldier submission downloads failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not load soldier submissions"})
		return
	}
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "soldier not found"})
		return
	}
	if len(downloads) == 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no completed submissions available"})
		return
	}

	var buffer bytes.Buffer
	zipWriter := zip.NewWriter(&buffer)
	usedNames := map[string]int{}
	added := 0
	for _, download := range downloads {
		if download.DocuSealSubmissionID == "" {
			continue
		}

		body, _, err := s.downloadSubmissionPDF(r.Context(), download)
		if errors.Is(err, ErrDocuSealNotConfigured) {
			_ = zipWriter.Close()
			writeJSON(w, http.StatusFailedDependency, map[string]string{"error": "docuseal is not configured"})
			return
		}
		if errors.Is(err, ErrDocuSealNotFound) {
			continue
		}
		if err != nil {
			_ = zipWriter.Close()
			log.Printf("download soldier submission document failed: %v", err)
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "could not download all submissions"})
			return
		}

		filename := uniqueArchiveName(usedNames, safePDFName(download.TemplateName))
		fileWriter, err := zipWriter.Create(filename)
		if err != nil {
			_ = zipWriter.Close()
			log.Printf("create zip entry failed: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not create zip file"})
			return
		}
		if _, err := fileWriter.Write(body); err != nil {
			_ = zipWriter.Close()
			log.Printf("write zip entry failed: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not create zip file"})
			return
		}
		added++
	}
	if err := zipWriter.Close(); err != nil {
		log.Printf("close zip failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not create zip file"})
		return
	}
	if added == 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no completed documents available"})
		return
	}

	filename := safeArchiveName(downloads[0].SoldierName)
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buffer.Bytes())
}

func (s *Server) downloadSubmissionPDF(ctx context.Context, download SubmissionDownload) ([]byte, string, error) {
	documents, err := s.docuseal.GetSubmissionDocuments(ctx, download.DocuSealSubmissionID, true)
	if err != nil {
		return nil, "", err
	}
	if len(documents) == 0 {
		return nil, "", ErrDocuSealNotFound
	}
	return s.docuseal.DownloadDocument(ctx, documents[0].URL)
}

func (s *Server) handleCommanderSign(w http.ResponseWriter, r *http.Request, user User) {
	if !hasAny(user.Capabilities, "signascommander") {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "not authorized to sign as commander"})
		return
	}

	submissionID := strings.TrimSpace(r.PathValue("id"))
	if submissionID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "submission id is required"})
		return
	}

	submission, docusealSubmitterID, ok, err := s.store.CommanderSignerForSubmission(r.Context(), submissionID, user)
	if err != nil {
		log.Printf("load commander signer failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not load commander signer"})
		return
	}
	if !ok || strings.TrimSpace(docusealSubmitterID) == "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "commander signature is not available"})
		return
	}
	claimed, err := s.store.ClaimCommanderSigner(r.Context(), submission.ID, user, docusealSubmitterID)
	if err != nil {
		log.Printf("claim commander signer failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not assign commander signer"})
		return
	}
	if !claimed {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "commander signature is already assigned"})
		return
	}
	s.enrichPayGradeFromRank(r.Context(), &user)
	values := commanderPrefillValues(user)
	fields := []DocuSealFieldRequest{}
	if signature, enrolled, err := s.commanderSignature(r.Context(), user); err != nil {
		log.Printf("load commander signature failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not load commander signature"})
		return
	} else if enrolled {
		fields = append(fields, DocuSealFieldRequest{Name: "Commander Signature", DefaultValue: base64.StdEncoding.EncodeToString(signature)})
	}

	result, err := s.docuseal.UpdateSubmitter(r.Context(), docusealSubmitterID, DocuSealSubmitterRequest{
		Name:       user.FullName,
		Email:      commanderEmail(user),
		ExternalID: user.ID,
		Values:     values,
		Fields:     fields,
		Metadata: map[string]string{
			"otasign_user_id":       user.ID,
			"identity_user_id":      user.IdentityUserID,
			"uic":                   user.UIC,
			"otasign_submission_id": submission.ID,
			"otasign_template_id":   submission.TemplateID,
			"otasign_signer_role":   "commander",
		},
	})
	if errors.Is(err, ErrDocuSealNotConfigured) {
		writeJSON(w, http.StatusFailedDependency, map[string]string{"error": "docuseal is not configured"})
		return
	}
	if errors.Is(err, ErrDocuSealNotFound) {
		if err := s.store.CancelSubmission(r.Context(), submission.ID); err != nil {
			log.Printf("cancel missing commander submission failed: %v", err)
		}
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "docuseal signer not found"})
		return
	}
	if err != nil {
		log.Printf("docuseal update commander submitter failed: %v", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "could not prepare commander signer"})
		return
	}

	if err := s.store.AssignCommanderSigner(r.Context(), submission.ID, user, docusealSubmitterID, result.SigningURL); err != nil {
		log.Printf("assign commander signer failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not assign commander signer"})
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"signing_url": result.SigningURL})
}

func (s *Server) handleDocuSealWebhook(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "could not read webhook body"})
		return
	}

	if err := s.verifyDocuSealWebhookSignature(r.Header.Get("X-Docuseal-Signature"), body); err != nil {
		log.Printf("docuseal webhook rejected: %v", err)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid webhook signature"})
		return
	}

	var event struct {
		EventID   string          `json:"event_id"`
		EventType string          `json:"event_type"`
		Timestamp json.RawMessage `json:"timestamp"`
		Data      map[string]any  `json:"data"`
	}
	if err := json.Unmarshal(body, &event); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid webhook body"})
		return
	}
	event.EventType = strings.TrimSpace(event.EventType)
	if event.EventType == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "event_type is required"})
		return
	}

	if strings.TrimSpace(event.EventID) == "" {
		sum := sha256.Sum256(body)
		event.EventID = "body-" + hex.EncodeToString(sum[:])
	}
	docusealSubmissionID := docusealSubmissionIDFromWebhook(event.EventType, event.Data)
	inserted, err := s.store.RecordDocuSealWebhookEvent(r.Context(), event.EventID, event.EventType, docusealSubmissionID, body)
	if err != nil {
		log.Printf("record docuseal webhook event failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not record webhook event"})
		return
	}
	if !inserted {
		writeJSON(w, http.StatusOK, map[string]string{"status": "already processed"})
		return
	}

	if err := s.applyDocuSealWebhookEvent(r.Context(), event.EventType, event.Data); err != nil {
		log.Printf("process docuseal webhook event failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not process webhook event"})
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"status": "processed"})
}

func (s *Server) verifyDocuSealWebhookSignature(header string, body []byte) error {
	if s.cfg.DocuSealWebhookSecret == "" {
		return errors.New("DOCUSEAL_WEBHOOK_SECRET is not configured")
	}

	timestamp, signature, ok := strings.Cut(strings.TrimSpace(header), ".")
	if !ok || timestamp == "" || signature == "" {
		return errors.New("missing or invalid X-Docuseal-Signature")
	}

	seconds, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return errors.New("invalid signature timestamp")
	}

	now := time.Now().Unix()
	maxAge := int64(s.cfg.DocuSealWebhookMaxAge)
	if seconds < now-maxAge {
		return errors.New("signature timestamp too old")
	}
	if seconds > now+maxAge {
		return errors.New("signature timestamp in future")
	}

	mac := hmac.New(sha256.New, []byte(s.cfg.DocuSealWebhookSecret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(body)
	expected := hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(expected), []byte(strings.ToLower(signature))) {
		return errors.New("signature mismatch")
	}

	return nil
}

func (s *Server) applyDocuSealWebhookEvent(ctx context.Context, eventType string, data map[string]any) error {
	switch eventType {
	case "submission.completed":
		docusealSubmissionID := stringID(data["id"])
		if err := s.store.UpdateDocuSealSubmissionStatus(ctx, docusealSubmissionID, "complete"); err != nil {
			return err
		}
		s.notifySubmissionCompleted(ctx, docusealSubmissionID, data)
		return nil
	case "submission.expired":
		return s.store.UpdateDocuSealSubmissionStatus(ctx, stringID(data["id"]), "failed")
	case "submission.archived":
		return s.store.CancelDocuSealSubmission(ctx, stringID(data["id"]))
	case "form.completed":
		if err := s.store.UpdateDocuSealSignerStatus(ctx, stringID(data["id"]), "complete"); err != nil {
			return err
		}
		if !strings.EqualFold(strings.TrimSpace(stringID(data["role"])), "Commander") {
			s.notifyCommanderSignatureRequested(ctx, docusealSubmissionIDFromWebhook(eventType, data), data)
		}
		return nil
	case "form.declined":
		if err := s.store.UpdateDocuSealSignerStatus(ctx, stringID(data["id"]), "canceled"); err != nil {
			return err
		}
		return s.store.CancelDocuSealSubmission(ctx, stringID(data["submission_id"]))
	case "template.created", "template.updated":
		s.syncDocuSealTemplates(ctx)
		return nil
	case "template.archived":
		s.syncDocuSealTemplates(ctx)
		if err := s.store.DeactivateDocuSealTemplate(ctx, stringID(data["id"])); err != nil {
			return err
		}
		return nil
	default:
		return nil
	}
}

func (s *Server) notifySubmissionCompleted(ctx context.Context, docusealSubmissionID string, data map[string]any) {
	submission, ok, err := s.store.NotificationSubmissionByDocuSealID(ctx, docusealSubmissionID)
	if err != nil {
		log.Printf("load completed submission notification context failed: %v", err)
		return
	}
	if !ok {
		return
	}

	recipients, err := s.store.SubmissionSignerRecipients(ctx, submission.ID)
	if err != nil {
		log.Printf("load completed submission recipients failed: %v", err)
		return
	}
	if len(recipients) == 0 {
		return
	}

	if err := s.notifications.Send(ctx, NotificationEvent{
		EventType:  "submission_completed",
		OccurredAt: time.Now().UTC(),
		Submission: submission,
		Recipients: recipients,
		DocuSeal:   data,
	}); err != nil {
		log.Printf("send completed submission notification failed: %v", err)
	}
}

func (s *Server) notifyCommanderSignatureRequested(ctx context.Context, docusealSubmissionID string, data map[string]any) {
	submission, ok, err := s.store.NotificationSubmissionByDocuSealID(ctx, docusealSubmissionID)
	if err != nil {
		log.Printf("load commander notification context failed: %v", err)
		return
	}
	if !ok || submission.Status != "pending" || !submission.RequiresCommander {
		return
	}

	recipients, err := s.store.CommanderRecipientsForUIC(ctx, submission.UIC)
	if err != nil {
		log.Printf("load commander notification recipients failed: %v", err)
		return
	}
	if len(recipients) == 0 {
		return
	}

	if err := s.notifications.Send(ctx, NotificationEvent{
		EventType:  "commander_signature_requested",
		OccurredAt: time.Now().UTC(),
		Submission: submission,
		Recipients: recipients,
		DocuSeal:   data,
	}); err != nil {
		log.Printf("send commander signature notification failed: %v", err)
	}
}

func docusealSubmissionIDFromWebhook(eventType string, data map[string]any) string {
	if strings.HasPrefix(eventType, "template.") {
		return ""
	}
	if id := stringID(data["submission_id"]); id != "" {
		return id
	}
	if submission, ok := data["submission"].(map[string]any); ok {
		return stringID(submission["id"])
	}
	return stringID(data["id"])
}

func (s *Server) handleDeleteSubmission(w http.ResponseWriter, r *http.Request, user User) {
	submissionID := strings.TrimSpace(r.PathValue("id"))
	if submissionID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "submission id is required"})
		return
	}

	submission, ok, err := s.store.SubmissionForUser(r.Context(), submissionID, user)
	if err != nil {
		log.Printf("load submission for delete failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not load submission"})
		return
	}
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "submission not found"})
		return
	}
	if submission.Status == "complete" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "completed submissions cannot be deleted"})
		return
	}

	if submission.DocuSealSubmissionID != "" {
		err := s.docuseal.ArchiveSubmission(r.Context(), submission.DocuSealSubmissionID)
		if errors.Is(err, ErrDocuSealNotConfigured) || errors.Is(err, ErrDocuSealNotFound) {
			err = nil
		}
		if err != nil {
			log.Printf("docuseal archive submission failed: %v", err)
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "could not delete docuseal submission"})
			return
		}
	}

	if err := s.store.CancelSubmission(r.Context(), submission.ID); err != nil {
		log.Printf("cancel submission failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not delete submission"})
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"status": "canceled"})
}

func (s *Server) handleUnitSubmissions(w http.ResponseWriter, r *http.Request, user User) {
	if !hasAny(user.Capabilities, "viewunit") {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "not authorized for unit submissions"})
		return
	}

	s.refreshPendingSubmissions(r.Context(), user)

	groups, err := s.store.UnitSubmissionGroups(r.Context(), user, r.URL.Query().Get("search"))
	if err != nil {
		log.Printf("load unit submissions failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not load unit submissions"})
		return
	}

	writeJSON(w, http.StatusOK, groups)
}

func (s *Server) refreshPendingSubmissions(ctx context.Context, user User) {
	ids, err := s.store.PendingDocuSealSubmissionIDs(ctx, user)
	if err != nil {
		log.Printf("load pending docuseal submission ids failed: %v", err)
		return
	}

	for _, id := range ids {
		status, err := s.docuseal.GetSubmissionStatus(ctx, id)
		if errors.Is(err, ErrDocuSealNotConfigured) {
			return
		}
		if errors.Is(err, ErrDocuSealNotFound) {
			if err := s.store.UpdateDocuSealSubmissionStatus(ctx, id, "canceled"); err != nil {
				log.Printf("mark missing docuseal submission failed: %v", err)
			}
			continue
		}
		if err != nil {
			log.Printf("refresh docuseal submission %s failed: %v", id, err)
			continue
		}
		if err := s.store.UpdateDocuSealSubmissionStatus(ctx, id, status.Status); err != nil {
			log.Printf("update docuseal submission %s status failed: %v", id, err)
		}
	}
}

func (s *Server) withAuth(next func(http.ResponseWriter, *http.Request, User)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(s.cfg.SessionCookieName)
		if err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "not authenticated"})
			return
		}

		user, ok, err := s.store.UserForSession(r.Context(), cookie.Value)
		if err != nil {
			log.Printf("load session failed: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not load session"})
			return
		}
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "not authenticated"})
			return
		}

		if cookie, err := r.Cookie(s.cfg.SessionCookieName); err == nil {
			w.Header().Set("X-CSRF-Token", csrfToken(s.csrfKey, cookie.Value))
		}
		next(w, r, user)
	}
}

func (s *Server) withCSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions || strings.HasPrefix(r.URL.Path, "/webhooks/") {
			next.ServeHTTP(w, r)
			return
		}
		if r.Header.Get("Origin") != s.cfg.FrontendURL {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-site request rejected"})
			return
		}
		cookie, err := r.Cookie(s.cfg.SessionCookieName)
		if err == nil && !validCSRFToken(s.csrfKey, cookie.Value, r.Header.Get("X-CSRF-Token")) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "invalid csrf token"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin == s.cfg.FrontendURL {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
			w.Header().Set("Access-Control-Allow-Methods", "GET,POST,PUT,PATCH,DELETE,OPTIONS")
			w.Header().Set("Access-Control-Expose-Headers", "Content-Disposition, X-CSRF-Token")
		}

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		next.ServeHTTP(w, r)
	})
}

func (s *Server) withHTTPS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.cfg.EnforceHTTPS {
			next.ServeHTTP(w, r)
			return
		}

		w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		if isHTTPSRequest(r) {
			next.ServeHTTP(w, r)
			return
		}

		writeJSON(w, http.StatusUpgradeRequired, map[string]string{"error": "https is required"})
	})
}

func isHTTPSRequest(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}

	forwardedProto := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")))
	if forwardedProto == "https" {
		return true
	}

	forwardedSSL := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Forwarded-Ssl")))
	return forwardedSSL == "on"
}

func (s *Server) setSessionCookie(w http.ResponseWriter, sessionID string) {
	http.SetCookie(w, &http.Cookie{
		Name:     s.cfg.SessionCookieName,
		Value:    sessionID,
		Path:     "/",
		HttpOnly: true,
		Secure:   s.cfg.SessionCookieSecure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(s.cfg.SessionMaxAge.Seconds()),
	})
}

func (s *Server) enrichPayGradeFromRank(ctx context.Context, user *User) {
	if strings.TrimSpace(user.PayGrade) != "" || strings.TrimSpace(user.Rank) == "" {
		return
	}

	payGrade, ok, err := s.store.PayGradeForRank(ctx, user.Rank)
	if err != nil {
		log.Printf("derive pay grade from rank %q failed: %v", user.Rank, err)
		return
	}
	if ok {
		user.PayGrade = payGrade
	}
}

func docusealPrefillValues(user User) map[string]string {
	values := map[string]string{}
	nameRank := joinNonEmpty(" ", user.FullName, user.Rank)
	rankName := joinNonEmpty(" ", user.Rank, user.FullName)

	addPrefillValue(values, "Name", user.FullName)
	addPrefillValue(values, "Full Name", user.FullName)
	addPrefillValue(values, "Operator Name", user.FullName)
	addPrefillValue(values, "Commander's Name", user.FullName)
	addPrefillValue(values, "Commander Name", user.FullName)
	addPrefillValue(values, "Last name, First name MI", user.FullName)
	addPrefillValue(values, "Last Name, First Name MI", user.FullName)
	addPrefillValue(values, "Name & Rank", nameRank)
	addPrefillValue(values, "Name / Rank", nameRank)
	addPrefillValue(values, "Name Rank", nameRank)
	addPrefillValue(values, "Name and Rank", nameRank)
	addPrefillValue(values, "Rank & Name", rankName)
	addPrefillValue(values, "Rank / Name", rankName)
	addPrefillValue(values, "Rank Name", rankName)
	addPrefillValue(values, "Rank and Name", rankName)
	addPrefillValue(values, "First Name", user.FirstName)
	addPrefillValue(values, "Last Name", user.LastName)
	addPrefillValue(values, "Middle Initial", user.MiddleInitial)
	addPrefillValue(values, "Email", user.Email)
	addPrefillValue(values, "Email Address", user.Email)
	addPrefillValue(values, "DoD ID", user.DoDID)
	addPrefillValue(values, "DOD ID", user.DoDID)
	addPrefillValue(values, "Rank", user.Rank)
	addPrefillValue(values, "Grade", user.PayGrade)
	addPrefillValue(values, "Pay Grade", user.PayGrade)
	addPrefillValue(values, "UIC", user.UIC)
	return values
}

func commanderPrefillValues(user User) map[string]string {
	values := map[string]string{}
	name := strings.TrimSpace(user.LastName)
	if firstName := strings.TrimSpace(user.FirstName); firstName != "" {
		if name != "" {
			name += ", "
		}
		name += firstName
	}
	if name == "" {
		name = user.FullName
	}
	addPrefillValue(values, "Commander Name", name)
	addPrefillValue(values, "Grade", user.PayGrade)
	return values
}

func addPrefillValue(values map[string]string, key string, value string) {
	value = strings.TrimSpace(value)
	if value != "" {
		values[key] = value
	}
}

func joinNonEmpty(separator string, values ...string) string {
	parts := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" {
			parts = append(parts, value)
		}
	}
	return strings.Join(parts, separator)
}

func safePDFName(name string) string {
	name = strings.TrimSpace(strings.ToLower(name))
	if name == "" {
		name = "otasign-submission"
	}

	var builder strings.Builder
	lastDash := false
	for _, char := range name {
		if (char >= 'a' && char <= 'z') || (char >= '0' && char <= '9') {
			builder.WriteRune(char)
			lastDash = false
			continue
		}
		if !lastDash {
			builder.WriteByte('-')
			lastDash = true
		}
	}

	filename := strings.Trim(builder.String(), "-")
	if filename == "" {
		filename = "otasign-submission"
	}
	return filename + ".pdf"
}

func safeArchiveName(name string) string {
	name = strings.TrimSuffix(safePDFName(name), ".pdf")
	if name == "otasign-submission" {
		name = "otasign-documents"
	}
	return name + "-forms.zip"
}

func commanderEmail(user User) string {
	if user.ArmyEmail != "" {
		return user.ArmyEmail
	}
	return user.Email
}

func validArmyEmail(email string) string {
	email = strings.ToLower(strings.TrimSpace(email))
	localPart := strings.TrimSuffix(email, "@army.mil")
	if localPart != "" && strings.HasSuffix(email, "@army.mil") && !strings.ContainsAny(email, " \t\r\n") && strings.Count(email, "@") == 1 {
		return email
	}
	return ""
}

func uniqueArchiveName(used map[string]int, name string) string {
	base := strings.TrimSuffix(name, filepath.Ext(name))
	ext := filepath.Ext(name)
	if base == "" {
		base = "otasign-submission"
	}
	used[name]++
	if used[name] == 1 {
		return name
	}
	return base + "-" + strconv.Itoa(used[name]) + ext
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func hasAny(values []string, wanted ...string) bool {
	lookup := map[string]bool{}
	for _, value := range values {
		lookup[strings.ToLower(value)] = true
	}
	for _, value := range wanted {
		if lookup[strings.ToLower(value)] {
			return true
		}
	}
	return false
}
