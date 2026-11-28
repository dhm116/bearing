-- Mappings and derives rules (ADR 13): dated records shaped like
-- identity_link, one row per id and version. Written by PutMappings; every
-- statement is idempotent.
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
    author        VARCHAR NOT NULL,   -- who decided: settings for the settings file
    justification VARCHAR NOT NULL,
    valid_from    TIMESTAMPTZ NOT NULL,
    valid_to      TIMESTAMPTZ,        -- NULL while in force; set when a new version supersedes it
    PRIMARY KEY (id, version)
);
