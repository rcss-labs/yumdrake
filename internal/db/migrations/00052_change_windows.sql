-- +goose Up
-- A change window is a recurring span of the week in which runs of one
-- environment, or of every environment with one label, may start: on the listed
-- weekdays from start to end, wall-clock time in an IANA time zone. When at
-- least one enabled window applies to a run's environment, the run may leave
-- queued only while one of them is open; otherwise it waits with the reason
-- "outside change window". Windows do not apply to restores.
CREATE TABLE change_windows (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name        text        NOT NULL,
    environment text        NOT NULL DEFAULT '',
    label       text        NOT NULL DEFAULT '',
    -- 0 = Sunday .. 6 = Saturday, as schedules store them.
    weekdays    smallint[]  NOT NULL,
    -- HH:MM wall-clock time in timezone; end may be 24:00 and is after start.
    start_time  text        NOT NULL,
    end_time    text        NOT NULL,
    timezone    text        NOT NULL,
    enabled     boolean     NOT NULL DEFAULT true,
    created_by  bigint      NOT NULL REFERENCES users (id),
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT change_windows_name_check CHECK (char_length(name) BETWEEN 1 AND 100),
    CONSTRAINT change_windows_exactly_one_scope CHECK ((label <> '') <> (environment <> '')),
    CONSTRAINT change_windows_weekdays_check CHECK (
        cardinality(weekdays) BETWEEN 1 AND 7 AND weekdays <@ ARRAY[0, 1, 2, 3, 4, 5, 6]::smallint[]),
    CONSTRAINT change_windows_start_check CHECK (start_time ~ '^([01][0-9]|2[0-3]):[0-5][0-9]$'),
    CONSTRAINT change_windows_end_check CHECK (end_time ~ '^(([01][0-9]|2[0-3]):[0-5][0-9]|24:00)$'),
    CONSTRAINT change_windows_order_check CHECK (end_time > start_time),
    CONSTRAINT change_windows_timezone_check CHECK (timezone <> '')
);

-- An emergency start lets one queued run start outside its change windows. One
-- person asks, with a reason; a second, different person confirms. Only a
-- confirmed row lets the run start. Freezes still apply.
CREATE TABLE emergency_starts (
    run_id       bigint      PRIMARY KEY REFERENCES runs (id) ON DELETE CASCADE,
    requested_by bigint      NOT NULL REFERENCES users (id),
    reason       text        NOT NULL,
    requested_at timestamptz NOT NULL,
    confirmed_by bigint      REFERENCES users (id),
    confirmed_at timestamptz,
    CONSTRAINT emergency_starts_reason_check CHECK (char_length(reason) BETWEEN 1 AND 300),
    CONSTRAINT emergency_starts_confirmed_together CHECK ((confirmed_by IS NULL) = (confirmed_at IS NULL)),
    CONSTRAINT emergency_starts_second_person CHECK (confirmed_by IS NULL OR confirmed_by <> requested_by)
);

-- The orchestrator manages both; the runner has no privilege on either.
GRANT SELECT, INSERT, UPDATE, DELETE ON change_windows, emergency_starts TO yumdrake_orchestrator;

-- +goose Down
-- Runs waiting outside a window start at the next sweep once the tables are gone.
DROP TABLE emergency_starts;
DROP TABLE change_windows;
