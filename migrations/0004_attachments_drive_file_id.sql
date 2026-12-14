-- Where a discussion file is in Google Drive (v2-A36, 0042). proofs has this
-- column already. NULL: the file is only under MEDIA_DIR.
ALTER TABLE attachments ADD COLUMN drive_file_id VARCHAR(255) AFTER file;
