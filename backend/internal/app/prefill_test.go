package app

import (
	"testing"
	"time"
)

func TestDocuSealPrefillValuesNameRankOrdering(t *testing.T) {
	values := docusealPrefillValues(User{
		FullName:      "Example, Jane Q.",
		FirstName:     "Jane",
		LastName:      "Example",
		MiddleInitial: "Q",
		Rank:          "SGT",
		PayGrade:      "E-5",
		DoDID:         "1234567890",
		Email:         "jane.example@example.mil",
		UIC:           "WABC12",
	})

	nameFirstFields := []string{"Name & Rank", "Name / Rank", "Name Rank", "Name and Rank"}
	for _, field := range nameFirstFields {
		if values[field] != "Example, Jane Q. SGT" {
			t.Fatalf("expected %q to be name then rank, got %q", field, values[field])
		}
	}

	rankFirstFields := []string{"Rank & Name", "Rank / Name", "Rank Name", "Rank and Name"}
	for _, field := range rankFirstFields {
		if values[field] != "SGT Example, Jane Q." {
			t.Fatalf("expected %q to be rank then name, got %q", field, values[field])
		}
	}

	nameAliasFields := []string{"Operator Name", "Commander Name", "Commander's Name"}
	for _, field := range nameAliasFields {
		if values[field] != "Example, Jane Q." {
			t.Fatalf("expected %q to use formatted name, got %q", field, values[field])
		}
	}
}

func TestCommanderPrefillValuesUseCommanderSpecificFields(t *testing.T) {
	values := commanderPrefillValues(User{FirstName: "Jane", LastName: "Example", PayGrade: "E-5"})
	if values["Commander Name"] != "Example, Jane" {
		t.Fatalf("unexpected commander name: %q", values["Commander Name"])
	}
	if values["Grade"] != "E-5" {
		t.Fatalf("unexpected commander grade: %q", values["Grade"])
	}
	if _, ok := values["Name"]; ok {
		t.Fatal("commander prefill must not overwrite generic signer fields")
	}
}

func TestUserFromKeycloakClaimsRequiresOTAIdentity(t *testing.T) {
	cfg := Config{
		KeycloakClientID:       "ota-sign",
		KeycloakDoDIDClaim:     "dod_id",
		KeycloakUICClaim:       "uic",
		KeycloakRankClaim:      "rank",
		KeycloakArmyEmailClaim: "army_email",
	}
	claims := map[string]any{
		"name":        "Jane Example",
		"given_name":  "Jane",
		"family_name": "Example",
		"email":       "jane.example@example.mil",
		"dod_id":      "1234567890",
		"uic":         " wabC12 ",
		"rank":        "SGT",
		"army_email":  "jane.example@army.mil",
		"resource_access": map[string]any{
			"ota-sign": map[string]any{
				"roles": []any{"viewown", "viewunit", "unexpected-role", "viewunit"},
			},
		},
	}

	user, err := userFromKeycloakClaims(cfg, "https://keycloak.example.mil/realms/ota", "subject-1", claims)
	if err != nil {
		t.Fatalf("expected valid Keycloak claims, got %v", err)
	}
	if user.DoDID != "1234567890" || user.UIC != "WABC12" || user.ArmyEmail != "jane.example@army.mil" || !hasAny(user.Capabilities, "viewown", "viewunit") || len(user.Capabilities) != 2 {
		t.Fatalf("unexpected mapped Keycloak user: %#v", user)
	}

	delete(claims, "dod_id")
	if _, err := userFromKeycloakClaims(cfg, "https://keycloak.example.mil/realms/ota", "subject-1", claims); err == nil {
		t.Fatal("expected missing DoD ID claim to be rejected")
	}
}

func TestUserFromKeycloakClaimsRequiresViewOwnRole(t *testing.T) {
	cfg := Config{KeycloakClientID: "ota-sign", KeycloakDoDIDClaim: "dod_id", KeycloakUICClaim: "uic"}
	claims := map[string]any{
		"name": "Jane Example", "email": "jane.example@example.mil", "dod_id": "1234567890", "uic": "WABC12",
		"resource_access": map[string]any{
			"ota-sign": map[string]any{"roles": []any{"viewunit"}},
		},
	}

	if _, err := userFromKeycloakClaims(cfg, "https://keycloak.example.mil/realms/ota", "subject-1", claims); err == nil {
		t.Fatal("expected Keycloak user without viewown to be rejected")
	}
}

func TestSubmissionsForUICExcludesOtherUnits(t *testing.T) {
	submissions := []Submission{
		{ID: "current", UIC: "WABC12"},
		{ID: "prior", UIC: "WXYZ99"},
		{ID: "unassigned", UIC: ""},
		{ID: "archived", UIC: "WABC12", Status: "archived"},
	}

	visible := submissionsForUIC(submissions, "WABC12")
	if len(visible) != 1 || visible[0].ID != "current" {
		t.Fatalf("expected only current-UIC submissions, got %#v", visible)
	}
}

func TestNormalizeUIC(t *testing.T) {
	if got := normalizeUIC(" wabC12 \n"); got != "WABC12" {
		t.Fatalf("expected normalized UIC, got %q", got)
	}
}

func TestMoodleLaunchToken(t *testing.T) {
	now := time.Now().UTC()
	claims := LaunchClaims{MoodleUserID: "123", FullName: "Example, Jane", Email: "jane@example.mil", UIC: "WABC12", Capabilities: []string{"viewown"}, ExpiresAt: now.Add(time.Minute)}
	token, err := SignLaunchClaims(claims, "test-secret")
	if err != nil {
		t.Fatalf("sign launch claims: %v", err)
	}

	verified, err := VerifyLaunchToken(token, "test-secret", now)
	if err != nil || verified.MoodleUserID != claims.MoodleUserID {
		t.Fatalf("verify launch claims: claims=%#v err=%v", verified, err)
	}
	if _, err := VerifyLaunchToken(token, "wrong-secret", now); err == nil {
		t.Fatal("expected invalid signature to be rejected")
	}
	if _, err := VerifyLaunchToken(token, "test-secret", now.Add(2*time.Minute)); err == nil {
		t.Fatal("expected expired token to be rejected")
	}
}

func TestMoodleConfigDoesNotRequireKeycloak(t *testing.T) {
	cfg := Config{AuthProvider: "moodle", MoodleLoginURL: "https://moodle.example.mil/login/index.php", MoodleLaunchSigningSecret: "test-secret"}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected Moodle configuration to be valid without Keycloak: %v", err)
	}
}
