-- The idempotent schema supplies the DDL; this migration records the feature version.
ALTER TABLE llm_profiles ADD COLUMN IF NOT EXISTS custom_headers TEXT NOT NULL DEFAULT '';
-- This fork also lists claude-plan: without it this migration fails on a database
-- that holds a Claude-plan profile, and the server does not start.
ALTER TABLE llm_profiles DROP CONSTRAINT IF EXISTS llm_profiles_format_check;
ALTER TABLE llm_profiles ADD CONSTRAINT llm_profiles_format_check
    CHECK (format IN ('openai','anthropic','openai-responses','ollama','bedrock-gateway','claude-plan'));
