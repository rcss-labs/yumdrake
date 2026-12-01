-- +goose Up
-- A job's folder is pinned in job_sources.folder_id: the sync never changes it.
-- When the job file names another folder, the folder it names is kept here until
-- someone who may manage jobs in both folders accepts the move (an empty string
-- means nothing is pending). The orchestrator role already has table-wide
-- privileges on job_sources (00015), so the new column needs no grant.
ALTER TABLE job_sources ADD COLUMN pending_folder text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE job_sources DROP COLUMN pending_folder;
