-- Dev and test data: the world of the app's FakeTasksApi. Dates are relative
-- to today, so "today" and "overdue" always look right.
-- Every user's password is "password". To hash another one, put it in a
-- users.json and run `go run . users users.json` (see users.go).
-- "Today" is the team's local day (UTC+7), stored as UTC.
-- ponytail: fixed UTC+7, make it a parameter if the team spans time zones.
-- Safe to run again: `go run . seed` empties every table first.


INSERT INTO users (id, name, email, password, must_change_password, created_at, updated_at) VALUES
  (1, 'Mira',  'mira@arcbyte.dev',  'pbkdf2_sha256$100000$aYcZ4HbhItQTTOEf14sASQ==$6YMHsCe+OdE3SEMDxafk9UPvpgBl6B4hkcKWIFgoEXA=', 0, UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (2, 'Ana',   'ana@arcbyte.dev',   'pbkdf2_sha256$100000$KCQdhm0ZsSQoHqAG//uPUA==$hNKbBxQiBSRXKz77ctlX3qVShVgSE5Ca1E3Mm9exRtc=', 0, UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (3, 'Budi',  'budi@arcbyte.dev',  'pbkdf2_sha256$100000$mhU6JxK2EjRDqETcY+kM9w==$mYBmxEEOrP1uZb5yVdBpBT4dzg4ZwPGDe9o9cC29gRQ=', 0, UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (4, 'Citra', 'citra@arcbyte.dev', 'pbkdf2_sha256$100000$vIP4jqZB6GalnNe6BrFqbA==$kW1CXQOrHbBfyvOkSOgRL2YJl3J6OP3hnCZX8B2k0j8=', 0, UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (5, 'Dimas', 'dimas@arcbyte.dev', 'pbkdf2_sha256$100000$EVr51+a6UNfN3SMGxCAoZA==$72hbj+t8R8PsCJFHgNDDPHWF7ceyWazcnflZ2SYOIFU=', 0, UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (6, 'Eka',   'eka@arcbyte.dev',   'pbkdf2_sha256$100000$/9180t5I4TctKeEATMEYYA==$a27GGRPaVJl6JNU1nszZPtF5h5lSsc0FKLP1Vmr9nYk=', 0, UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (7, 'Fajar', 'fajar@arcbyte.dev', 'pbkdf2_sha256$100000$gL4elREcV+XumVYoNy9fiA==$DmR8O9FOz0ZfOdLcIpRQvk4BShb7UxsybIdDg/gPvpg=', 0, UTC_TIMESTAMP(), UTC_TIMESTAMP());

INSERT INTO divisions (id, prefix, name, slug, created_at, updated_at) VALUES
  (1, 'TECH', 'tech', 'tech', UTC_TIMESTAMP(), UTC_TIMESTAMP());

INSERT INTO division_members (user_id, division_id, role_type, created_at, updated_at) VALUES
  (1, 1, 'member', UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (2, 1, 'admin',  UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (3, 1, 'member', UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (4, 1, 'member', UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (5, 1, 'member', UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (6, 1, 'member', UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (7, 1, 'member', UTC_TIMESTAMP(), UTC_TIMESTAMP());

-- tasko-app: Ana's project, Mira is a plain member. tasko-web: Mira is the author.
INSERT INTO projects (id, name, creator_id, division_id, status, created_at, updated_at) VALUES
  (1, 'tasko-app', 2, 1, 'in_progress', UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (2, 'tasko-web', 1, 1, 'in_progress', UTC_TIMESTAMP(), UTC_TIMESTAMP());

INSERT INTO project_members (project_id, user_id, role, created_at, updated_at) VALUES
  (1, 1, 'member',           UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (1, 2, 'person-in-charge', UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (1, 3, 'member',           UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (1, 4, 'member',           UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (1, 5, 'member',           UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (1, 6, 'member',           UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (1, 7, 'member',           UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (2, 1, 'owner',            UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (2, 2, 'person-in-charge', UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (2, 3, 'member',           UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (2, 4, 'member',           UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (2, 5, 'member',           UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (2, 6, 'member',           UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (2, 7, 'member',           UTC_TIMESTAMP(), UTC_TIMESTAMP());

-- Mira's private tab.
INSERT INTO personal_tasks (id, user_id, parent_id, title, status, priority_level, due_date, completed_at, created_at, updated_at) VALUES
  (1, 1, NULL, 'Buy domain',                 'todo',        2, TIMESTAMP(DATE(UTC_TIMESTAMP() + INTERVAL 7 HOUR)) - INTERVAL 7 HOUR + INTERVAL 3 DAY,  NULL, UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (2, 1, NULL, 'Renew passport',             'todo',        3, TIMESTAMP(DATE(UTC_TIMESTAMP() + INTERVAL 7 HOUR)) - INTERVAL 7 HOUR + INTERVAL 2 DAY,  NULL, UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (3, 1, NULL, 'Book dentist',               'in_progress', 2, TIMESTAMP(DATE(UTC_TIMESTAMP() + INTERVAL 7 HOUR)) - INTERVAL 7 HOUR,             NULL, UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (4, 1, NULL, 'Pay internet bill',          'todo',        4, TIMESTAMP(DATE(UTC_TIMESTAMP() + INTERVAL 7 HOUR)) - INTERVAL 7 HOUR - INTERVAL 2 DAY,  NULL, UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (5, 1, NULL, 'Read Flutter release notes', 'todo',        1, NULL,                                        NULL, UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (6, 1, NULL, 'Buy groceries',              'done',        2, TIMESTAMP(DATE(UTC_TIMESTAMP() + INTERVAL 7 HOUR)) - INTERVAL 7 HOUR - INTERVAL 1 DAY,  TIMESTAMP(DATE(UTC_TIMESTAMP() + INTERVAL 7 HOUR)) - INTERVAL 7 HOUR - INTERVAL 1 DAY, UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (7, 1, 1,    'Compare registrars',         'done',        2, NULL,                                        TIMESTAMP(DATE(UTC_TIMESTAMP() + INTERVAL 7 HOUR)) - INTERVAL 7 HOUR, UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (8, 1, 1,    'Set up DNS',                 'todo',        2, NULL,                                        NULL, UTC_TIMESTAMP(), UTC_TIMESTAMP());

-- Team tasks. Ana created the top-level ones, Mira the sub-tasks. Assignee is Mira unless noted.
INSERT INTO tasks (id, code, division_id, project_id, creator_id, assignee_id, parent_id, name, description, priority_level, status, due_date, completed_date, required_proof_type, created_at, updated_at) VALUES
  -- tasko-app
  (1,  'TA-0011', 1, 1, 2, 1, NULL, 'Set up CI',          NULL, 3, 'in_progress', TIMESTAMP(DATE(UTC_TIMESTAMP() + INTERVAL 7 HOUR)) - INTERVAL 7 HOUR + INTERVAL 1 DAY, NULL, NULL, UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (2,  'TA-0012', 1, 1, 2, 1, NULL, 'Port theme tokens',  NULL, 2, 'waiting',     TIMESTAMP(DATE(UTC_TIMESTAMP() + INTERVAL 7 HOUR)) - INTERVAL 7 HOUR + INTERVAL 3 DAY, NULL, NULL, UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (3,  'TA-0013', 1, 1, 2, 1, NULL, 'Draft API contract', NULL, 2, 'waiting',     TIMESTAMP(DATE(UTC_TIMESTAMP() + INTERVAL 7 HOUR)) - INTERVAL 7 HOUR + INTERVAL 3 DAY, NULL, NULL, UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (4,  'TA-0014', 1, 1, 2, 1, NULL, 'Pick an icon set',   NULL, 1, 'done',        TIMESTAMP(DATE(UTC_TIMESTAMP() + INTERVAL 7 HOUR)) - INTERVAL 7 HOUR - INTERVAL 3 DAY, TIMESTAMP(DATE(UTC_TIMESTAMP() + INTERVAL 7 HOUR)) - INTERVAL 7 HOUR - INTERVAL 3 DAY, NULL, UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  -- tasko-web
  (5,  'TW-0041', 1, 2, 2, 1, NULL, 'Fix login redirect',
       'After login, users land on /home instead of the page they came from. Keep the return URL and redirect back.',
                                                                    4, 'in_progress', TIMESTAMP(DATE(UTC_TIMESTAMP() + INTERVAL 7 HOUR)) - INTERVAL 7 HOUR - INTERVAL 4 DAY + INTERVAL 17 HOUR, NULL, 'image', UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (6,  'TW-0042', 1, 2, 2, 1, NULL, 'Write onboarding copy',      NULL, 2, 'waiting',     TIMESTAMP(DATE(UTC_TIMESTAMP() + INTERVAL 7 HOUR)) - INTERVAL 7 HOUR,             NULL, NULL,    UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (7,  'TW-0043', 1, 2, 2, 3, NULL, 'Review PR #42',              NULL, 3, 'review',      TIMESTAMP(DATE(UTC_TIMESTAMP() + INTERVAL 7 HOUR)) - INTERVAL 7 HOUR,             NULL, 'image', UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (8,  'TW-0044', 1, 2, 2, 1, NULL, 'Deploy staging',             NULL, 3, 'waiting',     TIMESTAMP(DATE(UTC_TIMESTAMP() + INTERVAL 7 HOUR)) - INTERVAL 7 HOUR + INTERVAL 1 DAY,  NULL, NULL,    UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (9,  'TW-0045', 1, 2, 2, 1, NULL, 'Upload release screenshots', NULL, 2, 'waiting',     TIMESTAMP(DATE(UTC_TIMESTAMP() + INTERVAL 7 HOUR)) - INTERVAL 7 HOUR + INTERVAL 2 DAY,  NULL, 'image', UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (10, 'TW-0046', 1, 2, 2, 1, NULL, 'Design empty state',         NULL, 1, 'waiting',     TIMESTAMP(DATE(UTC_TIMESTAMP() + INTERVAL 7 HOUR)) - INTERVAL 7 HOUR + INTERVAL 7 DAY,  NULL, NULL,    UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (11, 'TW-0047', 1, 2, 2, 1, NULL, 'Fix navbar on mobile',       NULL, 3, 'in_progress', TIMESTAMP(DATE(UTC_TIMESTAMP() + INTERVAL 7 HOUR)) - INTERVAL 7 HOUR + INTERVAL 7 DAY,  NULL, NULL,    UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (12, 'TW-0048', 1, 2, 2, 1, NULL, 'QA checkout flow',           NULL, 2, 'review',      TIMESTAMP(DATE(UTC_TIMESTAMP() + INTERVAL 7 HOUR)) - INTERVAL 7 HOUR + INTERVAL 7 DAY,  NULL, 'file',  UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (13, 'TW-0049', 1, 2, 2, 1, NULL, 'Write release notes',        NULL, 2, 'waiting',     TIMESTAMP(DATE(UTC_TIMESTAMP() + INTERVAL 7 HOUR)) - INTERVAL 7 HOUR + INTERVAL 7 DAY,  NULL, NULL,    UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (14, 'TW-0050', 1, 2, 2, 1, NULL, 'Add 404 page',               NULL, 1, 'waiting',     TIMESTAMP(DATE(UTC_TIMESTAMP() + INTERVAL 7 HOUR)) - INTERVAL 7 HOUR + INTERVAL 7 DAY,  NULL, NULL,    UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (15, 'TW-0051', 1, 2, 2, 1, NULL, 'Update favicon',             NULL, 1, 'in_progress', TIMESTAMP(DATE(UTC_TIMESTAMP() + INTERVAL 7 HOUR)) - INTERVAL 7 HOUR + INTERVAL 13 DAY, NULL, NULL,    UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (16, 'TW-0052', 1, 2, 2, 1, NULL, 'Clean up old branches',      NULL, 1, 'waiting',     NULL,                                        NULL, NULL,    UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (17, 'TW-0053', 1, 2, 2, 1, NULL, 'Set up analytics',           NULL, 2, 'done',        TIMESTAMP(DATE(UTC_TIMESTAMP() + INTERVAL 7 HOUR)) - INTERVAL 7 HOUR - INTERVAL 2 DAY,  TIMESTAMP(DATE(UTC_TIMESTAMP() + INTERVAL 7 HOUR)) - INTERVAL 7 HOUR - INTERVAL 2 DAY, NULL, UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (18, 'TW-0054', 1, 2, 2, 1, NULL, 'Fix footer links',           NULL, 1, 'done',        TIMESTAMP(DATE(UTC_TIMESTAMP() + INTERVAL 7 HOUR)) - INTERVAL 7 HOUR - INTERVAL 5 DAY,  TIMESTAMP(DATE(UTC_TIMESTAMP() + INTERVAL 7 HOUR)) - INTERVAL 7 HOUR - INTERVAL 5 DAY, NULL, UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (19, 'TW-0055', 1, 2, 2, 1, NULL, 'Compress hero images',       NULL, 1, 'done',        TIMESTAMP(DATE(UTC_TIMESTAMP() + INTERVAL 7 HOUR)) - INTERVAL 7 HOUR - INTERVAL 6 DAY,  TIMESTAMP(DATE(UTC_TIMESTAMP() + INTERVAL 7 HOUR)) - INTERVAL 7 HOUR - INTERVAL 6 DAY, NULL, UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (20, 'TW-0056', 1, 2, 1, 1, 5,    'Reproduce on Safari',        NULL, 2, 'done',        NULL, TIMESTAMP(DATE(UTC_TIMESTAMP() + INTERVAL 7 HOUR)) - INTERVAL 7 HOUR, NULL, UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (21, 'TW-0057', 1, 2, 1, 1, 5,    'Store return URL',           NULL, 2, 'waiting',     NULL, NULL, NULL, UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  (22, 'TW-0058', 1, 2, 1, 1, 5,    'Add redirect test',          NULL, 2, 'waiting',     NULL, NULL, NULL, UTC_TIMESTAMP(), UTC_TIMESTAMP()),
  -- Not in the fake: one division-only task, so the tech tab has something to show (decision 0002).
  (23, 'TECH-0001', 1, NULL, 2, 1, NULL, 'Renew SSL certificate', NULL, 3, 'waiting', TIMESTAMP(DATE(UTC_TIMESTAMP() + INTERVAL 7 HOUR)) - INTERVAL 7 HOUR + INTERVAL 5 DAY, NULL, NULL, UTC_TIMESTAMP(), UTC_TIMESTAMP());

INSERT INTO comments (task_id, user_id, comment, created_at, updated_at) VALUES
  (5, 2, 'Only happens on Safari for me. Chrome is fine.', UTC_TIMESTAMP() - INTERVAL 2 HOUR,    UTC_TIMESTAMP() - INTERVAL 2 HOUR),
  (5, 3, 'Can this ship before Friday''s release?',        UTC_TIMESTAMP() - INTERVAL 45 MINUTE, UTC_TIMESTAMP() - INTERVAL 45 MINUTE);

-- The two tasks in review were sent with their proof link (decision 0004).
INSERT INTO proofs (task_id, user_id, file, created_at, updated_at) VALUES
  (7,  3, 'https://github.com/arcbyte-lab/tasko-api/pull/42',           UTC_TIMESTAMP() - INTERVAL 1 HOUR, UTC_TIMESTAMP() - INTERVAL 1 HOUR),
  (12, 1, 'https://drive.google.com/file/d/qa-checkout-flow-report/view', UTC_TIMESTAMP() - INTERVAL 3 HOUR, UTC_TIMESTAMP() - INTERVAL 3 HOUR);

-- Media (A5): files under MEDIA_DIR, rows here. These files are not in seed/media,
-- so a signed link to one is a 404 until someone uploads it.
INSERT INTO attachments (task_id, user_id, file, original_name, size, mime, width, height, created_at, updated_at) VALUES
  (5,  3, 'tasks/5/login-before.png',  'login-before.png',  248311, 'image/png',       1280, 720,  UTC_TIMESTAMP() - INTERVAL 2 HOUR,   UTC_TIMESTAMP() - INTERVAL 2 HOUR),
  (5,  1, 'tasks/5/login-after.png',   'login-after.png',   231904, 'image/png',       1280, 720,  UTC_TIMESTAMP() - INTERVAL 90 MINUTE, UTC_TIMESTAMP() - INTERVAL 90 MINUTE),
  (5,  1, 'tasks/5/redirect-notes.pdf', 'redirect-notes.pdf', 58210, 'application/pdf', NULL, NULL, UTC_TIMESTAMP() - INTERVAL 30 MINUTE, UTC_TIMESTAMP() - INTERVAL 30 MINUTE),
  (23, 2, 'tasks/23/ssl-invoice.pdf',  'ssl-invoice.pdf',   91022, 'application/pdf', NULL, NULL, UTC_TIMESTAMP() - INTERVAL 1 DAY,     UTC_TIMESTAMP() - INTERVAL 1 DAY);
