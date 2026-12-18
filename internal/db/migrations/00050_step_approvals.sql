-- +goose Up
-- Approvals asked for in the middle of a run: by an approval step, or by a step
-- that pauses between its plan and its change (terraducktel-apply,
-- terragrunt-apply, ecr-promote's scan) through internal/approval. Job-level
-- approvals before a run starts stay in approvals.
--
-- A leg opens a request once per key: (leg_id, key) is how a later attempt of
-- the same leg finds it again. The runner opens requests and may end its own
-- as cancelled; the orchestrator expires them; people's decisions, the Slack messages and the
-- audit are the orchestrator's.
CREATE TABLE step_approvals (
    id              bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    run_id          bigint      NOT NULL REFERENCES runs (id) ON DELETE CASCADE,
    leg_id          bigint      NOT NULL REFERENCES legs (id) ON DELETE CASCADE,
    key             text        NOT NULL CHECK (key <> ''),
    step_name       text        NOT NULL,
    title           text        NOT NULL DEFAULT '',
    summary         text        NOT NULL DEFAULT '',
    link            text        NOT NULL DEFAULT '',
    -- Who may approve (spec.Approvers): group names and lower-cased emails.
    approver_groups text[]      NOT NULL DEFAULT '{}',
    approver_users  text[]      NOT NULL DEFAULT '{}',
    required        integer     NOT NULL DEFAULT 1 CHECK (required BETWEEN 1 AND 10),
    -- The person who started the run: never counts as an approver.
    requested_by    bigint      NOT NULL REFERENCES users (id),
    requested_at    timestamptz NOT NULL DEFAULT now(),
    expires_at      timestamptz NOT NULL,
    state           text        NOT NULL DEFAULT 'open'
        CHECK (state IN ('open', 'approved', 'rejected', 'expired', 'cancelled')),
    decided_at      timestamptz,
    -- [{"user_id":..,"email":..,"name":..}]: who approved, or who rejected.
    decided_by      jsonb       NOT NULL DEFAULT '[]',
    -- The rejecter's or last approver's comment, or why it was cancelled.
    comment         text        NOT NULL DEFAULT '',
    -- When the orchestrator queued the "approval requested" message; NULL until then.
    announced_at    timestamptz,
    UNIQUE (leg_id, key)
);
CREATE INDEX step_approvals_run_id_idx ON step_approvals (run_id, id);
CREATE INDEX step_approvals_open_idx ON step_approvals (expires_at) WHERE state = 'open';

-- One row per person who decided; a person decides once.
CREATE TABLE step_approval_votes (
    approval_id bigint      NOT NULL REFERENCES step_approvals (id) ON DELETE CASCADE,
    user_id     bigint      NOT NULL REFERENCES users (id),
    decision    text        NOT NULL CHECK (decision IN ('approved', 'rejected')),
    comment     text        NOT NULL DEFAULT '',
    at          timestamptz NOT NULL,
    PRIMARY KEY (approval_id, user_id)
);

GRANT SELECT, INSERT, UPDATE, DELETE ON step_approvals, step_approval_votes TO yumdrake_orchestrator;
-- The runner opens its leg's requests and may end them as cancelled; it never
-- sees the votes. UPDATE is granted by column, and the trigger below limits the
-- values: a runner that is compromised cannot insert a request that is already
-- approved, nor approve one.
GRANT SELECT, INSERT ON step_approvals TO yumdrake_runner;
GRANT UPDATE (state, comment, decided_at) ON step_approvals TO yumdrake_runner;

-- +goose StatementBegin
CREATE FUNCTION step_approvals_runner_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF current_user <> 'yumdrake_runner' THEN
        RETURN NEW;
    END IF;
    IF TG_OP = 'INSERT' THEN
        IF NEW.state <> 'open' OR NEW.decided_by <> '[]'::jsonb OR NEW.decided_at IS NOT NULL OR NEW.announced_at IS NOT NULL THEN
            RAISE EXCEPTION 'the runner may only open a step approval: it cannot insert one that is decided or announced'
                USING ERRCODE = 'insufficient_privilege';
        END IF;
    ELSIF OLD.state <> 'open' OR NEW.state <> 'cancelled' THEN
        RAISE EXCEPTION 'the runner may only cancel an open step approval'
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER step_approvals_runner_guard
    BEFORE INSERT OR UPDATE ON step_approvals
    FOR EACH ROW EXECUTE FUNCTION step_approvals_runner_guard();

-- +goose Down
DROP TABLE step_approval_votes;
DROP TRIGGER step_approvals_runner_guard ON step_approvals;
DROP FUNCTION step_approvals_runner_guard();
DROP TABLE step_approvals;
