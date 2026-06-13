-- P2.1 — shared version counter for poll-based cache invalidation (§4.1). The bump_version() trigger
-- raises version on EVERY row write (insert/update) on the DB side — the application is not involved.
-- IMPORTANT — contract for polling consumers (P3.1, §4.1 line 322): version is monotonic in ASSIGNMENT
-- order, but NOT in COMMIT order. nextval is issued when a row is modified, before commit; under
-- concurrent writers a transaction with a smaller version may commit LATER than one with a larger version.
-- Therefore a naive `WHERE version > :last_seen` that advances last_seen by the maximum value seen MAY
-- MISS a row committed after an already-polled one with a larger version (the classic sequence-gap CDC problem).
-- The consumer MUST protect itself: poll a trailing window (`version > :last_seen - SAFETY`, where SAFETY
-- covers the max duration of a writing tx) OR bound the watermark by the xmin boundary of open
-- transactions (pg_snapshot_xmin(pg_current_snapshot())). A pure sequence-watermark is incorrect under concurrency.
-- +goose Up
CREATE SEQUENCE catalog_version_seq AS bigint;

-- +goose StatementBegin
CREATE FUNCTION bump_version() RETURNS trigger AS $$
BEGIN
    NEW.version := nextval('catalog_version_seq');
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

-- +goose Down
DROP FUNCTION IF EXISTS bump_version();
DROP SEQUENCE IF EXISTS catalog_version_seq;
