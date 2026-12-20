-- Projects hold services that belong together, each running in its environments: an environment is a namespace on a
-- cluster, which Velrod made for it. Every project has one, production, for now. A project lives while it has an
-- environment, so a cluster deleted from Velrod takes its projects with it, while their apps run on as the cluster
-- does. project_visits keeps when each person last opened each project, which Recent projects go by.

-- +goose Up
CREATE TABLE projects (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    -- Kept as typed; uniqueness ignores case
    name text NOT NULL,
    description text NOT NULL DEFAULT '',
    created_by uuid CONSTRAINT projects_created_by_fkey REFERENCES users (id) ON DELETE SET NULL,
    created_by_name text,
    created_at timestamptz NOT NULL DEFAULT now(),
    -- Set while Velrod deletes the project's namespaces, once it has; problem says why its latest try failed
    deleting boolean NOT NULL DEFAULT false,
    problem text,
    CONSTRAINT projects_name_check CHECK (btrim(name) <> '')
);
CREATE UNIQUE INDEX projects_name_key ON projects (lower(name));

CREATE TABLE environments (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    project_id uuid NOT NULL CONSTRAINT environments_project_id_fkey REFERENCES projects (id) ON DELETE CASCADE,
    name text NOT NULL,
    cluster_id uuid NOT NULL CONSTRAINT environments_cluster_id_fkey REFERENCES clusters (id) ON DELETE CASCADE,
    namespace text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT environments_project_id_name_key UNIQUE (project_id, name),
    CONSTRAINT environments_cluster_id_namespace_key UNIQUE (cluster_id, namespace),
    CONSTRAINT environments_namespace_check CHECK (namespace ~ '^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$')
);
CREATE INDEX environments_cluster_id_idx ON environments (cluster_id);

-- +goose StatementBegin
CREATE FUNCTION delete_project_without_environments() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM projects p WHERE p.id = OLD.project_id AND NOT EXISTS (SELECT 1 FROM environments e WHERE e.project_id = p.id);
    RETURN NULL;
END
$$;
-- +goose StatementEnd

-- A project goes with its last environment, as when its cluster is deleted from Velrod
CREATE TRIGGER environments_delete_project AFTER DELETE ON environments
    FOR EACH ROW EXECUTE FUNCTION delete_project_without_environments();

CREATE TABLE project_visits (
    user_id uuid NOT NULL CONSTRAINT project_visits_user_id_fkey REFERENCES users (id) ON DELETE CASCADE,
    project_id uuid NOT NULL CONSTRAINT project_visits_project_id_fkey REFERENCES projects (id) ON DELETE CASCADE,
    visited_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT project_visits_pkey PRIMARY KEY (user_id, project_id)
);
CREATE INDEX project_visits_project_id_idx ON project_visits (project_id);

-- +goose Down
DROP TABLE project_visits;
DROP TRIGGER environments_delete_project ON environments;
DROP FUNCTION delete_project_without_environments();
DROP TABLE environments;
DROP TABLE projects;
