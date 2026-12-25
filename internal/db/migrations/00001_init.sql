-- +goose Up

-- AI creator personas we run.
CREATE TABLE creators (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name            text        NOT NULL UNIQUE CHECK (name <> ''),
    niche           text        NOT NULL CHECK (niche <> ''),
    voice           text        NOT NULL DEFAULT '',
    look            text        NOT NULL DEFAULT '',
    -- Per-vendor choices (voice ids, face image, size). Never API keys.
    vendor_settings jsonb       NOT NULL DEFAULT '{}',
    active          boolean     NOT NULL DEFAULT true,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE clients (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name       text        NOT NULL UNIQUE CHECK (name <> ''),
    category   text        NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now()
);

-- One piece of work for a client: a product, its facts and the deliverables.
CREATE TABLE briefs (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    client_id    bigint        NOT NULL REFERENCES clients (id),
    creator_id   bigint        NOT NULL REFERENCES creators (id),
    product      text          NOT NULL CHECK (product <> ''),
    facts        text[]        NOT NULL DEFAULT '{}',
    variants     int           NOT NULL CHECK (variants BETWEEN 1 AND 20),
    seconds      int           NOT NULL CHECK (seconds BETWEEN 5 AND 90),
    aspect_ratio text          NOT NULL CHECK (aspect_ratio IN ('9:16', '1:1', '16:9')),
    -- Spending cap for this brief's videos; 0 means no cap.
    max_usd      numeric(12,4) NOT NULL DEFAULT 0 CHECK (max_usd >= 0),
    status       text          NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'done')),
    created_at   timestamptz   NOT NULL DEFAULT now(),
    updated_at   timestamptz   NOT NULL DEFAULT now()
);
CREATE INDEX briefs_client_id ON briefs (client_id);

-- The only product claims scripts may use, as the client approved them.
CREATE TABLE claims (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    brief_id    bigint      NOT NULL REFERENCES briefs (id) ON DELETE CASCADE,
    code        text        NOT NULL CHECK (code <> ''),
    text        text        NOT NULL CHECK (text <> ''),
    approved_by text        NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL DEFAULT now(),
    UNIQUE (brief_id, code)
);

CREATE TABLE scripts (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    brief_id    bigint      NOT NULL REFERENCES briefs (id) ON DELETE CASCADE,
    hook        text        NOT NULL,
    body        text        NOT NULL,
    cta         text        NOT NULL DEFAULT '',
    claim_codes text[]      NOT NULL DEFAULT '{}',
    -- Who wrote it: claude, template (no-cost stand-in) or manual.
    source      text        NOT NULL CHECK (source IN ('claude', 'template', 'manual')),
    -- Rule-check problems; a script with any is not usable.
    problems    text[]      NOT NULL DEFAULT '{}',
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX scripts_brief_id ON scripts (brief_id);

CREATE TABLE videos (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    script_id    bigint        NOT NULL REFERENCES scripts (id) ON DELETE CASCADE,
    vendor       text          NOT NULL,
    model        text          NOT NULL DEFAULT '',
    status       text          NOT NULL DEFAULT 'queued'
                               CHECK (status IN ('queued', 'running', 'done', 'failed', 'skipped')),
    estimate_usd numeric(12,4) NOT NULL DEFAULT 0,
    cost_usd     numeric(12,4) NOT NULL DEFAULT 0,
    file_path    text          NOT NULL DEFAULT '',
    error        text          NOT NULL DEFAULT '',
    created_at   timestamptz   NOT NULL DEFAULT now(),
    finished_at  timestamptz
);
CREATE INDEX videos_script_id ON videos (script_id);

-- Who approved or rejected what, and which claims were in force at the time.
-- Rows can be added but never changed or removed.
CREATE TABLE approvals (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    subject_type    text        NOT NULL CHECK (subject_type IN ('script', 'video')),
    subject_id      bigint      NOT NULL,
    decision        text        NOT NULL CHECK (decision IN ('approved', 'rejected')),
    reviewer        text        NOT NULL CHECK (reviewer <> ''),
    note            text        NOT NULL DEFAULT '',
    claims_snapshot jsonb       NOT NULL DEFAULT '[]',
    created_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX approvals_subject ON approvals (subject_type, subject_id);

-- +goose StatementBegin
CREATE FUNCTION approvals_append_only() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'approvals is append-only: % is not allowed', TG_OP;
END
$$;
-- +goose StatementEnd

CREATE TRIGGER approvals_no_change
    BEFORE UPDATE OR DELETE ON approvals
    FOR EACH ROW EXECUTE FUNCTION approvals_append_only();
CREATE TRIGGER approvals_no_truncate
    BEFORE TRUNCATE ON approvals
    FOR EACH STATEMENT EXECUTE FUNCTION approvals_append_only();

-- +goose Down
DROP TABLE approvals;
DROP FUNCTION approvals_append_only();
DROP TABLE videos;
DROP TABLE scripts;
DROP TABLE claims;
DROP TABLE briefs;
DROP TABLE clients;
DROP TABLE creators;
