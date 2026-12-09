-- D1 orders the bell by created_at, then rowid: SQLite's hidden insertion
-- order, which breaks ties between notifications made in the same second.
-- MySQL has no rowid, and notifications.id is a UUID string, so this column
-- stands in for it. Nothing reads it but ORDER BY.
ALTER TABLE notifications ADD COLUMN seq BIGINT NOT NULL AUTO_INCREMENT UNIQUE;
