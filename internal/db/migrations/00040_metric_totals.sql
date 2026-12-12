-- +goose Up
-- Durable totals behind the Prometheus counters and the run-duration
-- histogram. The orchestrator adds to a row in the transaction of the event it
-- counts, so every replica reports the same values and a restart loses
-- nothing. The runner role has no grant: runners never write or read totals.
CREATE TABLE metric_totals (
    name        text             NOT NULL,
    kind        text             NOT NULL DEFAULT '',
    state       text             NOT NULL DEFAULT '',
    environment text             NOT NULL DEFAULT '',
    le          double precision NOT NULL DEFAULT 0,
    value       double precision NOT NULL DEFAULT 0,
    PRIMARY KEY (name, kind, state, environment, le)
);

GRANT SELECT, INSERT, UPDATE ON metric_totals TO yumdrake_orchestrator;

-- +goose Down
DROP TABLE metric_totals;
