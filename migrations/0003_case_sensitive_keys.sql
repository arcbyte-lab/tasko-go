-- D1 compares text byte for byte, so its unique keys count case: divisions
-- 'TECH' and 'tech' can both exist, and so can the task codes 'TECH-0001'
-- and 'tech-0001'. MySQL's default collation ignores case and accents, so
-- these columns take the binary one. Emails keep ignoring case, on purpose
-- (v2-A26): login and the taken-email check already did.
ALTER TABLE divisions
  MODIFY prefix VARCHAR(255) NOT NULL COLLATE utf8mb4_bin,
  MODIFY name VARCHAR(255) NOT NULL COLLATE utf8mb4_bin,
  MODIFY slug VARCHAR(255) NOT NULL COLLATE utf8mb4_bin;
ALTER TABLE tasks MODIFY code VARCHAR(255) NOT NULL COLLATE utf8mb4_bin;
