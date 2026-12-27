# Changelog

## [1.3.1] - 2026-12-28

### Fixed
-Fixed an issue with id colums in the database causing forms to no be removed or archived.

## [1.3.0] - 2026-12-26

### Added

- Added Core and Local DocuSeal catalog scopes, UIC-managed optional forms, and locked country or UIC requirements.
- Imported authoritative UIC location data and locked AK 385-1-E for every UIC in Korea, Republic of.

### Fixed

- Hardened session lifetime, CSRF protection, DocuSeal download origins, webhook replay handling, and commander assignment.
- Upgraded the backend to Go 1.26 and `golang.org/x/crypto` v0.56.0.

## [1.2.0] - 2026-12-03

### Added

- Added encrypted commander signature enrollment with explicit consent and commander-only access.
- Prefill Commander Name, Grade, and an enrolled Commander Signature when a commander claims a DocuSeal submission while retaining per-document review and completion.

## [1.1.1] - 2026-10-14

### Fixed

- Archive active submissions when a user's identity UIC changes, preventing prior-unit work from appearing in the new unit.
- Restrict all user-facing submission access, including downloads and pending-status refreshes, to the user's current UIC.

## [1.1.0] - 2026-10-14

### Added

- Restored temporary Moodle signed-launch compatibility, selected explicitly with `AUTH_PROVIDER=moodle`.
- Preserved Keycloak OIDC mode, selected explicitly with `AUTH_PROVIDER=keycloak`.

## [1.0.1] - 2026-10-14

### Fixed

- Restricted Unit Forms submissions and completion calculations to the viewing user's UIC, hiding mismatched and unassigned historical submissions.

### Added

- Added regression coverage for cross-UIC submission filtering.
