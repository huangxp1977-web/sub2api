-- Add usage_at to hosting.usage_attribution so requests admitted within a card's
-- validity interval can settle atomically as assigned even if completion crosses
-- card.expires_at, without modifying public.usage_logs.created_at.
-- Guarded with to_regclass so fresh databases without the hosting schema migrate cleanly.
DO $$
BEGIN
    IF to_regclass('hosting.usage_attribution') IS NOT NULL THEN
        ALTER TABLE hosting.usage_attribution
            ADD COLUMN IF NOT EXISTS usage_at TIMESTAMPTZ;

        CREATE INDEX IF NOT EXISTS usage_attribution_assigned_card_usage_at_idx
            ON hosting.usage_attribution (card_id, usage_at)
            WHERE status = 'assigned' AND usage_at IS NOT NULL;

        UPDATE hosting.usage_attribution a
        SET usage_at = u.created_at
        FROM public.usage_logs u
        WHERE a.usage_log_id = u.id
          AND a.status = 'assigned'
          AND a.usage_at IS NULL;

        CREATE OR REPLACE FUNCTION hosting.check_usage_attribution() RETURNS trigger
        LANGUAGE plpgsql AS $fn$
        DECLARE
            source_user bigint;
            source_time timestamptz;
            effective_time timestamptz;
            target hosting.card%ROWTYPE;
        BEGIN
            IF NEW.status = 'assigned' AND NEW.card_id IS NOT NULL THEN
                SELECT user_id, created_at INTO STRICT source_user, source_time
                FROM public.usage_logs WHERE id = NEW.usage_log_id FOR SHARE;
                SELECT * INTO STRICT target FROM hosting.card WHERE card_id = NEW.card_id FOR SHARE;
                effective_time := COALESCE(NEW.usage_at, source_time);
                IF source_user IS DISTINCT FROM target.user_id
                   OR effective_time < target.effective_at
                   OR (target.expires_at IS NOT NULL AND effective_time >= target.expires_at) THEN
                    RAISE EXCEPTION USING ERRCODE = '23514',
                        MESSAGE = 'usage does not belong to the customer or the eligible card interval';
                END IF;
            END IF;
            RETURN NEW;
        END;
        $fn$;
    END IF;
END $$;
