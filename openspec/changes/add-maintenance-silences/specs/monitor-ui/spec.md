## ADDED Requirements

### Requirement: Silence control

Every monitor row, from the config file or the UI, SHALL offer editors a Silence control
that asks for a duration (1h, 2h, 4h, 8h or 24h) and a required reason and posts the
silence. A silenced row SHALL show when the silence ends, who set it and why, and offer
editors an End silence control. The state column SHALL keep showing the real state.

#### Scenario: Silence a YAML monitor

- **WHEN** an editor silences YAML monitor `web` for 2h with reason `kernel upgrade`
- **THEN** the row shows that `web` is silenced, by whom, the reason and the end time,
  without a page reload

#### Scenario: End a silence from the UI

- **WHEN** an editor uses End silence on a silenced row
- **THEN** the silence note disappears from the row

#### Scenario: Silenced and down

- **WHEN** a silenced monitor goes DOWN
- **THEN** its row shows `DOWN` and the silence note

#### Scenario: Reason is text

- **WHEN** a silence reason contains HTML markup
- **THEN** the row shows the markup as text and the page runs no script from it

#### Scenario: Refused silence

- **WHEN** a silence is refused with 422
- **THEN** the dialog shows the error next to the field it names and stays open

## MODIFIED Requirements

### Requirement: Role-aware controls

When the UI loads, it SHALL request `GET /api/v1/me` and adapt to the `role` it returns.
For `editor` the UI SHALL behave as it does with authorization off. For `viewer` it SHALL
list monitors, routes, sinks and silences and SHALL hide or disable Add, Edit, Delete,
Save, Silence and End silence controls. The UI SHALL show the caller's login, or node name
for a tagged node, and role.

#### Scenario: Viewer sees a read-only list

- **WHEN** a `viewer` opens the UI
- **THEN** the monitor list shows and there is no Add control

#### Scenario: Editor unchanged

- **WHEN** an `editor` opens the UI
- **THEN** Add, Edit and Delete work as with authorization off

#### Scenario: Viewer sees silences but cannot change them

- **WHEN** a `viewer` opens the UI while `web` is silenced
- **THEN** `web`'s row shows the silence note and there is no Silence or End silence
  control
