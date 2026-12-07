-- Mappings and derives rules (ADR 13): dated records shaped like
-- identity_link. An id and version name one body for good; a version has a
-- row each time it is put in force, so one ended and restored is two rows.
-- Every statement is idempotent.
CREATE TABLE IF NOT EXISTS mapping (
    id            VARCHAR NOT NULL,
    version       BIGINT NOT NULL,    -- Go int
    subject       VARCHAR NOT NULL,   -- a stored term name
    predicate     VARCHAR NOT NULL,   -- broader, exact_match, close_match or derives
    object        VARCHAR NOT NULL,   -- a stored term name; for derives, the relation it makes
    target_kind   VARCHAR,            -- derives only: the kind of the record the fact points at
    key_template  VARCHAR,            -- derives only: renders that record's key
    guess         BOOLEAN NOT NULL,   -- derives only: its facts are proposed
    status        VARCHAR NOT NULL,   -- asserted or proposed
    author        VARCHAR NOT NULL,   -- who wrote it: settings for the settings file
    justification VARCHAR NOT NULL,
    valid_from    TIMESTAMPTZ NOT NULL,
    valid_to      TIMESTAMPTZ,        -- NULL while open; set when superseded, decided on or dropped from the settings
    PRIMARY KEY (id, version, status, valid_from) -- accepting at the instant a proposal arrived opens a second row
);

-- Every decision on a mapping: a person's (its event ID, so a replayed event
-- changes nothing) or the settings' at boot. Q3 lists them.
CREATE TABLE IF NOT EXISTS mapping_decision (
    id         VARCHAR PRIMARY KEY,
    mapping_id VARCHAR NOT NULL,
    version    BIGINT NOT NULL,
    decision   VARCHAR NOT NULL,      -- accept, reject, end or assert
    actor      VARCHAR NOT NULL,
    reason     VARCHAR NOT NULL,
    decided_at TIMESTAMPTZ NOT NULL
);
