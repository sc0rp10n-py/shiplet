-- The last commit whose .env files were compared with the stored values. The
-- next deploy applies only what changed in the files since then.
ALTER TABLE environments ADD COLUMN env_sync_sha TEXT NOT NULL DEFAULT '';
