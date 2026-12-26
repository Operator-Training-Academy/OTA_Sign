package app

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

type LocalTemplate struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Enabled        bool   `json:"enabled"`
	Locked         bool   `json:"locked"`
	AssignmentMode string `json:"assignment_mode,omitempty"`
	Scope          string `json:"scope,omitempty"`
}

const entitledTemplateSQL = `
	SELECT
		t.id::text,
		t.name,
		t.docuseal_template_id,
		t.soldier_role_name,
		t.requires_commander_signature,
		coalesce(t.commander_role_name, ''),
		t.catalog_scope = 'core' OR EXISTS (
			SELECT 1
			FROM template_unit_rules locked_rule
			LEFT JOIN units locked_unit ON locked_unit.id = locked_rule.unit_id
			WHERE locked_rule.template_id = t.id
			  AND locked_rule.include = true
			  AND locked_rule.locked = true
			  AND (
				locked_unit.id = uu.id
				OR (
					locked_rule.unit_id IS NULL
					AND locked_rule.country IS NOT NULL
					AND upper(trim(locked_rule.country)) = upper(trim(coalesce(uu.country, '')))
					AND coalesce(uu.country, '') <> ''
				)
			  )
		)
	FROM templates t
	JOIN units uu ON upper(trim(uu.uic)) = $1
	WHERE t.active = true
	  AND (
		t.catalog_scope = 'core'
		OR (
			t.catalog_scope = 'local'
			AND EXISTS (
				SELECT 1
				FROM template_unit_rules r
				LEFT JOIN units rule_unit ON rule_unit.id = r.unit_id
				WHERE r.template_id = t.id
				  AND r.include = true
				  AND (
					rule_unit.id = uu.id
					OR (
						r.unit_id IS NULL
						AND r.country IS NOT NULL
						AND upper(trim(r.country)) = upper(trim(coalesce(uu.country, '')))
						AND coalesce(uu.country, '') <> ''
					)
				  )
			)
		)
	  )
`

func (s *Store) TemplatesForUser(ctx context.Context, user User) ([]Template, error) {
	if !s.enforceCatalog {
		return s.activeTemplates(ctx)
	}
	return s.entitledTemplates(ctx, user.UIC, false, "")
}

func (s *Store) MyTemplates(ctx context.Context, user User) ([]Template, error) {
	if !s.enforceCatalog {
		return s.activeTemplates(ctx)
	}
	templates, err := s.entitledTemplates(ctx, user.UIC, false, "")
	if err != nil {
		return nil, err
	}
	historical, err := s.historicalTemplates(ctx, user)
	if err != nil {
		return nil, err
	}
	return append(templates, historical...), nil
}

func (s *Store) activeTemplates(ctx context.Context) ([]Template, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT
			id::text,
			name,
			docuseal_template_id,
			soldier_role_name,
			requires_commander_signature,
			coalesce(commander_role_name, ''),
			false
		FROM templates
		WHERE active = true
		ORDER BY name
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTemplates(rows)
}

func (s *Store) entitledTemplates(ctx context.Context, uic string, one bool, templateID string) ([]Template, error) {
	query := entitledTemplateSQL
	args := []any{uic}
	if one {
		query += ` AND t.id = $2::uuid`
		args = append(args, templateID)
	}
	query += ` ORDER BY t.name`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTemplates(rows)
}

func (s *Store) historicalTemplates(ctx context.Context, user User) ([]Template, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT DISTINCT
			t.id::text,
			t.name,
			t.docuseal_template_id,
			t.soldier_role_name,
			t.requires_commander_signature,
			coalesce(t.commander_role_name, ''),
			false
		FROM submissions s
		JOIN templates t ON t.id = s.template_id
		JOIN units un ON un.id = s.unit_id
		WHERE s.soldier_user_id = $1::uuid
		  AND upper(trim(un.uic)) = $2
		  AND s.status NOT IN ('archived', 'canceled', 'failed')
		  AND t.id NOT IN (
			SELECT entitled.id
			FROM templates entitled
			JOIN units uu ON upper(trim(uu.uic)) = $2
			WHERE entitled.active = true
			  AND (
				entitled.catalog_scope = 'core'
				OR (
					entitled.catalog_scope = 'local'
					AND EXISTS (
						SELECT 1
						FROM template_unit_rules r
						LEFT JOIN units rule_unit ON rule_unit.id = r.unit_id
						WHERE r.template_id = entitled.id
						  AND r.include = true
						  AND (
							rule_unit.id = uu.id
							OR (
								r.unit_id IS NULL
								AND r.country IS NOT NULL
								AND upper(trim(r.country)) = upper(trim(coalesce(uu.country, '')))
								AND coalesce(uu.country, '') <> ''
							)
						  )
					)
				)
			  )
		  )
		ORDER BY t.name
	`, user.ID, user.UIC)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	templates, err := scanTemplates(rows)
	if err != nil {
		return nil, err
	}
	for i := range templates {
		templates[i].Historical = true
	}
	return templates, nil
}

func scanTemplates(rows *sql.Rows) ([]Template, error) {
	var templates []Template
	for rows.Next() {
		var template Template
		if err := rows.Scan(
			&template.ID,
			&template.Name,
			&template.DocuSealTemplateID,
			&template.SoldierRoleName,
			&template.RequiresCommanderSignature,
			&template.CommanderRoleName,
			&template.Required,
		); err != nil {
			return nil, err
		}
		templates = append(templates, template)
	}
	return templates, rows.Err()
}

func (s *Store) EligibleTemplateByID(ctx context.Context, user User, templateID string) (Template, bool, error) {
	if !s.enforceCatalog {
		return s.TemplateByID(ctx, templateID)
	}
	templates, err := s.entitledTemplates(ctx, user.UIC, true, templateID)
	if err != nil || len(templates) == 0 {
		return Template{}, false, err
	}
	return templates[0], true, nil
}

func (s *Store) DeactivateDocuSealTemplate(ctx context.Context, docusealTemplateID string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE templates
		SET active = false,
			updated_at = now()
		WHERE docuseal_template_id = $1
	`, strings.TrimSpace(docusealTemplateID))
	return err
}

func (s *Store) applyTemplateRequirementSeeds(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `
		UPDATE template_unit_rules r
		SET include = true,
			assignment_mode = 'required',
			locked = true,
			updated_at = now()
		FROM template_requirement_seeds seed
		JOIN templates t ON lower(trim(t.name)) = lower(trim(seed.template_name)) AND t.catalog_scope = 'local'
		JOIN units un ON upper(trim(un.uic)) = upper(trim(seed.uic))
		WHERE coalesce(trim(seed.uic), '') <> ''
		  AND r.template_id = t.id
		  AND r.unit_id = un.id
	`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO template_unit_rules (template_id, unit_id, include, assignment_mode, locked)
		SELECT t.id, un.id, true, 'required', true
		FROM template_requirement_seeds seed
		JOIN templates t ON lower(trim(t.name)) = lower(trim(seed.template_name)) AND t.catalog_scope = 'local'
		JOIN units un ON upper(trim(un.uic)) = upper(trim(seed.uic))
		WHERE coalesce(trim(seed.uic), '') <> ''
		  AND NOT EXISTS (
			SELECT 1 FROM template_unit_rules r
			WHERE r.template_id = t.id AND r.unit_id = un.id
		  )
	`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE template_unit_rules r
		SET include = true,
			assignment_mode = 'required',
			locked = true,
			updated_at = now()
		FROM template_requirement_seeds seed
		JOIN templates t ON lower(trim(t.name)) = lower(trim(seed.template_name)) AND t.catalog_scope = 'local'
		WHERE coalesce(trim(seed.uic), '') = ''
		  AND coalesce(trim(seed.country), '') <> ''
		  AND r.template_id = t.id
		  AND r.unit_id IS NULL
		  AND upper(trim(r.country)) = upper(trim(seed.country))
	`); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO template_unit_rules (template_id, country, include, assignment_mode, locked)
		SELECT t.id, seed.country, true, 'required', true
		FROM template_requirement_seeds seed
		JOIN templates t ON lower(trim(t.name)) = lower(trim(seed.template_name)) AND t.catalog_scope = 'local'
		WHERE coalesce(trim(seed.uic), '') = ''
		  AND coalesce(trim(seed.country), '') <> ''
		  AND NOT EXISTS (
			SELECT 1
			FROM template_unit_rules r
			WHERE r.template_id = t.id
			  AND r.unit_id IS NULL
			  AND upper(trim(r.country)) = upper(trim(seed.country))
		  )
	`)
	return err
}

func (s *Store) LocalTemplatesForUnit(ctx context.Context, uic string, search string) ([]LocalTemplate, error) {
	search = strings.TrimSpace(search)
	rows, err := s.db.QueryContext(ctx, `
		SELECT
			t.id::text,
			t.name,
			EXISTS (
				SELECT 1
				FROM template_unit_rules r
				LEFT JOIN units rule_unit ON rule_unit.id = r.unit_id
				JOIN units uu ON upper(trim(uu.uic)) = $1
				WHERE r.template_id = t.id
				  AND r.include = true
				  AND (
					rule_unit.id = uu.id
					OR (
						r.unit_id IS NULL
						AND upper(trim(coalesce(r.country, ''))) = upper(trim(coalesce(uu.country, '')))
						AND coalesce(uu.country, '') <> ''
					)
				  )
			),
			EXISTS (
				SELECT 1
				FROM template_unit_rules r
				LEFT JOIN units rule_unit ON rule_unit.id = r.unit_id
				JOIN units uu ON upper(trim(uu.uic)) = $1
				WHERE r.template_id = t.id
				  AND r.include = true
				  AND r.locked = true
				  AND (
					rule_unit.id = uu.id
					OR (
						r.unit_id IS NULL
						AND upper(trim(coalesce(r.country, ''))) = upper(trim(coalesce(uu.country, '')))
						AND coalesce(uu.country, '') <> ''
					)
				  )
			),
			coalesce((
				SELECT CASE
					WHEN r.unit_id IS NULL THEN 'country'
					ELSE 'uic'
				END
				FROM template_unit_rules r
				LEFT JOIN units rule_unit ON rule_unit.id = r.unit_id
				JOIN units uu ON upper(trim(uu.uic)) = $1
				WHERE r.template_id = t.id
				  AND r.include = true
				  AND (
					rule_unit.id = uu.id
					OR (
						r.unit_id IS NULL
						AND upper(trim(coalesce(r.country, ''))) = upper(trim(coalesce(uu.country, '')))
						AND coalesce(uu.country, '') <> ''
					)
				  )
				ORDER BY r.locked DESC, r.created_at
				LIMIT 1
			), ''),
			coalesce((
				SELECT r.assignment_mode
				FROM template_unit_rules r
				LEFT JOIN units rule_unit ON rule_unit.id = r.unit_id
				JOIN units uu ON upper(trim(uu.uic)) = $1
				WHERE r.template_id = t.id
				  AND r.include = true
				  AND (
					rule_unit.id = uu.id
					OR (
						r.unit_id IS NULL
						AND upper(trim(coalesce(r.country, ''))) = upper(trim(coalesce(uu.country, '')))
						AND coalesce(uu.country, '') <> ''
					)
				  )
				ORDER BY r.locked DESC, r.created_at
				LIMIT 1
			), '')
		FROM templates t
		WHERE t.active = true
		  AND t.catalog_scope = 'local'
		  AND ($2 = '' OR t.name ILIKE $2 ESCAPE '\')
		ORDER BY t.name
		LIMIT 100
	`, uic, likePattern(search))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var templates []LocalTemplate
	for rows.Next() {
		var template LocalTemplate
		if err := rows.Scan(&template.ID, &template.Name, &template.Enabled, &template.Locked, &template.Scope, &template.AssignmentMode); err != nil {
			return nil, err
		}
		templates = append(templates, template)
	}
	return templates, rows.Err()
}

func (s *Store) EnableLocalTemplate(ctx context.Context, uic string, templateID string) error {
	result, err := s.db.ExecContext(ctx, `
		INSERT INTO template_unit_rules (template_id, unit_id, include, assignment_mode, locked)
		SELECT t.id, un.id, true, 'optional', false
		FROM templates t
		JOIN units un ON upper(trim(un.uic)) = $2
		WHERE t.id = $1::uuid
		  AND t.active = true
		  AND t.catalog_scope = 'local'
		  AND NOT EXISTS (
			SELECT 1 FROM template_unit_rules existing
			WHERE existing.template_id = t.id AND existing.unit_id = un.id
		  )
		  AND NOT EXISTS (
			SELECT 1
			FROM template_unit_rules country_rule
			WHERE country_rule.template_id = t.id
			  AND country_rule.unit_id IS NULL
			  AND country_rule.include = true
			  AND upper(trim(coalesce(country_rule.country, ''))) = upper(trim(coalesce(un.country, '')))
			  AND coalesce(un.country, '') <> ''
		  )
	`, templateID, uic)
	if err != nil {
		return err
	}
	if rows, _ := result.RowsAffected(); rows == 1 {
		return nil
	}
	var enabled bool
	err = s.db.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM templates t
			JOIN units un ON upper(trim(un.uic)) = $2
			WHERE t.id = $1::uuid
			  AND t.active = true
			  AND t.catalog_scope = 'local'
			  AND (
				EXISTS (
					SELECT 1 FROM template_unit_rules r
					WHERE r.template_id = t.id AND r.unit_id = un.id AND r.include = true
				)
				OR EXISTS (
					SELECT 1 FROM template_unit_rules r
					WHERE r.template_id = t.id
					  AND r.unit_id IS NULL
					  AND r.include = true
					  AND upper(trim(coalesce(r.country, ''))) = upper(trim(coalesce(un.country, '')))
					  AND coalesce(un.country, '') <> ''
				)
			  )
		)
	`, templateID, uic).Scan(&enabled)
	if err != nil {
		return err
	}
	if !enabled {
		return errTemplateNotAssignable
	}
	return nil
}

func (s *Store) RemoveLocalTemplate(ctx context.Context, uic string, templateID string) error {
	result, err := s.db.ExecContext(ctx, `
		DELETE FROM template_unit_rules r
		USING units un, templates t
		WHERE r.template_id = t.id
		  AND r.unit_id = un.id
		  AND t.id = $1::uuid
		  AND upper(trim(un.uic)) = $2
		  AND r.locked = false
		  AND r.assignment_mode = 'optional'
	`, templateID, uic)
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 1 {
		return nil
	}
	var locked bool
	err = s.db.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM template_unit_rules r
			LEFT JOIN units rule_unit ON rule_unit.id = r.unit_id
			JOIN units un ON upper(trim(un.uic)) = $2
			WHERE r.template_id = $1::uuid
			  AND r.include = true
			  AND r.locked = true
			  AND (
				rule_unit.id = un.id
				OR (
					r.unit_id IS NULL
					AND upper(trim(coalesce(r.country, ''))) = upper(trim(coalesce(un.country, '')))
					AND coalesce(un.country, '') <> ''
				)
			  )
		)
	`, templateID, uic).Scan(&locked)
	if err != nil {
		return err
	}
	if locked {
		return errTemplateLocked
	}
	return nil
}

func (s *Store) LockTemplateRequirement(ctx context.Context, templateID string, uic string, country string) error {
	uic = strings.ToUpper(strings.TrimSpace(uic))
	country = strings.TrimSpace(country)
	if (uic == "") == (country == "") {
		return errInvalidRequirementScope
	}
	if uic != "" {
		result, err := s.db.ExecContext(ctx, `
			INSERT INTO template_unit_rules (template_id, unit_id, include, assignment_mode, locked)
			SELECT t.id, un.id, true, 'required', true
			FROM templates t
			JOIN units un ON upper(trim(un.uic)) = $2
			WHERE t.id = $1::uuid
			  AND t.active = true
			  AND t.catalog_scope = 'local'
			ON CONFLICT (template_id, unit_id) WHERE unit_id IS NOT NULL
			DO UPDATE SET include = true, assignment_mode = 'required', locked = true, updated_at = now()
		`, templateID, uic)
		return assignmentResult(result, err)
	}
	result, err := s.db.ExecContext(ctx, `
		INSERT INTO template_unit_rules (template_id, country, include, assignment_mode, locked)
		SELECT t.id, $2, true, 'required', true
		FROM templates t
		WHERE t.id = $1::uuid
		  AND t.active = true
		  AND t.catalog_scope = 'local'
		  AND NOT EXISTS (
			SELECT 1 FROM template_unit_rules r
			WHERE r.template_id = t.id
			  AND r.unit_id IS NULL
			  AND upper(trim(r.country)) = upper(trim($2))
		  )
	`, templateID, country)
	if err != nil {
		return err
	}
	if rows, _ := result.RowsAffected(); rows == 1 {
		return nil
	}
	result, err = s.db.ExecContext(ctx, `
		UPDATE template_unit_rules r
		SET include = true, assignment_mode = 'required', locked = true, updated_at = now()
		FROM templates t
		WHERE t.id = r.template_id
		  AND t.id = $1::uuid
		  AND t.active = true
		  AND t.catalog_scope = 'local'
		  AND r.unit_id IS NULL
		  AND upper(trim(r.country)) = upper(trim($2))
	`, templateID, country)
	return assignmentResult(result, err)
}

func assignmentResult(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return errTemplateNotAssignable
	}
	return nil
}

func likePattern(search string) string {
	if search == "" {
		return ""
	}
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + replacer.Replace(search) + "%"
}

var (
	errTemplateLocked          = errors.New("template requirement is locked")
	errTemplateNotAssignable   = errors.New("template is not assignable")
	errInvalidRequirementScope = errors.New("choose either a UIC or a country")
)
