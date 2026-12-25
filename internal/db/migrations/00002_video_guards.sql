-- +goose Up

-- When a video actually started rendering. Only started videos count toward
-- a brief's spending cap, so one that failed before starting (say, its
-- vendor wasn't set up) doesn't use up the cap.
ALTER TABLE videos ADD COLUMN started_at timestamptz;
UPDATE videos SET started_at = created_at WHERE status IN ('running', 'done', 'failed');

-- At most one queued, running or finished video per script and vendor, so
-- queuing again never pays twice for the same video. Failed and skipped
-- videos don't count, so those can be tried again.
CREATE UNIQUE INDEX videos_one_active_per_script_vendor
    ON videos (script_id, vendor)
    WHERE status IN ('queued', 'running', 'done');

-- +goose Down
DROP INDEX videos_one_active_per_script_vendor;
ALTER TABLE videos DROP COLUMN started_at;
