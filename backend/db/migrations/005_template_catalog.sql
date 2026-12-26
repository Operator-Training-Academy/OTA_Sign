ALTER TABLE units ADD COLUMN IF NOT EXISTS city TEXT;
ALTER TABLE units ADD COLUMN IF NOT EXISTS state TEXT;

ALTER TABLE templates ADD COLUMN IF NOT EXISTS catalog_scope TEXT NOT NULL DEFAULT 'unmanaged';
ALTER TABLE templates ADD COLUMN IF NOT EXISTS docuseal_folder_id TEXT;
ALTER TABLE templates ADD COLUMN IF NOT EXISTS docuseal_folder_name TEXT;

ALTER TABLE template_unit_rules ADD COLUMN IF NOT EXISTS assignment_mode TEXT NOT NULL DEFAULT 'optional';
ALTER TABLE template_unit_rules ADD COLUMN IF NOT EXISTS locked BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE template_unit_rules ADD COLUMN IF NOT EXISTS updated_at TIMESTAMPTZ NOT NULL DEFAULT now();

DELETE FROM template_unit_rules newer
USING template_unit_rules older
WHERE newer.unit_id IS NOT NULL
  AND newer.template_id = older.template_id
  AND newer.unit_id = older.unit_id
  AND newer.created_at > older.created_at;

DELETE FROM template_unit_rules newer
USING template_unit_rules older
WHERE newer.unit_id IS NULL
  AND older.unit_id IS NULL
  AND newer.country IS NOT NULL
  AND newer.template_id = older.template_id
  AND upper(trim(newer.country)) = upper(trim(older.country))
  AND newer.created_at > older.created_at;

CREATE UNIQUE INDEX IF NOT EXISTS template_unit_rules_unit_idx
    ON template_unit_rules (template_id, unit_id)
    WHERE unit_id IS NOT NULL;

CREATE UNIQUE INDEX IF NOT EXISTS template_unit_rules_country_idx
    ON template_unit_rules (template_id, upper(trim(country)))
    WHERE unit_id IS NULL AND country IS NOT NULL;

CREATE TABLE IF NOT EXISTS template_requirement_seeds (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    template_name TEXT NOT NULL,
    country TEXT,
    uic TEXT,
    assignment_mode TEXT NOT NULL DEFAULT 'required',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX IF NOT EXISTS template_requirement_seeds_scope_idx
    ON template_requirement_seeds (
        lower(trim(template_name)),
        coalesce(upper(trim(country)), ''),
        coalesce(upper(trim(uic)), '')
    );

INSERT INTO template_requirement_seeds (template_name, country, assignment_mode)
SELECT 'AK 385-1-E', 'KOREA, REPUBLIC OF', 'required'
WHERE NOT EXISTS (
    SELECT 1
    FROM template_requirement_seeds
    WHERE lower(trim(template_name)) = 'ak 385-1-e'
      AND coalesce(upper(trim(country)), '') = 'KOREA, REPUBLIC OF'
      AND coalesce(upper(trim(uic)), '') = ''
);
