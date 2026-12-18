-- +goose Up
-- Admin, Helm: the settings row, the EKS clusters each run location may use,
-- and the private chart repositories. The settings and clusters hold no
-- credentials: a task runs with the task role of its run location. A
-- repository's password is encrypted with the purpose "helm-repository" and
-- never returned by the API.
CREATE TABLE helm_settings (
    id                       smallint    PRIMARY KEY DEFAULT 1,
    image                    text        NOT NULL DEFAULT '',
    helm_version             text        NOT NULL DEFAULT '',
    diff_version             text        NOT NULL DEFAULT '',
    diff_timeout_seconds     integer     NOT NULL CHECK (diff_timeout_seconds > 0),
    approval_timeout_seconds integer     NOT NULL CHECK (approval_timeout_seconds > 0),
    helm_timeout_seconds     integer     NOT NULL CHECK (helm_timeout_seconds > 0),
    updated_at               timestamptz NOT NULL DEFAULT now(),
    updated_by               text        NOT NULL DEFAULT '',
    CONSTRAINT helm_settings_one_row CHECK (id = 1)
);

-- One row per (run location, cluster) a helm step may name.
CREATE TABLE helm_clusters (
    run_location text NOT NULL,
    cluster      text NOT NULL,
    PRIMARY KEY (run_location, cluster)
);

-- name: what job files refer to; lower case letters, digits and hyphens.
-- url: https://... (a classic chart repository) or oci://host[/path] (a registry).
-- password_ciphertext: the password, encrypted with the purpose "helm-repository".
-- password_hint: the last four characters of the password, shown masked.
-- version: grows with every edit; an edit names the version it read.
CREATE TABLE helm_repositories (
    id                  bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name                text        NOT NULL UNIQUE CHECK (name ~ '^[a-z0-9][a-z0-9-]{0,62}$'),
    url                 text        NOT NULL UNIQUE CHECK (url <> ''),
    username            text        NOT NULL DEFAULT '',
    password_ciphertext bytea       NOT NULL,
    password_hint       text        NOT NULL DEFAULT '',
    version             bigint      NOT NULL DEFAULT 1,
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now()
);

GRANT SELECT, INSERT, UPDATE, DELETE ON helm_settings, helm_clusters, helm_repositories TO yumdrake_orchestrator;
-- The runner plans helm steps from these tables and decrypts a repository's password for the task.
GRANT SELECT ON helm_settings, helm_clusters, helm_repositories TO yumdrake_runner;

-- +goose Down
DROP TABLE helm_repositories;
DROP TABLE helm_clusters;
DROP TABLE helm_settings;
