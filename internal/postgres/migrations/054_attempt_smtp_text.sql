-- Schema 54: the remote server's SMTP reply text, and expiring hard-bounce
-- suppressions.
--
-- delivery_attempts.smtp_text holds the text of the 4xx/5xx reply that drew
-- smtp_code, cleaned by the Edge and again by control (internal/smtpreply):
-- printable ASCII, single spaces, 1 to 256 bytes, the bounce token masked. It
-- is plaintext in PostgreSQL and can echo addresses, like message_recipients.
-- Go validates every value before the write so a CHECK's DETAIL line (which
-- would quote the row) never fires; the CHECK is the mirror of that validation.
-- suppressions.expires_at is set only on an automatic hard bounce whose enhanced
-- status is weaker evidence than a bad mailbox (5.2.1, 5.1.6, a bare 550); such
-- an entry stops counting 30 days after the last bounce. NULL never expires.
--
-- Deploy review (lock and rollout): both ALTERs add a nullable column with no
-- default (no rewrite), and each CHECK is NOT VALID: every existing row is NULL,
-- new and updated rows are still checked, and neither table is scanned. Each
-- ALTER takes a brief ACCESS EXCLUSIVE lock under the closed deploy gate; no
-- drain is needed beyond the gate close. Schema-53 pods fail closed on the new
-- schema and are fenced by the closed gate. No index is added: suppressions is
-- read by its (app_id, address_lower) unique key. No routine or extension.
-- Runtime grants: delivery_attempts already grants the runtime role table-level
-- UPDATE, which covers smtp_text. The runtime role gains expires_at in its
-- column-level UPDATE on suppressions; collector and retirement roles get
-- nothing.
-- Edge/control protocol: no version bump. DeliveryResult.smtp_text (field 8) is
-- additive and never journaled; see docs/reference/control-protocol.md.
-- Recovery: the recovery chain stops at 28, so this is applied by the normal
-- deploy after "recovery open". Roll forward only.
ALTER TABLE delivery_attempts
    ADD COLUMN smtp_text text,
    ADD CONSTRAINT delivery_attempts_smtp_text_check
        CHECK (smtp_text IS NULL OR (smtp_code IS NOT NULL AND smtp_code BETWEEN 400 AND 599
            AND octet_length(smtp_text) BETWEEN 1 AND 256
            AND smtp_text ~ '^[!-~]( ?[!-~])*$')) NOT VALID;
ALTER TABLE suppressions
    ADD COLUMN expires_at timestamptz,
    ADD CONSTRAINT suppressions_expires_check
        CHECK (expires_at IS NULL OR (reason = 'hard_bounce' AND origin = 'recipient' AND expires_at > created_at)) NOT VALID;
