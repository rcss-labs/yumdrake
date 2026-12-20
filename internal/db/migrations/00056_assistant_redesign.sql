-- +goose Up
-- The assistant redesign.
--
-- priced: false while no price of the request's model was known when it was booked, so its cost is 0 for now. The
-- price refresh fills the cost in once a price arrives and sets priced back to true. Rows that exist already were
-- booked from typed prices, so they count as priced.
-- feedback: the person's rating of the answer, 1 (helpful) or -1 (not helpful); null when not rated.
-- opened_at: when the person first opened the card to review it, set once.
ALTER TABLE assistant_requests
    ADD COLUMN priced boolean NOT NULL DEFAULT true,
    ADD COLUMN feedback smallint CHECK (feedback IN (-1, 1));
ALTER TABLE assistant_cards ADD COLUMN opened_at timestamptz;

-- +goose Down
ALTER TABLE assistant_cards DROP COLUMN opened_at;
ALTER TABLE assistant_requests DROP COLUMN feedback, DROP COLUMN priced;
