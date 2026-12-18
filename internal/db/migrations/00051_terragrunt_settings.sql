-- +goose Up
-- Admin, Terragrunt: one row. The runner reads it, because a run's plan is
-- made on the runner; it holds no credentials (a task runs with the task role
-- of its run location).
CREATE TABLE terragrunt_settings (
    id                       smallint    PRIMARY KEY DEFAULT 1,
    image                    text        NOT NULL DEFAULT '',
    other_images             text[]      NOT NULL DEFAULT '{}',
    run_locations            text[]      NOT NULL DEFAULT '{}',
    plan_timeout_seconds     integer     NOT NULL,
    approval_timeout_seconds integer     NOT NULL,
    apply_timeout_seconds    integer     NOT NULL,
    max_parallelism          integer     NOT NULL,
    plan_retention           text        NOT NULL,
    updated_at               timestamptz NOT NULL DEFAULT now(),
    updated_by               text        NOT NULL DEFAULT '',
    CONSTRAINT terragrunt_settings_one_row CHECK (id = 1),
    CONSTRAINT terragrunt_settings_retention CHECK (plan_retention IN ('run', 'leg')),
    CONSTRAINT terragrunt_settings_parallelism CHECK (max_parallelism BETWEEN 1 AND 64)
);

GRANT SELECT, INSERT, UPDATE, DELETE ON terragrunt_settings TO yumdrake_orchestrator;
GRANT SELECT ON terragrunt_settings TO yumdrake_runner;

-- +goose Down
DROP TABLE terragrunt_settings;
