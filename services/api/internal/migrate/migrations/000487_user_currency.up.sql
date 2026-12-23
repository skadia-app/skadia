-- Currency offered for new amounts. Without one the user chooses each time;
-- recorded amounts keep their own currency.
ALTER TABLE users
    ADD COLUMN IF NOT EXISTS currency text;

ALTER TABLE users
    DROP CONSTRAINT IF EXISTS users_currency_format_chk,
    ADD CONSTRAINT users_currency_format_chk CHECK (currency ~ '^[A-Z]{3}$');
