-- V11-R02 (V11-T04): add minimax to channel monitor and request template provider CHECK constraints.
-- Based on migration 209 (8 providers) plus minimax; idempotent via pg_get_constraintdef inspection
-- verifying all 9 required providers are present (so legacy partial constraints are always rebuilt).

DO $$
DECLARE
    monitor_constraint_def TEXT;
    template_constraint_def TEXT;
    required_providers CONSTANT TEXT[] := ARRAY[
        'openai', 'anthropic', 'gemini', 'grok',
        'antigravity', 'kimi', 'zhipu', 'deepseek', 'minimax'
    ];
    p TEXT;
    monitor_missing BOOLEAN := FALSE;
    template_missing BOOLEAN := FALSE;
BEGIN
    SELECT pg_get_constraintdef(c.oid)
      INTO monitor_constraint_def
      FROM pg_constraint c
      JOIN pg_class t ON t.oid = c.conrelid
     WHERE t.relname = 'channel_monitors'
       AND c.conname = 'channel_monitors_provider_check';

    IF monitor_constraint_def IS NULL THEN
        monitor_missing := TRUE;
    ELSE
        FOREACH p IN ARRAY required_providers LOOP
            IF position('''' || p || '''' IN monitor_constraint_def) = 0 THEN
                monitor_missing := TRUE;
                EXIT;
            END IF;
        END LOOP;
    END IF;

    IF monitor_missing THEN
        ALTER TABLE channel_monitors
            DROP CONSTRAINT IF EXISTS channel_monitors_provider_check;
        ALTER TABLE channel_monitors
            ADD CONSTRAINT channel_monitors_provider_check
            CHECK (provider IN ('openai', 'anthropic', 'gemini', 'grok',
                                'antigravity', 'kimi', 'zhipu', 'deepseek', 'minimax'));
    END IF;

    SELECT pg_get_constraintdef(c.oid)
      INTO template_constraint_def
      FROM pg_constraint c
      JOIN pg_class t ON t.oid = c.conrelid
     WHERE t.relname = 'channel_monitor_request_templates'
       AND c.conname = 'channel_monitor_request_templates_provider_check';

    IF template_constraint_def IS NULL THEN
        template_missing := TRUE;
    ELSE
        FOREACH p IN ARRAY required_providers LOOP
            IF position('''' || p || '''' IN template_constraint_def) = 0 THEN
                template_missing := TRUE;
                EXIT;
            END IF;
        END LOOP;
    END IF;

    IF template_missing THEN
        ALTER TABLE channel_monitor_request_templates
            DROP CONSTRAINT IF EXISTS channel_monitor_request_templates_provider_check;
        ALTER TABLE channel_monitor_request_templates
            ADD CONSTRAINT channel_monitor_request_templates_provider_check
            CHECK (provider IN ('openai', 'anthropic', 'gemini', 'grok',
                                'antigravity', 'kimi', 'zhipu', 'deepseek', 'minimax'));
    END IF;
END $$;
