-- Variables refer to each other: a service's to another's, as in ${{postgres.DATABASE_URL}}, or to the project's own, as in
-- ${{shared.LOG_LEVEL}}. A release's references are filled in as its deploy begins, and it keeps what they came to.

-- +goose Up
CREATE TABLE project_variables (
    environment_id uuid NOT NULL CONSTRAINT project_variables_environment_id_fkey REFERENCES environments (id) ON DELETE CASCADE,
    key text NOT NULL,
    -- Sealed
    value bytea NOT NULL,
    CONSTRAINT project_variables_pkey PRIMARY KEY (environment_id, key),
    CONSTRAINT project_variables_key_check CHECK (key ~ '^[A-Za-z_][A-Za-z0-9_]*$')
);
-- Every variable as the draft had them, with what each reference came to, as a sealed JSON object, when any refers to
-- another; NULL when none does, and variables has them. With it, variables is NULL until the release's deploy begins
ALTER TABLE releases ADD COLUMN draft_variables bytea;

-- +goose Down
-- Without the references, nothing can say what these would run with
UPDATE releases SET status = 'cancelled', finished_at = now() WHERE variables IS NULL AND status IN ('queued', 'deploying');
ALTER TABLE releases DROP COLUMN draft_variables;
DROP TABLE project_variables;
