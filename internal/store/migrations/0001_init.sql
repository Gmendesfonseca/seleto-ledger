-- Sign convention: every line is stored with a positive amount and a
-- direction. signed_cents is +amount for a debit and -amount for a credit, so
-- the signed lines of one entry sum to zero. The balance of any account is
-- credits - debits = -sum(signed_cents).

CREATE TABLE accounts (
    id         bigserial PRIMARY KEY,
    name       text NOT NULL UNIQUE CHECK (name <> ''),
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE processed_events (
    event_id     uuid PRIMARY KEY,
    processed_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE entries (
    id          bigserial PRIMARY KEY,
    event_id    uuid NOT NULL UNIQUE REFERENCES processed_events (event_id),
    type        text NOT NULL,
    occurred_at timestamptz NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE lines (
    id           bigserial PRIMARY KEY,
    entry_id     bigint NOT NULL REFERENCES entries (id),
    account_id   bigint NOT NULL REFERENCES accounts (id),
    direction    text NOT NULL CHECK (direction IN ('debit', 'credit')),
    amount_cents bigint NOT NULL CHECK (amount_cents > 0),
    signed_cents bigint GENERATED ALWAYS AS (
        CASE direction WHEN 'debit' THEN amount_cents ELSE -amount_cents END
    ) STORED
);

CREATE INDEX lines_entry_id_idx ON lines (entry_id);
CREATE INDEX lines_account_id_idx ON lines (account_id);

CREATE FUNCTION forbid_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION '% is append-only', TG_TABLE_NAME USING ERRCODE = 'restrict_violation';
END;
$$;

CREATE TRIGGER entries_append_only BEFORE UPDATE OR DELETE ON entries
    FOR EACH ROW EXECUTE FUNCTION forbid_mutation();
CREATE TRIGGER entries_no_truncate BEFORE TRUNCATE ON entries
    FOR EACH STATEMENT EXECUTE FUNCTION forbid_mutation();
CREATE TRIGGER lines_append_only BEFORE UPDATE OR DELETE ON lines
    FOR EACH ROW EXECUTE FUNCTION forbid_mutation();
CREATE TRIGGER lines_no_truncate BEFORE TRUNCATE ON lines
    FOR EACH STATEMENT EXECUTE FUNCTION forbid_mutation();
CREATE TRIGGER processed_events_append_only BEFORE UPDATE OR DELETE ON processed_events
    FOR EACH ROW EXECUTE FUNCTION forbid_mutation();
CREATE TRIGGER processed_events_no_truncate BEFORE TRUNCATE ON processed_events
    FOR EACH STATEMENT EXECUTE FUNCTION forbid_mutation();

-- Checked at commit time, once all lines of the entry are in: an entry must
-- have at least two lines and its signed lines must sum to zero.
CREATE FUNCTION assert_entry_balanced() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    target_entry bigint;
    line_sum     bigint;
    line_count   integer;
BEGIN
    IF TG_TABLE_NAME = 'entries' THEN
        target_entry := NEW.id;
    ELSE
        target_entry := NEW.entry_id;
    END IF;

    SELECT COALESCE(SUM(signed_cents), 0), COUNT(*)
      INTO line_sum, line_count
      FROM lines WHERE entry_id = target_entry;

    IF line_count < 2 OR line_sum <> 0 THEN
        RAISE EXCEPTION 'entry % is not balanced (lines=%, sum=%)', target_entry, line_count, line_sum
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NULL;
END;
$$;

CREATE CONSTRAINT TRIGGER lines_balanced AFTER INSERT ON lines
    DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION assert_entry_balanced();
CREATE CONSTRAINT TRIGGER entries_have_balanced_lines AFTER INSERT ON entries
    DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION assert_entry_balanced();
