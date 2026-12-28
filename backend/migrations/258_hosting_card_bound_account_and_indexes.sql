-- Add bound_account_id to hosting.card, solidify usage_attribution partial indexes,
-- backfill 1:1 active card bindings to native Claude accounts, and stagger same-timestamp active cards.

DO $$
BEGIN
    IF to_regclass('hosting.usage_attribution') IS NOT NULL THEN
        CREATE INDEX IF NOT EXISTS usage_attribution_pending_idx
            ON hosting.usage_attribution (pending_reason, usage_log_id)
            WHERE status = 'pending';

        CREATE INDEX IF NOT EXISTS usage_attribution_assigned_null_usage_at_idx
            ON hosting.usage_attribution (card_id, usage_log_id)
            WHERE status = 'assigned' AND usage_at IS NULL;
    END IF;

    IF to_regclass('hosting.card') IS NOT NULL THEN
        ALTER TABLE hosting.card
            ADD COLUMN IF NOT EXISTS bound_account_id BIGINT REFERENCES public.accounts(id) ON DELETE SET NULL;

        CREATE INDEX IF NOT EXISTS card_bound_account_idx
            ON hosting.card (bound_account_id)
            WHERE bound_account_id IS NOT NULL;

        -- 1:1 idempotent backfill of bound_account_id for active unexpired cards
        IF to_regclass('public.accounts') IS NOT NULL
           AND to_regclass('public.account_groups') IS NOT NULL
           AND to_regclass('public.groups') IS NOT NULL
           AND to_regclass('public.user_allowed_groups') IS NOT NULL THEN
            WITH unbound_cards AS (
                SELECT
                    c.card_id,
                    c.user_id,
                    ROW_NUMBER() OVER (PARTITION BY c.user_id ORDER BY c.ordinal ASC, c.card_id ASC) AS rn
                FROM hosting.card c
                WHERE c.expires_at IS NOT NULL
                  AND c.expires_at > NOW()
                  AND c.bound_account_id IS NULL
            ),
            available_accounts AS (
                SELECT
                    user_id,
                    account_id,
                    ROW_NUMBER() OVER (PARTITION BY user_id ORDER BY account_id ASC) AS rn
                FROM (
                    SELECT DISTINCT
                        uag.user_id,
                        a.id AS account_id
                    FROM public.user_allowed_groups uag
                    JOIN public.groups g
                      ON g.id = uag.group_id
                     AND g.subscription_type = 'hosting'
                     AND g.status = 'active'
                     AND g.deleted_at IS NULL
                    JOIN public.account_groups ag
                      ON ag.group_id = g.id
                    JOIN public.accounts a
                      ON a.id = ag.account_id
                     AND a.platform = 'anthropic'
                     AND a.type IN ('oauth', 'setup-token')
                     AND a.deleted_at IS NULL
                    WHERE NOT EXISTS (
                        SELECT 1
                        FROM hosting.card existing
                        WHERE existing.bound_account_id = a.id
                          AND existing.expires_at IS NOT NULL
                          AND existing.expires_at > NOW()
                    )
                ) dedup
            )
            UPDATE hosting.card c
               SET bound_account_id = aa.account_id
              FROM unbound_cards uc
              JOIN available_accounts aa
                ON aa.user_id = uc.user_id
               AND aa.rn = uc.rn
             WHERE c.card_id = uc.card_id
               AND c.bound_account_id IS NULL;
        END IF;

        -- Deterministic 10-30 min stagger for unexpired active cards sharing identical (user_id, effective_at, expires_at).
        -- Keeps the lowest ordinal card unchanged; skips any card with an assigned attribution earlier than new_effective_at.
        IF to_regclass('hosting.usage_attribution') IS NOT NULL
           AND to_regclass('public.usage_logs') IS NOT NULL THEN
            WITH ranked AS (
                SELECT
                    c.card_id,
                    c.user_id,
                    c.ordinal,
                    c.effective_at,
                    c.expires_at,
                    ROW_NUMBER() OVER (
                        PARTITION BY c.user_id, c.effective_at, c.expires_at
                        ORDER BY c.ordinal ASC, c.card_id ASC
                    ) AS rn
                FROM hosting.card c
                WHERE c.expires_at IS NOT NULL
                  AND c.expires_at > NOW()
            ),
            steps AS (
                SELECT
                    r.card_id,
                    r.user_id,
                    r.effective_at,
                    r.expires_at,
                    r.rn,
                    CASE
                        WHEN r.rn = 1 THEN 0::BIGINT
                        ELSE (600 + ((ABS(card_id * 2654435761)) % 1201))::BIGINT
                    END AS step_secs
                FROM ranked r
            ),
            staggered AS (
                SELECT
                    s.card_id,
                    s.rn,
                    s.effective_at + make_interval(secs => SUM(s.step_secs) OVER (
                        PARTITION BY s.user_id, s.effective_at, s.expires_at
                        ORDER BY s.rn ASC
                        ROWS BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW
                    )) AS new_effective_at,
                    s.expires_at + make_interval(secs => SUM(s.step_secs) OVER (
                        PARTITION BY s.user_id, s.effective_at, s.expires_at
                        ORDER BY s.rn ASC
                        ROWS BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW
                    )) AS new_expires_at
                FROM steps s
            )
            UPDATE hosting.card c
               SET effective_at = st.new_effective_at,
                   expires_at = st.new_expires_at
              FROM staggered st
             WHERE c.card_id = st.card_id
               AND st.rn >= 2
               AND NOT EXISTS (
                   SELECT 1
                   FROM hosting.usage_attribution ua
                   LEFT JOIN public.usage_logs ul ON ul.id = ua.usage_log_id
                   WHERE ua.card_id = st.card_id
                     AND ua.status = 'assigned'
                     AND COALESCE(ua.usage_at, ul.created_at) < st.new_effective_at
               );
        END IF;
    END IF;
END $$;
