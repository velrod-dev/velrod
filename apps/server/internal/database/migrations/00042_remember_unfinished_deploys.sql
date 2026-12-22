-- What a deploy leaves unfinished outlives its job: how far its pre-deploy command got, so no later try runs it twice, and
-- whether the cluster may not have a service's live release, so a release that puts it back is deployed.

-- +goose Up
-- NULL until a try runs the release's pre-deploy command, then started, then finished once it ended well
ALTER TABLE releases ADD COLUMN pre_deploy text CONSTRAINT releases_pre_deploy_check CHECK (pre_deploy IN ('started', 'finished'));
-- Set as a deploy begins to change the cluster, and as rolling its upgrade back does, until it has the live release again
ALTER TABLE service_settings ADD COLUMN astray boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE service_settings DROP COLUMN astray;
ALTER TABLE releases DROP COLUMN pre_deploy;
