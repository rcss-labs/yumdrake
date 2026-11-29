-- +goose Up
-- Labels are free-form: any ^[a-z][a-z0-9-]{0,31}$ label, or '' for "any".
-- The inline CHECK of 00004 is named grants_label_check by PostgreSQL.
-- freezes.label never had a fixed list (00008), so it needs no change.
ALTER TABLE grants DROP CONSTRAINT grants_label_check;
ALTER TABLE grants ADD CONSTRAINT grants_label_format
    CHECK (label = '' OR label ~ '^[a-z][a-z0-9-]{0,31}$');

-- +goose Down
-- Deletes nothing: it fails while a grant holds a label other than dev,
-- preprod or prod, so such grants must be removed first.
ALTER TABLE grants DROP CONSTRAINT grants_label_format;
ALTER TABLE grants ADD CONSTRAINT grants_label_check
    CHECK (label IN ('', 'dev', 'preprod', 'prod'));
