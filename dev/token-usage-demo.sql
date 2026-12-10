-- Import this into a fresh local SQLite database after the app has initialized
-- and an administrator has completed the first-run setup.
BEGIN;

INSERT INTO tokens (id, user_id, "key", name, status, created_time, expired_time, "group")
SELECT 900000001, id, 'demo_token_usage_production_9e5d63b51d87', 'Preview Production', 1,
       CAST(strftime('%s', 'now') AS INTEGER), -1, 'default'
FROM users
ORDER BY id
LIMIT 1;

INSERT INTO tokens (id, user_id, "key", name, status, created_time, expired_time, "group")
SELECT 900000002, id, 'demo_token_usage_legacy_4c68717b217a', 'Preview Legacy', 1,
       CAST(strftime('%s', 'now') AS INTEGER), -1, 'default'
FROM users
ORDER BY id
LIMIT 1;

UPDATE tokens
SET deleted_at = strftime('%Y-%m-%d %H:%M:%f', 'now')
WHERE id = 900000002;

WITH RECURSIVE days(day) AS (
    VALUES (0)
    UNION ALL
    SELECT day + 1 FROM days WHERE day < 13
),
owner AS (
    SELECT id, username FROM users ORDER BY id LIMIT 1
),
samples(token_id, token_name, day_count, prompt_base, completion_base, prompt_step, completion_step) AS (
    VALUES
        (900000001, 'Preview Production', 14, 12000, 2400, 700, 120),
        (900000002, 'Preview Legacy', 8, 6000, 1200, 350, 80),
        (900000003, 'Removed Preview Key', 6, 1500, 300, 80, 30),
        (0, '', 10, 1000, 250, 50, 20)
)
INSERT INTO logs (
    user_id, username, token_id, token_name, created_at, type,
    prompt_tokens, completion_tokens, request_id
)
SELECT
    owner.id,
    owner.username,
    samples.token_id,
    samples.token_name,
    CAST(strftime('%s', 'now') AS INTEGER) - days.day * 86400,
    2,
    samples.prompt_base + days.day * samples.prompt_step,
    samples.completion_base + days.day * samples.completion_step,
    'token-usage-demo-' || samples.token_id || '-' || days.day
FROM owner
CROSS JOIN samples
CROSS JOIN days
WHERE days.day < samples.day_count;

COMMIT;
