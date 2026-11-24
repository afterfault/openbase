ALTER TABLE sessions ADD COLUMN public_base text NOT NULL DEFAULT '',
                     ADD COLUMN connect_base text NOT NULL DEFAULT '';
UPDATE sessions SET idempotency_key=encode(sha256(convert_to(idempotency_key,'UTF8')),'hex')
    WHERE idempotency_key IS NOT NULL;
