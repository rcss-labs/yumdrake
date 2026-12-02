-- +goose Up
-- The plan runs on the runner and pins the ARN of each secret a run-code step
-- uses, so the runner reads the reference rows. The table holds ARNs, never a
-- value; the runner gets no write access (00023 gave that to the orchestrator).
GRANT SELECT ON secrets TO yumdrake_runner;

-- +goose Down
REVOKE SELECT ON secrets FROM yumdrake_runner;
