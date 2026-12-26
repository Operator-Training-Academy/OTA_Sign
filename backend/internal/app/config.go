package app

import (
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	AppEnv                          string
	HTTPAddr                        string
	FrontendURL                     string
	AuthProvider                    string
	MoodleLoginURL                  string
	MoodleLaunchSigningSecret       string
	KeycloakIssuerURL               string
	KeycloakClientID                string
	KeycloakClientSecret            string
	KeycloakRedirectURL             string
	KeycloakDoDIDClaim              string
	KeycloakUICClaim                string
	KeycloakRankClaim               string
	KeycloakArmyEmailClaim          string
	DatabaseMigrationsPath          string
	SessionCookieName               string
	SessionCookieSecure             bool
	EnforceHTTPS                    bool
	DatabaseURL                     string
	DocuSealURL                     string
	DocuSealPublicURL               string
	DocuSealAPIKey                  string
	DocuSealWebhookSecret           string
	DocuSealWebhookMaxAge           int
	DocuSealCoreFolderID            string
	DocuSealLocalFolderID           string
	SessionMaxAge                   time.Duration
	NotificationWebhookURL          string
	NotificationWebhookSecret       string
	CommanderSignatureEncryptionKey string
}

func LoadConfig() Config {
	return Config{
		AppEnv:                          env("APP_ENV", "development"),
		HTTPAddr:                        env("HTTP_ADDR", ":8080"),
		FrontendURL:                     strings.TrimRight(env("FRONTEND_URL", "http://localhost:5173"), "/"),
		AuthProvider:                    strings.ToLower(env("AUTH_PROVIDER", "keycloak")),
		MoodleLoginURL:                  env("MOODLE_LOGIN_URL", ""),
		MoodleLaunchSigningSecret:       env("MOODLE_LAUNCH_SIGNING_SECRET", ""),
		KeycloakIssuerURL:               strings.TrimRight(env("KEYCLOAK_ISSUER_URL", ""), "/"),
		KeycloakClientID:                env("KEYCLOAK_CLIENT_ID", ""),
		KeycloakClientSecret:            env("KEYCLOAK_CLIENT_SECRET", ""),
		KeycloakRedirectURL:             env("KEYCLOAK_REDIRECT_URL", ""),
		KeycloakDoDIDClaim:              env("KEYCLOAK_DOD_ID_CLAIM", "dod_id"),
		KeycloakUICClaim:                env("KEYCLOAK_UIC_CLAIM", "uic"),
		KeycloakRankClaim:               env("KEYCLOAK_RANK_CLAIM", "rank"),
		KeycloakArmyEmailClaim:          env("KEYCLOAK_ARMY_EMAIL_CLAIM", "army_email"),
		DatabaseMigrationsPath:          env("DATABASE_MIGRATIONS_PATH", "db/migrations"),
		SessionCookieName:               env("SESSION_COOKIE_NAME", "otasign_session"),
		SessionCookieSecure:             envBool("SESSION_COOKIE_SECURE", false),
		EnforceHTTPS:                    envBool("ENFORCE_HTTPS", false),
		DatabaseURL:                     env("DATABASE_URL", ""),
		DocuSealURL:                     strings.TrimRight(env("DOCUSEAL_URL", ""), "/"),
		DocuSealPublicURL:               strings.TrimRight(env("DOCUSEAL_PUBLIC_URL", env("DOCUSEAL_URL", "")), "/"),
		DocuSealAPIKey:                  env("DOCUSEAL_API_KEY", ""),
		DocuSealWebhookSecret:           env("DOCUSEAL_WEBHOOK_SECRET", ""),
		DocuSealWebhookMaxAge:           envInt("DOCUSEAL_WEBHOOK_MAX_AGE_SECONDS", 300),
		DocuSealCoreFolderID:            env("DOCUSEAL_CORE_FOLDER_ID", "4"),
		DocuSealLocalFolderID:           env("DOCUSEAL_LOCAL_FOLDER_ID", "5"),
		SessionMaxAge:                   time.Duration(envInt("SESSION_MAX_AGE_SECONDS", 3600)) * time.Second,
		NotificationWebhookURL:          env("NOTIFICATION_WEBHOOK_URL", ""),
		NotificationWebhookSecret:       env("NOTIFICATION_WEBHOOK_SECRET", ""),
		CommanderSignatureEncryptionKey: env("COMMANDER_SIGNATURE_ENCRYPTION_KEY", ""),
	}
}

func (c Config) Validate() error {
	if c.AuthProvider != "moodle" && c.AuthProvider != "keycloak" {
		return configError("AUTH_PROVIDER must be moodle or keycloak")
	}
	if c.AuthProvider == "keycloak" && (c.KeycloakIssuerURL == "" || c.KeycloakClientID == "" || c.KeycloakClientSecret == "" || c.KeycloakRedirectURL == "") {
		return configError("KEYCLOAK_ISSUER_URL, KEYCLOAK_CLIENT_ID, KEYCLOAK_CLIENT_SECRET, and KEYCLOAK_REDIRECT_URL are required when AUTH_PROVIDER=keycloak")
	}
	if c.AuthProvider == "moodle" && (c.MoodleLoginURL == "" || c.MoodleLaunchSigningSecret == "") {
		return configError("MOODLE_LOGIN_URL and MOODLE_LAUNCH_SIGNING_SECRET are required when AUTH_PROVIDER=moodle")
	}
	if strings.EqualFold(c.AppEnv, "production") {
		if c.DatabaseURL == "" {
			return configError("DATABASE_URL is required in production")
		}
		if c.FrontendURL == "" || !strings.HasPrefix(c.FrontendURL, "https://") || strings.HasPrefix(c.FrontendURL, "http://localhost") {
			return configError("FRONTEND_URL must be a production HTTPS URL")
		}
		if c.AuthProvider == "keycloak" && (!strings.HasPrefix(c.KeycloakIssuerURL, "https://") || !strings.HasPrefix(c.KeycloakRedirectURL, "https://")) {
			return configError("Keycloak issuer and redirect URLs must use HTTPS in production")
		}
		if c.AuthProvider == "moodle" && (!strings.HasPrefix(c.MoodleLoginURL, "https://") || c.MoodleLaunchSigningSecret == "dev-only-change-me") {
			return configError("MOODLE_LOGIN_URL must use HTTPS and MOODLE_LAUNCH_SIGNING_SECRET must be a production secret")
		}
		if !c.SessionCookieSecure {
			return configError("SESSION_COOKIE_SECURE must be true in production")
		}
		if !c.EnforceHTTPS {
			return configError("ENFORCE_HTTPS must be true in production")
		}
		if c.DocuSealURL == "" || c.DocuSealAPIKey == "" {
			return configError("DOCUSEAL_URL and DOCUSEAL_API_KEY are required in production")
		}
		if err := validateServiceURL(c.DocuSealURL, true); err != nil {
			return configError("DOCUSEAL_URL must use HTTPS outside a private network")
		}
		if c.DocuSealPublicURL != "" {
			if err := validateServiceURL(c.DocuSealPublicURL, false); err != nil {
				return configError("DOCUSEAL_PUBLIC_URL must use HTTPS")
			}
		}
		if c.DocuSealCoreFolderID == "" || c.DocuSealLocalFolderID == "" {
			return configError("DOCUSEAL_CORE_FOLDER_ID and DOCUSEAL_LOCAL_FOLDER_ID are required in production")
		}
		if c.DocuSealWebhookSecret == "" {
			return configError("DOCUSEAL_WEBHOOK_SECRET is required in production")
		}
		if c.NotificationWebhookURL != "" {
			if err := validateServiceURL(c.NotificationWebhookURL, false); err != nil || c.NotificationWebhookSecret == "" {
				return configError("NOTIFICATION_WEBHOOK_URL must use HTTPS and NOTIFICATION_WEBHOOK_SECRET is required")
			}
		}
	}

	return nil
}

type configError string

func (e configError) Error() string {
	return string(e)
}

func env(key string, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func envBool(key string, fallback bool) bool {
	switch strings.ToLower(os.Getenv(key)) {
	case "true", "1", "yes":
		return true
	case "false", "0", "no":
		return false
	default:
		return fallback
	}
}

func envInt(key string, fallback int) int {
	value, err := strconv.Atoi(os.Getenv(key))
	if err != nil || value <= 0 {
		return fallback
	}
	return value
}
