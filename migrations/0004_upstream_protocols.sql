-- Keep adapter selection separate from the upstream wire protocol.
-- Existing providers keep using OpenAI chat completions; channels inherit
-- their provider's default unless an explicit protocol override is stored.
ALTER TABLE providers
    ADD COLUMN protocol varchar(32) NOT NULL DEFAULT 'chat_completions',
    ADD CONSTRAINT providers_protocol_check
        CHECK (protocol IN ('chat_completions', 'anthropic_messages', 'responses'));

ALTER TABLE channels
    ADD COLUMN protocol varchar(32) NOT NULL DEFAULT '',
    ADD CONSTRAINT channels_protocol_check
        CHECK (protocol IN ('', 'chat_completions', 'anthropic_messages', 'responses'));
