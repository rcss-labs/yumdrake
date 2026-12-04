-- +goose Up
-- A job's on_failure steps are planned with the run but held back until the run
-- has failed: each step of a run says which phase it belongs to.
ALTER TABLE run_steps
    ADD COLUMN phase text NOT NULL DEFAULT 'run' CHECK (phase IN ('run', 'on_failure'));

-- failure_steps_started_at is when the run released its failure steps (the run
-- is then "running the steps for a run that failed or partly failed"). It is the
-- marker that makes the release happen once. restore_note says why an automatic
-- restore could not be created, in the words shown to people; empty when there
-- is nothing to say.
ALTER TABLE runs
    ADD COLUMN failure_steps_started_at timestamptz,
    ADD COLUMN restore_note             text NOT NULL DEFAULT '';

-- A restore that a failed run asks for by itself is made on the requester's
-- behalf, not through the web, the command line or a schedule. The constraint
-- is rebuilt from the values it lists now, so values other migrations added
-- are kept.
-- +goose StatementBegin
DO $$
DECLARE
    listed text[];
BEGIN
    SELECT array_agg(m[1] ORDER BY m[1]) INTO listed
    FROM pg_constraint c, regexp_matches(pg_get_constraintdef(c.oid), '''([^'']+)''', 'g') AS m
    WHERE c.conname = 'runs_via_check' AND c.conrelid = 'runs'::regclass;
    IF listed IS NULL THEN
        RAISE EXCEPTION 'runs_via_check not found';
    END IF;
    IF NOT ('on_failure' = ANY (listed)) THEN
        listed := array_append(listed, 'on_failure'::text);
    END IF;
    ALTER TABLE runs DROP CONSTRAINT runs_via_check;
    EXECUTE format('ALTER TABLE runs ADD CONSTRAINT runs_via_check CHECK (via IN (%s))',
        (SELECT string_agg(quote_literal(v), ', ') FROM unnest(listed) AS v));
END
$$;
-- +goose StatementEnd

-- +goose Down
UPDATE runs SET via = 'web' WHERE via = 'on_failure';
-- +goose StatementBegin
DO $$
DECLARE
    listed text[];
BEGIN
    SELECT array_agg(m[1] ORDER BY m[1]) INTO listed
    FROM pg_constraint c, regexp_matches(pg_get_constraintdef(c.oid), '''([^'']+)''', 'g') AS m
    WHERE c.conname = 'runs_via_check' AND c.conrelid = 'runs'::regclass;
    IF listed IS NULL THEN
        RAISE EXCEPTION 'runs_via_check not found';
    END IF;
    listed := array_remove(listed, 'on_failure');
    ALTER TABLE runs DROP CONSTRAINT runs_via_check;
    EXECUTE format('ALTER TABLE runs ADD CONSTRAINT runs_via_check CHECK (via IN (%s))',
        (SELECT string_agg(quote_literal(v), ', ') FROM unnest(listed) AS v));
END
$$;
-- +goose StatementEnd
ALTER TABLE runs DROP COLUMN restore_note, DROP COLUMN failure_steps_started_at;
ALTER TABLE run_steps DROP COLUMN phase;
