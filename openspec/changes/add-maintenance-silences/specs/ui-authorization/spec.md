## MODIFIED Requirements

### Requirement: Roles and what they allow

When authorization is on, every `/api/v1` request except `GET /api/v1/me` SHALL need a
role taken from the configured capability. The role `viewer` SHALL allow `GET
/api/v1/targets`, `/peers`, `/routes`, `/sinks` and `/silences`. The role `editor` SHALL
allow everything `viewer` allows and also `POST`, `PUT` and `DELETE` on targets and
routes, `POST` and `DELETE` on silences, `POST /api/v1/validate`, `POST /api/v1/probe`
and `POST /api/v1/route-preview`.

#### Scenario: Viewer reads

- **WHEN** a caller with role `viewer` requests `GET /api/v1/targets`
- **THEN** the response is 200 with the monitor list

#### Scenario: Editor writes

- **WHEN** a caller with role `editor` sends a valid `POST /api/v1/targets`
- **THEN** the response is 201 and the monitor is created

#### Scenario: Viewer cannot silence

- **WHEN** a caller with role `viewer` sends a valid `POST /api/v1/silences`
- **THEN** the response is 403 and nothing is silenced

#### Scenario: Viewer lists silences

- **WHEN** a caller with role `viewer` requests `GET /api/v1/silences`
- **THEN** the response is 200
