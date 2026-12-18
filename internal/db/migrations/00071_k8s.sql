-- +goose Up
-- Admin, Helm: the exact kubectl version the k8s-* steps check the image has.
-- The k8s-* steps fail their plan when the image's kubectl is another version;
-- "" leaves them unconfigured. Helm does not use it.
ALTER TABLE helm_settings ADD COLUMN kubectl_version text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE helm_settings DROP COLUMN kubectl_version;
