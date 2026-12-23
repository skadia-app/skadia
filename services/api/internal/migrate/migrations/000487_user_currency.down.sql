ALTER TABLE users
    DROP CONSTRAINT IF EXISTS users_currency_format_chk,
    DROP COLUMN IF EXISTS currency;
