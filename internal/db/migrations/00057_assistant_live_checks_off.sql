-- +goose Up
-- The live AWS checks of the assistant (health, stopped tasks, logs) read application logs and ECS/Lambda state, so
-- the tool category live_aws starts off. A stored assistant document that already has switches gets it added to
-- features.categories_off; one without switches reads the default, which includes it. A document that lists it
-- already is left alone.
UPDATE instance_settings
SET value = jsonb_set(
        value,
        '{features,categories_off}',
        CASE WHEN jsonb_typeof(value #> '{features,categories_off}') = 'array'
             THEN value #> '{features,categories_off}'
             ELSE '[]'::jsonb END || '["live_aws"]'::jsonb),
    updated_at = now()
WHERE key = 'assistant'
  AND jsonb_typeof(value -> 'features') = 'object'
  AND NOT (CASE WHEN jsonb_typeof(value #> '{features,categories_off}') = 'array'
                THEN value #> '{features,categories_off}'
                ELSE '[]'::jsonb END) ? 'live_aws';

-- +goose Down
UPDATE instance_settings
SET value = jsonb_set(
        value,
        '{features,categories_off}',
        COALESCE((SELECT jsonb_agg(item) FROM jsonb_array_elements(value #> '{features,categories_off}') AS item
                  WHERE item <> '"live_aws"'::jsonb), '[]'::jsonb)),
    updated_at = now()
WHERE key = 'assistant'
  AND jsonb_typeof(value #> '{features,categories_off}') = 'array';
