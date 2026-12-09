-- The D1 schema of tasko-cloudflare `v.2` after its migration 0011, in MySQL 8.
-- Same tables, columns, nullability, defaults, checks and indexes.
-- Dates are DATETIME/DATE in UTC; read as text they come back as
-- 'YYYY-MM-DD HH:MM:SS' and 'YYYY-MM-DD', the strings D1 stored.
-- Differences from D1, on purpose:
-- - VARCHAR without a length is VARCHAR(255); ids are BIGINT.
-- - The proof rule triggers on tasks are a CHECK.
-- - The partial unique index "one owner per project" is a functional index.

CREATE TABLE users (
  id BIGINT AUTO_INCREMENT PRIMARY KEY,
  name VARCHAR(255) NOT NULL,
  email VARCHAR(255) NOT NULL,
  email_verified_at DATETIME,
  password VARCHAR(255) NOT NULL,
  remember_token VARCHAR(255),
  must_change_password TINYINT(1) NOT NULL DEFAULT 1,
  is_active TINYINT(1) NOT NULL DEFAULT 1,
  created_at DATETIME,
  updated_at DATETIME,
  two_factor_secret TEXT,
  two_factor_recovery_codes TEXT,
  two_factor_confirmed_at DATETIME,
  nik VARCHAR(255),
  role VARCHAR(255) NOT NULL DEFAULT 'user',
  avatar VARCHAR(255),
  UNIQUE KEY users_email_unique (email),
  UNIQUE KEY users_nik_unique (nik)
);

CREATE TABLE divisions (
  id BIGINT AUTO_INCREMENT PRIMARY KEY,
  prefix VARCHAR(255) NOT NULL,
  name VARCHAR(255) NOT NULL,
  slug VARCHAR(255) NOT NULL,
  description TEXT,
  created_at DATETIME,
  updated_at DATETIME,
  deleted_at DATETIME,
  UNIQUE KEY divisions_name_unique (name),
  UNIQUE KEY divisions_prefix_unique (prefix),
  UNIQUE KEY divisions_slug_unique (slug)
);

CREATE TABLE division_members (
  id BIGINT AUTO_INCREMENT PRIMARY KEY,
  user_id BIGINT NOT NULL,
  division_id BIGINT NOT NULL,
  role_type VARCHAR(255) NOT NULL DEFAULT 'member' CHECK (role_type IN ('admin', 'supervisor', 'member', 'viewer')),
  role_label VARCHAR(255),
  created_at DATETIME,
  updated_at DATETIME,
  UNIQUE KEY division_members_user_id_division_id_unique (user_id, division_id),
  FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE CASCADE,
  FOREIGN KEY (division_id) REFERENCES divisions (id) ON DELETE CASCADE
);

CREATE TABLE projects (
  id BIGINT AUTO_INCREMENT PRIMARY KEY,
  name VARCHAR(255) NOT NULL,
  description TEXT,
  start_date DATE,
  due_date DATE,
  creator_id BIGINT NOT NULL,
  division_id BIGINT NOT NULL,
  status VARCHAR(255) NOT NULL DEFAULT 'planning' CHECK (status IN ('planning', 'in_progress', 'completed', 'cancelled', 'archived')),
  created_at DATETIME,
  updated_at DATETIME,
  deleted_at DATETIME,
  FOREIGN KEY (division_id) REFERENCES divisions (id) ON DELETE CASCADE,
  FOREIGN KEY (creator_id) REFERENCES users (id) ON DELETE CASCADE
);

CREATE TABLE project_members (
  id BIGINT AUTO_INCREMENT PRIMARY KEY,
  project_id BIGINT NOT NULL,
  user_id BIGINT NOT NULL,
  role VARCHAR(255) NOT NULL DEFAULT 'member' CHECK (role IN ('owner', 'person-in-charge', 'member', 'viewer')),
  invited_by BIGINT,
  created_at DATETIME,
  updated_at DATETIME,
  UNIQUE KEY project_members_project_id_user_id_unique (project_id, user_id),
  UNIQUE KEY project_members_one_owner ((CASE WHEN role = 'owner' THEN project_id END)),
  FOREIGN KEY (project_id) REFERENCES projects (id) ON DELETE CASCADE,
  FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE CASCADE,
  FOREIGN KEY (invited_by) REFERENCES users (id) ON DELETE SET NULL
);

CREATE TABLE recurring_tasks (
  id BIGINT AUTO_INCREMENT PRIMARY KEY,
  division_id BIGINT NOT NULL,
  creator_id BIGINT NOT NULL,
  assignee_id BIGINT,
  name VARCHAR(255) NOT NULL,
  description TEXT,
  priority_level INT NOT NULL DEFAULT 2,
  required_proof_type VARCHAR(255) CHECK (required_proof_type IN ('image', 'file', 'link')),
  frequency VARCHAR(255) NOT NULL CHECK (frequency IN ('daily', 'weekly', 'monthly', 'yearly')),
  schedule_days TEXT,
  schedule_day VARCHAR(255),
  due_time VARCHAR(255),
  status VARCHAR(255) NOT NULL DEFAULT 'Active' CHECK (status IN ('Active', 'Paused', 'Ended')),
  paused_at DATETIME,
  ends_on DATE,
  ends_after INT,
  run_count INT NOT NULL DEFAULT 0,
  last_run_at DATETIME,
  next_run_at DATETIME,
  created_at DATETIME,
  updated_at DATETIME,
  deleted_at DATETIME,
  KEY recurring_tasks_division_id_index (division_id),
  KEY recurring_tasks_next_run_at_index (status, next_run_at),
  FOREIGN KEY (division_id) REFERENCES divisions (id) ON DELETE CASCADE,
  FOREIGN KEY (creator_id) REFERENCES users (id) ON DELETE CASCADE,
  FOREIGN KEY (assignee_id) REFERENCES users (id) ON DELETE SET NULL
);

CREATE TABLE tasks (
  id BIGINT AUTO_INCREMENT PRIMARY KEY,
  code VARCHAR(255) NOT NULL,
  division_id BIGINT NOT NULL,
  project_id BIGINT,
  creator_id BIGINT NOT NULL,
  name VARCHAR(255) NOT NULL,
  description TEXT,
  priority_level INT NOT NULL DEFAULT 2,
  status VARCHAR(255) NOT NULL DEFAULT 'waiting' CHECK (status IN ('waiting', 'in_progress', 'review', 'done')),
  due_date DATETIME,
  start_date DATETIME,
  completed_date DATETIME,
  review_date DATETIME,
  cancelled_date DATETIME,
  created_at DATETIME,
  updated_at DATETIME,
  -- D1 enforces this with two triggers (tasks_proof_rule_insert/_update).
  required_proof_type VARCHAR(255) CHECK (required_proof_type IN ('image', 'file', 'link')),
  parent_id BIGINT,
  recurring_task_id BIGINT,
  due_soon_notified_at DATETIME,
  reminder_notified_at DATETIME,
  overdue_notified_at DATETIME,
  assignee_id BIGINT,
  reviewer_id BIGINT,
  UNIQUE KEY tasks_code_unique (code),
  KEY tasks_assignee_id_status_index (assignee_id, status),
  KEY tasks_division_id_parent_id_status_index (division_id, parent_id, status),
  KEY tasks_due_date_index (due_date),
  KEY tasks_due_soon_notified_at_due_date_index (due_soon_notified_at, due_date),
  KEY tasks_project_id_parent_id_status_index (project_id, parent_id, status),
  KEY tasks_recurring_task_id_index (recurring_task_id),
  FOREIGN KEY (creator_id) REFERENCES users (id),
  FOREIGN KEY (project_id) REFERENCES projects (id) ON DELETE SET NULL,
  FOREIGN KEY (division_id) REFERENCES divisions (id) ON DELETE CASCADE,
  FOREIGN KEY (parent_id) REFERENCES tasks (id) ON DELETE CASCADE,
  FOREIGN KEY (assignee_id) REFERENCES users (id) ON DELETE SET NULL,
  FOREIGN KEY (reviewer_id) REFERENCES users (id) ON DELETE SET NULL
);

CREATE TABLE comments (
  id BIGINT AUTO_INCREMENT PRIMARY KEY,
  task_id BIGINT NOT NULL,
  user_id BIGINT NOT NULL,
  comment TEXT,
  created_at DATETIME,
  updated_at DATETIME,
  mentioned_names TEXT,
  deleted_at DATETIME,
  FOREIGN KEY (user_id) REFERENCES users (id),
  FOREIGN KEY (task_id) REFERENCES tasks (id) ON DELETE CASCADE
);

CREATE TABLE attachments (
  id BIGINT AUTO_INCREMENT PRIMARY KEY,
  task_id BIGINT NOT NULL,
  user_id BIGINT NOT NULL,
  comment_id BIGINT,
  file VARCHAR(255) NOT NULL,
  original_name VARCHAR(255),
  size BIGINT,
  mime VARCHAR(255),
  width INT,
  height INT,
  created_at DATETIME,
  updated_at DATETIME,
  KEY attachments_task_id_index (task_id),
  FOREIGN KEY (task_id) REFERENCES tasks (id) ON DELETE CASCADE,
  FOREIGN KEY (user_id) REFERENCES users (id),
  FOREIGN KEY (comment_id) REFERENCES comments (id) ON DELETE CASCADE
);

CREATE TABLE proofs (
  id BIGINT AUTO_INCREMENT PRIMARY KEY,
  task_id BIGINT NOT NULL,
  user_id BIGINT NOT NULL,
  file VARCHAR(255) NOT NULL,
  created_at DATETIME,
  updated_at DATETIME,
  drive_file_id VARCHAR(255),
  size BIGINT,
  original_name VARCHAR(255),
  kind VARCHAR(255) NOT NULL DEFAULT 'link' CHECK (kind IN ('image', 'file', 'link')),
  file_key VARCHAR(255),
  FOREIGN KEY (task_id) REFERENCES tasks (id) ON DELETE CASCADE,
  FOREIGN KEY (user_id) REFERENCES users (id)
);

CREATE TABLE task_reviews (
  id BIGINT AUTO_INCREMENT PRIMARY KEY,
  task_id BIGINT NOT NULL,
  reviewer_id BIGINT NOT NULL,
  decision VARCHAR(255) NOT NULL,
  reason TEXT,
  created_at DATETIME,
  updated_at DATETIME,
  FOREIGN KEY (task_id) REFERENCES tasks (id) ON DELETE CASCADE,
  FOREIGN KEY (reviewer_id) REFERENCES users (id)
);

CREATE TABLE task_deadline_requests (
  id BIGINT AUTO_INCREMENT PRIMARY KEY,
  task_id BIGINT NOT NULL,
  requester_id BIGINT NOT NULL,
  decided_by BIGINT,
  current_due_date DATETIME,
  requested_due_date DATETIME NOT NULL,
  reason TEXT,
  status VARCHAR(255) NOT NULL DEFAULT 'pending',
  decision_reason TEXT,
  decided_at DATETIME,
  created_at DATETIME,
  updated_at DATETIME,
  KEY task_deadline_requests_task_id_status_index (task_id, status),
  FOREIGN KEY (task_id) REFERENCES tasks (id) ON DELETE CASCADE,
  FOREIGN KEY (requester_id) REFERENCES users (id),
  FOREIGN KEY (decided_by) REFERENCES users (id)
);

CREATE TABLE personal_tasks (
  id BIGINT AUTO_INCREMENT PRIMARY KEY,
  user_id BIGINT NOT NULL,
  parent_id BIGINT,
  title VARCHAR(255) NOT NULL,
  note TEXT,
  status VARCHAR(255) NOT NULL DEFAULT 'todo' CHECK (status IN ('todo', 'in_progress', 'done')),
  priority_level INT NOT NULL DEFAULT 2,
  due_date DATETIME,
  completed_at DATETIME,
  position INT NOT NULL DEFAULT 0,
  created_at DATETIME,
  updated_at DATETIME,
  KEY personal_tasks_user_id_parent_id_index (user_id, parent_id),
  KEY personal_tasks_user_id_status_index (user_id, status),
  FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE CASCADE,
  FOREIGN KEY (parent_id) REFERENCES personal_tasks (id) ON DELETE CASCADE
);

CREATE TABLE personal_access_tokens (
  id BIGINT AUTO_INCREMENT PRIMARY KEY,
  tokenable_type VARCHAR(255) NOT NULL,
  tokenable_id BIGINT NOT NULL,
  name TEXT NOT NULL,
  token VARCHAR(255) NOT NULL,
  abilities TEXT,
  last_used_at DATETIME,
  expires_at DATETIME,
  created_at DATETIME,
  updated_at DATETIME,
  UNIQUE KEY personal_access_tokens_token_unique (token),
  KEY personal_access_tokens_expires_at_index (expires_at),
  KEY personal_access_tokens_tokenable_type_tokenable_id_index (tokenable_type, tokenable_id)
);

CREATE TABLE notifications (
  id VARCHAR(255) NOT NULL PRIMARY KEY,
  type VARCHAR(255) NOT NULL,
  notifiable_type VARCHAR(255) NOT NULL,
  notifiable_id BIGINT NOT NULL,
  data TEXT NOT NULL,
  read_at DATETIME,
  created_at DATETIME,
  updated_at DATETIME,
  KEY notifications_notifiable_type_notifiable_id_index (notifiable_type, notifiable_id),
  KEY notifications_notifiable_type_notifiable_id_read_at_index (notifiable_type, notifiable_id, read_at)
);

CREATE TABLE activity_logs (
  id BIGINT AUTO_INCREMENT PRIMARY KEY,
  actor_id BIGINT,
  actor_name VARCHAR(255),
  action VARCHAR(255) NOT NULL,
  subject_type VARCHAR(255),
  subject_id BIGINT,
  subject_label VARCHAR(255),
  division_id BIGINT,
  project_id BIGINT,
  target_user_id BIGINT,
  changes TEXT,
  description VARCHAR(255),
  created_at DATETIME,
  KEY activity_logs_actor_id_created_at_index (actor_id, created_at),
  KEY activity_logs_division_id_created_at_index (division_id, created_at),
  KEY activity_logs_project_id_created_at_index (project_id, created_at),
  KEY activity_logs_subject_type_subject_id_index (subject_type, subject_id),
  KEY activity_logs_target_user_id_created_at_index (target_user_id, created_at),
  FOREIGN KEY (actor_id) REFERENCES users (id) ON DELETE SET NULL,
  FOREIGN KEY (division_id) REFERENCES divisions (id) ON DELETE SET NULL,
  FOREIGN KEY (target_user_id) REFERENCES users (id) ON DELETE SET NULL
);

CREATE TABLE discussion_reads (
  user_id BIGINT NOT NULL,
  task_id BIGINT NOT NULL,
  last_read_at DATETIME NOT NULL,
  PRIMARY KEY (user_id, task_id),
  FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE CASCADE,
  FOREIGN KEY (task_id) REFERENCES tasks (id) ON DELETE CASCADE
);
